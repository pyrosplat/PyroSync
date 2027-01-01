package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Updates: drop the release zip into PyroSync/updates on the share. Anyone on the network can write there,
// so a zip only counts if its update.json is signed with the release key, and only if it is newer.

const updatesDir = "PyroSync/updates"

var releaseKey = "PbwDPRrJmy5YYA9UX3HcxbcRWeQ1LMeoBQcpCTvQ3Vo="

type updateFile struct {
	Name string `json:"name"`
	Hash string `json:"hash"`
	Size int64  `json:"size"`
}

type manifest struct {
	Version string                `json:"version"`
	Files   map[string]updateFile `json:"files"` // by system, such as windows/amd64

	zip, dir string
}

type signed struct {
	Manifest string `json:"manifest"`
	Sig      string `json:"sig"`
}

func (s signed) open() (*manifest, error) {
	key, err := base64.StdEncoding.DecodeString(releaseKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("this build has no release key")
	}
	sig, err := base64.StdEncoding.DecodeString(s.Sig)
	if err != nil || !ed25519.Verify(key, []byte(s.Manifest), sig) {
		return nil, errors.New("it isn't signed by PyroSplat")
	}
	var m manifest
	if err := json.Unmarshal([]byte(s.Manifest), &m); err != nil {
		return nil, err
	}
	for _, f := range m.Files {
		if !safePath(f.Name) || strings.Contains(f.Name, "/") {
			return nil, errors.New("it has a bad file name")
		}
	}
	return &m, nil
}

// newer compares versions such as 1.10.0 and 1.9.2.
func newer(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(x), len(y)) {
		p, q := 0, 0
		if i < len(x) {
			p, _ = strconv.Atoi(x[i])
		}
		if i < len(y) {
			q, _ = strconv.Atoi(y[i])
		}
		if p != q {
			return p > q
		}
	}
	return false
}

func readUpdate(st storage, file string) (*manifest, error) {
	c, z, err := openZip(st, file)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	for _, f := range z.File {
		if path.Base(f.Name) != "update.json" || strings.Count(f.Name, "/") > 1 {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer r.Close()
		b, err := io.ReadAll(io.LimitReader(r, 1<<20))
		if err != nil {
			return nil, err
		}
		var s signed
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, err
		}
		m, err := s.open()
		if err == nil {
			m.zip, m.dir = file, path.Dir(f.Name)
		}
		return m, err
	}
	return nil, errors.New("it isn't a PyroSync update")
}

type cachedUpdate struct {
	size, mod int64
	m         *manifest
	err       error
}

// newestUpdate finds the newest usable zip. note explains one that had to be ignored.
func (e *Engine) newestUpdate() (best *manifest, note string) {
	list, err := e.hub.ReadDir(updatesDir)
	if errors.Is(err, os.ErrNotExist) && !e.quiet {
		e.hub.MkdirAll(updatesDir)
	}
	if e.updates == nil {
		e.updates = map[string]cachedUpdate{}
	}
	for _, fi := range list {
		if !strings.HasSuffix(strings.ToLower(fi.Name()), ".zip") {
			continue
		}
		name := updatesDir + "/" + fi.Name()
		c, ok := e.updates[name]
		if !ok || c.size != fi.Size() || c.mod != fi.ModTime().UnixNano() {
			c = cachedUpdate{size: fi.Size(), mod: fi.ModTime().UnixNano()}
			c.m, c.err = readUpdate(e.hub, name)
			// A zip that is still being copied can't be read yet, so only settle on an answer once it has rested.
			if c.err == nil || damaged(c.err) && time.Since(fi.ModTime()) > time.Minute || !damaged(c.err) && c.m == nil {
				e.updates[name] = c
			}
		}
		if c.err != nil {
			if time.Since(fi.ModTime()) > time.Minute {
				note = fi.Name() + " was ignored: " + c.err.Error()
			}
			continue
		}
		if best == nil || newer(c.m.Version, best.Version) {
			best = c.m
		}
	}
	return best, note
}

// checkUpdate makes sure every program in a zip is the one that was signed.
func checkUpdate(st storage, file string) (*manifest, error) {
	m, err := readUpdate(st, file)
	if err != nil {
		return nil, err
	}
	c, z, err := openZip(st, file)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	for _, f := range m.Files {
		in, err := z.Open(path.Join(m.dir, f.Name))
		if err != nil {
			return nil, fmt.Errorf("%s is missing from it", f.Name)
		}
		h := sha256.New()
		_, err = io.Copy(h, in)
		in.Close()
		if err != nil || hex.EncodeToString(h.Sum(nil)) != f.Hash {
			return nil, fmt.Errorf("%s in it was changed or damaged", f.Name)
		}
	}
	return m, nil
}

// addUpdate checks a zip on this device and puts it in the updates folder on the share.
func (e *Engine) addUpdate(local string) (string, error) {
	m, err := checkUpdate(folder{}, local)
	if err != nil {
		if damaged(err) {
			err = errors.New("it isn't a complete zip file")
		}
		return "", fmt.Errorf("That zip can't be used: %w.", err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return "", errors.New(msg)
	}
	if best, _ := e.newestUpdate(); best != nil && !newer(m.Version, best.Version) {
		return "", fmt.Errorf("That zip is version %s, and the server already has %s.", m.Version, best.Version)
	}
	if err := e.hub.MkdirAll(updatesDir); err != nil {
		return "", err
	}
	in, err := os.Open(local)
	if err != nil {
		return "", err
	}
	defer in.Close()
	name := updatesDir + "/PyroSync-" + m.Version + ".zip"
	tmp := name + ".pyrosync-tmp" // devices only look at names ending in .zip, so never at half a file
	out, err := e.hub.Create(tmp)
	if err != nil {
		return "", err
	}
	_, err = io.CopyBuffer(struct{ io.Writer }{out}, struct{ io.Reader }{in}, make([]byte, 1<<20))
	if e := out.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = e.hub.Rename(tmp, name)
	}
	if err != nil {
		e.hub.Remove(tmp)
		return "", fmt.Errorf("Couldn't copy it to the server: %w", err)
	}
	e.say(Game{}, "added PyroSync %s to the updates folder", m.Version)
	e.shareLog()
	return m.Version, nil
}

// upload receives a zip picked in the window or on the phone.
func (e *Engine) upload(w http.ResponseWriter, r *http.Request) {
	v, err := func() (string, error) {
		f, err := os.CreateTemp(e.dir, "upload-*.zip")
		if err != nil {
			return "", err
		}
		defer os.Remove(f.Name())
		_, err = io.Copy(f, http.MaxBytesReader(w, r.Body, 300<<20))
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			return "", errors.New("The upload was cut off or is too big.")
		}
		return e.addUpdate(f.Name())
	}()
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(422)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"version": v})
}

func platform() string { return runtime.GOOS + "/" + runtime.GOARCH }

// waitingUpdate returns the update for this device, if there is a newer one.
func (e *Engine) waitingUpdate() (*manifest, string) {
	m, note := e.newestUpdate()
	if m == nil || !newer(m.Version, version) {
		return nil, note
	}
	if _, ok := m.Files[platform()]; !ok {
		return nil, note
	}
	return m, note
}

// download copies this system's program out of the zip and checks it before anything uses it.
func (e *Engine) download(m *manifest, dst string) error {
	want := m.Files[platform()]
	c, z, err := openZip(e.hub, m.zip)
	if err != nil {
		return err
	}
	defer c.Close()
	in, err := z.Open(path.Join(m.dir, want.Name))
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), io.LimitReader(in, 300<<20))
	if e := out.Close(); err == nil {
		err = e
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != want.Hash {
		err = errors.New("the program inside the zip was changed or damaged")
	}
	if err != nil {
		os.Remove(dst)
	}
	return err
}

// update replaces this program with a newer one and starts it. It only returns if that failed.
func (e *Engine) update(m *manifest) error {
	if thisProgram == "" {
		return errors.New("can't find this program's own file")
	}
	e.cfg.Tried = m.Version // so a version that won't start is not tried over and over
	if err := e.save(); err != nil {
		return err
	}
	fresh := filepath.Join(filepath.Dir(thisProgram), "pyrosync-update"+filepath.Ext(thisProgram))
	if err := e.download(m, fresh); err != nil {
		return err
	}
	c := exec.Command(fresh, "-version")
	quietly(c)
	b, err := c.Output()
	if err != nil || strings.TrimSpace(string(b)) != m.Version {
		os.Remove(fresh)
		return fmt.Errorf("the new version doesn't run on this device (%v)", err)
	}
	e.say(Game{}, "updating from %s to %s", version, m.Version)
	e.shareLog()
	e.shareStats(true)
	return swap(fresh)
}

// mayUpdate runs at the end of a look around. Games come first: nothing happens while one is open.
func (e *Engine) mayUpdate(st *State, asked bool) {
	m, note := e.waitingUpdate()
	st.UpdateNote = note
	if m == nil {
		return
	}
	st.Update = m.Version
	busy := e.modsBusy() || slices.ContainsFunc(st.Games, func(g GameState) bool { return g.Running || g.Status == "settling" || g.Status == "arriving" })
	switch {
	case e.noUpdates:
		return
	case !asked && !e.wantUpdate && (e.shared().NoAuto || e.cfg.Tried == m.Version):
		if e.cfg.Tried == m.Version && e.updateErr != "" {
			st.UpdateNote = e.updateErr
		}
		return
	case busy:
		e.wantUpdate = e.wantUpdate || asked
		st.UpdateNote = "Updates when the game is closed and everything is uploaded."
		return
	}
	e.wantUpdate = false
	if err := e.update(m); err != nil {
		e.updateErr = "Couldn't update to " + m.Version + ": " + err.Error()
		st.UpdateNote = e.updateErr
		e.sayBad(Game{}, "couldn't update to "+m.Version+": "+err.Error())
	}
}

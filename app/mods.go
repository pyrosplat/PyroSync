package main

import (
	"archive/zip"
	"bufio"
	"compress/flate"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// Mods are kept apart from saves: their own folder on each device, their own history on the share
// (games/<id>.mods) and their own worker and connection, so gigabytes of mods never hold up a save.
// A version's zip holds only files that no earlier zip has; the others are found through FileInfo.In.

const (
	modSuffix   = ".mods"
	modKeep     = 5 // versions
	maxModFiles = 100000
	maxModBytes = 50 << 30
	modStage    = "new.pyrosync-tmp" // inside the mods folder, never synced
)

// ModState is what a device shows about one game's mods.
type ModState struct {
	Folder  string   `json:"folder"`
	Status  string   `json:"status"` // setup, checking, settling, up, sending, down, getting, behind, ok, empty, conflict, gone, missing, offline, error
	Detail  string   `json:"detail"`
	Size    int64    `json:"size"`
	Files   int      `json:"files"`
	Percent int      `json:"percent"`
	Shared  bool     `json:"shared"` // there are mods on the share
	From    string   `json:"from"`   // the device the newest version came from
	Made    int64    `json:"made"`
	Base    string   `json:"base"`
	Heads   []string `json:"heads"`
	Choices []Choice `json:"choices"`
	Stored  int64    `json:"stored"`
}

// DeviceMods is the part other devices and the phone see.
type DeviceMods struct {
	Base   string `json:"base"`
	Status string `json:"status"`
	Detail string `json:"detail"`

	Heads []string `json:"heads,omitempty"` // the newest version, so that others needn't read the history
	Size  int64    `json:"size,omitempty"`
	From  string   `json:"from,omitempty"`
	Made  int64    `json:"made,omitempty"`
}

type modAsk struct{ what, version string } // what: local, take, back

type modWork struct {
	hub     storage
	key     string // which share and login hub was opened with
	cache   map[string]cached
	hashes  map[string]map[string]FileInfo
	sigs    map[string]string
	changed map[string]time.Time
	kick    chan bool
	kept    map[string]bool // hashes were written to disk since the start
	settle  time.Duration
	device  string       // this device's name
	at      atomic.Int64 // when the last look ended

	// Guarded by stateMu.
	state map[string]ModState
	ask   map[string]modAsk
	busy  bool
}

func newModWork() modWork {
	return modWork{cache: map[string]cached{}, hashes: map[string]map[string]FileInfo{}, sigs: map[string]string{}, changed: map[string]time.Time{},
		kick: make(chan bool, 1), kept: map[string]bool{}, settle: 15 * time.Second, state: map[string]ModState{}, ask: map[string]modAsk{}}
}

func modGame(g Game) Game {
	return Game{ID: g.ID + modSuffix, Name: g.Name, Procs: g.Procs, Exclude: []string{}, Original: []string{}}
}

func (e *Engine) modState(id string) *ModState {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	if m, ok := e.mods.state[id]; ok {
		return &m
	}
	return nil
}

func (e *Engine) setModState(id string, fn func(m *ModState)) {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	m := e.mods.state[id]
	fn(&m)
	e.mods.state[id] = m
}

func (e *Engine) modsBusy() bool {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return e.mods.busy
}

func (e *Engine) kickMods(force bool) {
	select {
	case e.mods.kick <- force:
	default:
		if force { // make sure a waiting ordinary look becomes a forced one
			select {
			case <-e.mods.kick:
			default:
			}
			select {
			case e.mods.kick <- true:
			default:
			}
		}
	}
}

func (e *Engine) modLoop() {
	runtime.LockOSThread() // so the low priority stays with this worker
	lowPriority()
	force := false
	for {
		e.modRun(force)
		e.mods.at.Store(time.Now().UnixNano())
		select {
		case force = <-e.mods.kick:
		case <-time.After(e.modWait()):
			force = false
		}
	}
}

// modWait: mods rarely change, so they are looked at every 15 minutes, and sooner only while something is going on.
// Closing a game, opening the window, Sync now and news from another device don't wait for this.
func (e *Engine) modWait() time.Duration {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	wait := modsEvery
	for _, m := range e.mods.state {
		switch m.Status {
		case "settling", "checking", "offline":
			wait = min(wait, 20*time.Second)
		case "missing", "error":
			wait = min(wait, 2*time.Minute)
		}
	}
	return wait
}

// modRun looks at every game's mods once.
func (e *Engine) modRun(force bool) {
	e.mu.Lock()
	hub, user, pass, manual := e.cfg.Hub, e.cfg.User, e.cfg.Pass, e.cfg.Manual
	games := e.games()
	mine := map[string]LocalGame{}
	for id, lg := range e.cfg.Mods {
		mine[id] = *lg
	}
	e.mods.device = e.cfg.Device
	e.mu.Unlock()
	if !force && e.anyOpen() { // never while somebody plays; closing the game brings the next look
		e.stateMu.Lock()
		for id, s := range e.mods.state {
			if slices.Contains([]string{"checking", "settling", "sending", "getting"}, s.Status) {
				s.Status, s.Percent = "playing", 0
				e.mods.state[id] = s
			}
		}
		e.stateMu.Unlock()
		return
	}
	m := &e.mods
	if key := hub + "\x00" + user + "\x00" + pass; m.hub == nil || m.key != key {
		if s, ok := m.hub.(*share); ok {
			s.close()
		}
		m.hub, m.key, m.cache = openHub(hub), key, map[string]cached{}
		if s, ok := m.hub.(*share); ok {
			s.user, s.pass = user, pass
		}
	}
	on := false
	there := map[string]bool{}
	if hub != "" {
		if _, err := m.hub.Stat(marker); err == nil {
			if list, err := m.hub.ReadDir("PyroSync/games"); err == nil || errors.Is(err, os.ErrNotExist) {
				on = true
				for _, d := range list {
					there[d.Name()] = true
				}
			}
		}
	}
	for _, g := range games {
		lg, here := mine[g.ID]
		switch {
		case here && !on:
			e.setModState(g.ID, func(s *ModState) { s.Folder, s.Status, s.Percent = lg.Folder, "offline", 0 })
		case here:
			e.modStep(modGame(g), g.ID, lg, manual, force)
		case !on:
		case there[g.ID+modSuffix]:
			all, _, err := readHistory(m.hub, m.cache, g.ID+modSuffix)
			hs := heads(all)
			if err == nil && len(hs) == 0 {
				e.stateMu.Lock()
				delete(m.state, g.ID)
				e.stateMu.Unlock()
			} else if err == nil {
				h := hs[len(hs)-1]
				e.setModState(g.ID, func(s *ModState) {
					*s = ModState{Status: "setup", Shared: true, From: h.Device, Made: h.Time, Size: h.Size, Files: len(h.Files)}
				})
			}
		default:
			e.stateMu.Lock()
			delete(m.state, g.ID)
			e.stateMu.Unlock()
		}
	}
}

func (e *Engine) modSay(g Game, format string, a ...any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.say(g, format, a...)
}

// modSave stores what a device last matched, unless its folder was changed meanwhile.
func (e *Engine) modSave(id string, lg LocalGame) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.cfg.Mods[id]
	if now == nil || now.Folder != lg.Folder {
		return errors.New("The mods folder was changed.")
	}
	*now = lg
	return e.save()
}

func badName(files []FileInfo) string {
	for _, f := range files {
		if !safePath(f.Path) || strings.ContainsAny(f.Path, `<>"|?*`) || strings.HasSuffix(f.Path, ".") || strings.HasSuffix(f.Path, " ") {
			return f.Path
		}
	}
	return ""
}

func (e *Engine) modHashFile(id string) string { return filepath.Join(e.dir, "mods", id+".json") }

// modHash reads only files that are new or changed since the last look.
func (e *Engine) modHash(id, root string, files []FileInfo) (string, error) {
	known := e.mods.hashes[id]
	if known == nil {
		var list []FileInfo
		readJSON(folder{}, e.modHashFile(id), &list)
		known = map[string]FileInfo{}
		for _, f := range list {
			known[f.Path] = f
		}
	}
	next, fresh := make(map[string]FileInfo, len(files)), 0
	all, done := total(files), int64(0)
	for i, f := range files {
		if k, ok := known[f.Path]; ok && k.Size == f.Size && k.Mod == f.Mod && k.Hash != "" {
			files[i].Hash = k.Hash
		} else {
			if (fresh%200 == 199 || f.Size > 50<<20) && e.anyOpen() {
				e.mods.hashes[id] = known // keep what was read so far
				return "", errPlaying
			}
			h, err := hashFile(filepath.Join(root, filepath.FromSlash(f.Path)))
			if err != nil {
				return "", errChanged
			}
			files[i].Hash = h
			known[f.Path] = files[i]
			fresh++
			if fresh%50 == 0 || f.Size > 50<<20 {
				e.setModState(id, func(s *ModState) { s.Status, s.Percent = "checking", percent(done, all) })
			}
		}
		done += f.Size
		next[f.Path] = files[i]
	}
	e.mods.hashes[id] = next
	if fresh > 0 || len(next) != len(known) || !e.mods.kept[id] {
		e.mods.kept[id] = true
		writeJSON(folder{}, e.modHashFile(id), files)
	}
	return contentHash(files), nil
}

func percent(a, b int64) int {
	if b <= 0 {
		return 0
	}
	return int(min(99, a*100/b))
}

func (e *Engine) modStep(g Game, id string, lg LocalGame, manual, force bool) {
	set := func(status, detail string) {
		e.setModState(id, func(s *ModState) { s.Folder, s.Status, s.Detail, s.Percent = lg.Folder, status, detail, 0 })
	}
	fail := func(err error) {
		if errors.Is(err, errChanged) {
			set("settling", "")
			return
		}
		if errors.Is(err, errPlaying) {
			set("playing", "")
			return
		}
		set("error", err.Error())
		e.mu.Lock()
		e.sayBad(g, "mods: "+err.Error())
		e.mu.Unlock()
	}
	e.stateMu.Lock()
	ask, asked := e.mods.ask[id]
	delete(e.mods.ask, id)
	e.stateMu.Unlock()
	if e.isRunning(g, e.running()) {
		set("playing", "")
		return
	}
	if !isDir(lg.Folder) {
		set("missing", "")
		return
	}
	files, err := listUpTo(lg.Folder, nil, maxModFiles, maxModBytes, "This folder is too big to be just mods (over 50 GB or 100,000 files).")
	if err != nil {
		fail(err)
		return
	}
	if bad := badName(files); bad != "" {
		fail(fmt.Errorf("%q has a name Windows can't use. Rename it to sync these mods.", bad))
		return
	}
	hash, err := e.modHash(id, lg.Folder, files)
	if err != nil {
		fail(err)
		return
	}
	if sig := signature(files); sig != e.mods.sigs[id] {
		e.mods.sigs[id], e.mods.changed[id] = sig, time.Now()
	}
	w := &watch{files: files, hash: hash, rules: g.Exclude}
	all, pending, err := readHistory(e.mods.hub, e.mods.cache, g.ID)
	if err != nil {
		fail(err)
		return
	}
	hs := heads(all)
	describe := func(status string) {
		e.setModState(id, func(s *ModState) {
			*s = ModState{Folder: lg.Folder, Status: status, Size: total(w.files), Files: len(w.files), Base: lg.Base, Heads: []string{}, Shared: len(hs) > 0}
			for _, h := range hs {
				s.Heads = append(s.Heads, h.ID)
				s.From, s.Made = h.Device, h.Time
			}
			for _, x := range all {
				s.Stored += x.stored
			}
		})
	}
	if pending {
		describe("settling")
		return
	}
	running := e.isRunning(g, e.running())
	find := func(v string) *Snapshot {
		for _, s := range all {
			if s.ID == v {
				return s
			}
		}
		return nil
	}
	if lg.Applying != "" { // cut off while changing files: finish it
		if running {
			describe("behind")
			return
		}
		if s := find(lg.Applying); s != nil {
			if err := e.modPull(g, id, &lg, w, s, all); err != nil {
				fail(err)
				return
			}
		} else {
			lg.Applying = ""
			if err := e.modSave(id, lg); err != nil {
				return
			}
		}
	}
	known := slices.ContainsFunc(all, func(s *Snapshot) bool { return s.Hash == w.hash })
	if asked {
		if running {
			describe("behind")
			return
		}
		var err error
		switch s := find(ask.version); {
		case ask.what == "local" && len(w.files) > 0:
			if _, err = e.modPush(g, id, &lg, w, hs, "kept", false); err == nil {
				e.modSay(g, "kept this device's mods")
			}
		case s != nil:
			if !known && len(w.files) > 0 { // what is here stays in the history
				if _, err = e.modPush(g, id, &lg, w, hs, "aside", true); err != nil {
					break
				}
				all, _, _ = readHistory(e.mods.hub, e.mods.cache, g.ID)
			}
			if err = e.modPull(g, id, &lg, w, s, all); err == nil && (ask.what == "back" || len(hs) > 1) {
				_, err = e.modPush(g, id, &lg, w, hs, map[bool]string{true: "restored", false: "kept"}[ask.what == "back"], false)
			}
			if err == nil {
				e.modSay(g, "switched to the mods from %s", s.Device)
			}
		default:
			err = errors.New("That version isn't there any more.")
		}
		if err != nil {
			fail(err)
			return
		}
		if all, _, err = readHistory(e.mods.hub, e.mods.cache, g.ID); err != nil {
			fail(err)
			return
		}
		hs = heads(all)
	}
	todo, head := decide(g, &lg, w, hs, all)
	switch todo {
	case "none":
		describe("empty")
	case "same":
		if lg.Base != head.ID || lg.BaseHash != w.hash {
			lg.Base, lg.BaseHash, lg.Rules = head.ID, w.hash, w.rules
			e.modSave(id, lg)
		}
		describe("ok")
	case "up":
		wait := e.mods.settle
		if force {
			wait = min(wait, 3*time.Second)
		}
		switch {
		case manual && !force:
			describe("up")
			return
		case time.Since(e.mods.changed[id]) < wait:
			describe("settling")
			return
		}
		describe("sending")
		if _, err := e.modPush(g, id, &lg, w, hs, "", false); err != nil {
			fail(err)
			return
		}
		e.modSay(g, "uploaded this device's mods")
		if all, _, err = readHistory(e.mods.hub, e.mods.cache, g.ID); err == nil {
			hs = heads(all)
		}
		describe("ok")
	case "down":
		switch {
		case running:
			describe("behind")
			return
		case manual && !force:
			describe("down")
			return
		}
		describe("getting")
		if err := e.modPull(g, id, &lg, w, head, all); err != nil {
			fail(err)
			return
		}
		e.modSay(g, "downloaded newer mods from %s", head.Device)
		describe("ok")
	case "ask":
		status := "conflict"
		if len(w.files) == 0 {
			status = "gone"
		}
		was := e.modState(id)
		describe(status)
		e.setModState(id, func(s *ModState) {
			s.Choices = []Choice{}
			if len(w.files) > 0 && !slices.ContainsFunc(hs, func(h *Snapshot) bool { return h.Hash == w.hash }) {
				s.Choices = append(s.Choices, Choice{ID: "local", Device: e.mods.device, Saved: newest(w.files), Size: total(w.files)})
			}
			for _, h := range hs {
				s.Choices = append(s.Choices, Choice{ID: h.ID, Device: h.Device, Saved: h.Time, Size: h.Size})
			}
		})
		if was == nil || was.Status != status {
			e.mu.Lock()
			e.tell(g.Name+": which mods do you want to keep?", "Open PyroSync on this device to choose.")
			e.mu.Unlock()
		}
	}
}

// modKept are the versions shown and protected: the newest few, and every one still open.
func modKept(all []*Snapshot) (out []*Snapshot) {
	hs := heads(all)
	for i, s := range all {
		if len(all)-i <= modKeep || slices.Contains(hs, s) {
			out = append(out, s)
		}
	}
	return
}

// holds is the zip a file of this version is in.
func (s *Snapshot) holds(f FileInfo) string {
	if f.In != "" {
		return f.In
	}
	return path.Base(s.file)
}

func (e *Engine) modPush(g Game, id string, lg *LocalGame, w *watch, parents []*Snapshot, reason string, aside bool) (*Snapshot, error) {
	e.setBusy(true)
	defer e.setBusy(false)
	hub := e.mods.hub
	all, _, err := readHistory(hub, e.mods.cache, g.ID)
	if err != nil {
		return nil, err
	}
	have, zips, stored := map[string]string{}, map[string]bool{}, int64(0)
	for _, s := range all {
		zips[path.Base(s.file)] = true
		stored += s.stored
	}
	size := total(w.files)
	if stored < 3*size+1<<30 { // otherwise start a complete zip, so old leftovers can be cleaned up
		for _, s := range modKept(all) {
			for _, f := range s.Files {
				if z := s.holds(f); zips[z] {
					have[f.Hash] = z
				}
			}
		}
	}
	now := time.Now()
	s := &Snapshot{ID: newID(8), Game: g.ID, DeviceID: e.cfg.DeviceID, Device: e.mods.device, Time: now.Unix(), Saved: newest(w.files),
		Hash: w.hash, Size: size, Reason: reason, Aside: aside, Files: slices.Clone(w.files), Exclude: []string{}}
	if s.Files == nil {
		s.Files = []FileInfo{}
	}
	s.descend(parents)
	s.st, s.file = hub, e.newFile(s)
	need, send := map[string]bool{}, int64(0)
	used := map[string]bool{}
	for i, f := range s.Files {
		if z, ok := have[f.Hash]; ok {
			s.Files[i].In = z
			used[z] = true
		} else if !need[f.Hash] {
			need[f.Hash] = true
			send += f.Size
		}
	}
	if err := e.modWrite(id, s, lg.Folder, need, send); err != nil {
		return nil, err
	}
	for z := range used { // another device may have tidied up meanwhile
		if _, err := hub.Stat(gameDir(g.ID) + "/snapshots/" + z); err != nil {
			hub.Remove(s.file)
			return nil, errChanged
		}
	}
	if !aside {
		lg.Base, lg.BaseHash, lg.Rules = s.ID, w.hash, w.rules
		if err := e.modSave(id, *lg); err != nil {
			hub.Remove(s.file) // turned off, moved or deleted while this was uploading
			return nil, err
		}
	}
	e.modPrune(g.ID)
	return s, nil
}

func (e *Engine) setBusy(on bool) {
	e.stateMu.Lock()
	e.mods.busy = on
	e.stateMu.Unlock()
}

func (e *Engine) modWrite(id string, s *Snapshot, root string, need map[string]bool, all int64) (err error) {
	if err = s.st.MkdirAll(path.Dir(s.file)); err != nil {
		return err
	}
	tmp := s.file + ".pyrosync-tmp"
	out, err := s.st.Create(tmp)
	if err != nil {
		return err
	}
	defer func() {
		out.Close()
		if err != nil {
			s.st.Remove(tmp)
		}
	}()
	buf := bufio.NewWriterSize(out, 1<<20)
	z := zip.NewWriter(buf)
	z.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) { return flate.NewWriter(w, flate.BestSpeed) })
	f, err := z.Create("snapshot.json")
	if err != nil {
		return err
	}
	if err = json.NewEncoder(f).Encode(s); err != nil {
		return err
	}
	p := &progress{e: e, id: id, status: "sending", all: all}
	for _, x := range s.Files {
		if x.In != "" || !need[x.Hash] {
			continue
		}
		delete(need, x.Hash)
		in, e := os.Open(filepath.Join(root, filepath.FromSlash(x.Path)))
		if e != nil {
			return errChanged
		}
		w, e := z.Create("data/" + x.Hash)
		if e != nil {
			in.Close()
			return e
		}
		h := sha256.New()
		_, e = io.Copy(io.MultiWriter(w, h, p), in)
		in.Close()
		if e != nil {
			return e
		}
		if hex.EncodeToString(h.Sum(nil)) != x.Hash {
			return errChanged
		}
	}
	if err = z.Close(); err != nil {
		return err
	}
	if err = buf.Flush(); err != nil {
		return err
	}
	if err = out.Sync(); err != nil {
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	return s.st.Rename(tmp, s.file)
}

type progress struct {
	e         *Engine
	id        string
	status    string
	all, done int64
	shown     time.Time
	slow      bool
}

const whilePlaying = 4 << 20 // bytes a second

var errPlaying = errors.New("a game was opened")

// Write counts, and slows a copy down to a trickle once a game is opened.
func (p *progress) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if p.slow {
		time.Sleep(time.Duration(len(b)) * time.Second / whilePlaying)
	}
	if time.Since(p.shown) > time.Second {
		p.shown = time.Now()
		p.slow = p.e.anyOpen()
		p.e.setModState(p.id, func(s *ModState) { s.Status, s.Percent = p.status, percent(p.done, p.all) })
	}
	return len(b), nil
}

// ahead reads a zip on a server in big pieces; unpacking asks for 4 KB at a time, each a trip over the network.
type ahead struct {
	r   io.ReaderAt
	buf []byte
	at  int64
	n   int
}

func (a *ahead) ReadAt(p []byte, off int64) (int, error) {
	if len(p) >= len(a.buf) {
		return a.r.ReadAt(p, off)
	}
	if off < a.at || off+int64(len(p)) > a.at+int64(a.n) {
		n, err := a.r.ReadAt(a.buf, off)
		if n == 0 && err != nil {
			a.n = 0
			return 0, err
		}
		a.at, a.n = off, n
	}
	n := copy(p, a.buf[off-a.at:a.n])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// modPull makes the mods folder match a version. Everything is downloaded and checked first; only then
// are files swapped, and if that is cut off the next look finishes it.
func (e *Engine) modPull(g Game, id string, lg *LocalGame, w *watch, s *Snapshot, all []*Snapshot) error {
	e.setBusy(true)
	defer e.setBusy(false)
	here := map[string]FileInfo{}
	for _, f := range w.files {
		here[f.Path] = f
	}
	want := map[string]bool{}
	zips := map[string]map[string]bool{} // zip -> hashes needed from it
	size := int64(0)
	var put []FileInfo
	for _, f := range s.Files {
		want[f.Path] = true
		if here[f.Path].Hash == f.Hash {
			continue
		}
		put = append(put, f)
		z := s.holds(f)
		if zips[z] == nil {
			zips[z] = map[string]bool{}
		}
		if !zips[z][f.Hash] {
			zips[z][f.Hash] = true
			size += f.Size
		}
	}
	stage := filepath.Join(lg.Folder, modStage)
	os.RemoveAll(stage)
	defer os.RemoveAll(stage)
	if len(put) > 0 {
		if err := os.MkdirAll(stage, 0o755); err != nil {
			return err
		}
	}
	p := &progress{e: e, id: id, status: "getting", all: size}
	for name, hashes := range zips {
		if err := e.modFetch(g.ID, name, hashes, stage, p); err != nil {
			return err
		}
	}
	if e.isRunning(g, e.running()) {
		return errPlaying
	}
	now, err := listUpTo(lg.Folder, nil, maxModFiles, maxModBytes, "")
	if err != nil {
		return err
	}
	if signature(now) != signature(w.files) {
		return errChanged
	}
	lg.Applying = s.ID
	if err := e.modSave(id, *lg); err != nil {
		return err
	}
	for _, f := range w.files { // first, so a changed upper or lower case letter in a name comes out right
		if want[f.Path] {
			continue
		}
		full := filepath.Join(lg.Folder, filepath.FromSlash(f.Path))
		os.Chmod(full, 0o666)
		if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for d := filepath.Dir(full); len(d) > len(lg.Folder); d = filepath.Dir(d) {
			if os.Remove(d) != nil {
				break
			}
		}
	}
	left := map[string]int{}
	for _, f := range put {
		left[f.Hash]++
	}
	for _, f := range put {
		dst, src := filepath.Join(lg.Folder, filepath.FromSlash(f.Path)), filepath.Join(stage, f.Hash)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if left[f.Hash]--; left[f.Hash] > 0 { // the same file is needed more than once
			src += "-" + fmt.Sprint(left[f.Hash])
			if err := copyFile(filepath.Join(stage, f.Hash), src); err != nil {
				return err
			}
		}
		os.Chmod(dst, 0o666) // mods are often unpacked read-only, which Windows won't replace
		if err := os.Rename(src, dst); err != nil {
			return err
		}
		t := time.Unix(0, f.Mod)
		os.Chtimes(dst, t, t)
	}
	os.RemoveAll(stage)
	if w.files, err = listUpTo(lg.Folder, nil, maxModFiles, maxModBytes, ""); err != nil {
		return err
	}
	if w.hash, err = e.modHash(id, lg.Folder, w.files); err != nil {
		return err
	}
	e.mods.sigs[id] = signature(w.files)
	lg.Applying, lg.Base, lg.BaseHash, lg.Rules = "", s.ID, w.hash, w.rules
	return e.modSave(id, *lg)
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if e := out.Close(); err == nil {
		err = e
	}
	return err
}

// modFetch unpacks some files from one zip on the share and checks each one.
func (e *Engine) modFetch(game, name string, hashes map[string]bool, stage string, p *progress) error {
	if !snapName.MatchString(name) {
		return errors.New("This version of the mods is damaged. Nothing was changed.")
	}
	f, err := e.mods.hub.Open(gameDir(game) + "/snapshots/" + name)
	if err != nil {
		return fmt.Errorf("Part of these mods isn't on the server any more. Nothing was changed: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	z, err := zip.NewReader(&ahead{r: f, buf: make([]byte, 1<<20)}, fi.Size())
	if err != nil {
		return err
	}
	for _, x := range z.File {
		hash, ok := strings.CutPrefix(x.Name, "data/")
		if !ok || !hashes[hash] {
			continue
		}
		r, err := x.Open()
		if err != nil {
			return err
		}
		out, err := os.Create(filepath.Join(stage, hash))
		if err != nil {
			r.Close()
			return err
		}
		h := sha256.New()
		_, err = io.Copy(io.MultiWriter(out, h, p), r)
		r.Close()
		if e := out.Close(); err == nil {
			err = e
		}
		if err != nil {
			return err
		}
		if hex.EncodeToString(h.Sum(nil)) != hash {
			return errors.New("A mod file is damaged on the server. Nothing was changed.")
		}
		delete(hashes, hash)
	}
	if len(hashes) > 0 {
		return errors.New("Some of these mods are missing on the server. Nothing was changed.")
	}
	return nil
}

// modPrune removes old versions, but never a zip that a kept version still takes files from.
func (e *Engine) modPrune(game string) {
	all, _, err := readHistory(e.mods.hub, e.mods.cache, game)
	if err != nil {
		return
	}
	keep := map[string]bool{}
	for _, s := range modKept(all) {
		keep[path.Base(s.file)] = true
		for _, f := range s.Files {
			keep[s.holds(f)] = true
		}
	}
	for _, s := range all {
		if !keep[path.Base(s.file)] {
			e.mods.hub.Remove(s.file)
			delete(e.mods.cache, s.file)
		}
	}
}

func overlaps(a, b string) bool {
	if runtime.GOOS == "windows" {
		a, b = strings.ToLower(a), strings.ToLower(b)
	}
	return inside(a, b) || inside(b, a)
}

// setMods points this device at a game's mods folder, or stops syncing them here.
func (e *Engine) setMods(id, dir string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.hubErr() == "" {
		e.readGames()
	}
	g, err := e.game(id)
	if err != nil {
		return err
	}
	drop := func() {
		e.stateMu.Lock()
		delete(e.mods.state, id)
		delete(e.mods.ask, id)
		e.stateMu.Unlock()
	}
	if dir = strings.Trim(strings.TrimSpace(dir), `"`); dir == "" {
		delete(e.cfg.Mods, id)
		drop()
		e.kickMods(false)
		return e.save()
	}
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) {
		return errors.New("Give the full path of the folder.")
	}
	home, _ := os.UserHomeDir()
	if dir == filepath.Dir(dir) || inside(home, dir) {
		return errors.New("That's too much to sync. Choose the mods folder itself.")
	}
	if isDir(dir) {
		if sub, program := gameFolder(dir); program != "" {
			if sub == "" {
				return fmt.Errorf("That's the game's own folder (it has %s in it). Choose the mods folder inside it, or make one there first.", program)
			}
			dir = filepath.Join(dir, sub)
		}
	} else if !isDir(filepath.Dir(dir)) {
		return errors.New("That folder doesn't exist on this device.")
	}
	if _, local := e.hub.(folder); local && e.cfg.Hub != "" && overlaps(dir, e.cfg.Hub) {
		return errors.New("That's the shared folder. Choose the folder the game loads mods from.")
	}
	for other, lg := range e.cfg.Games {
		if lg.Folder != "" && overlaps(dir, lg.Folder) {
			if o, err := e.game(other); err == nil {
				return fmt.Errorf("That overlaps with the saves of %s, which already sync. Choose a separate mods folder.", o.Name)
			}
		}
	}
	for other, lg := range e.cfg.Mods {
		if other != id && overlaps(dir, lg.Folder) {
			return errors.New("Another game's mods already use that folder.")
		}
	}
	made := !isDir(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if _, err := listUpTo(dir, nil, maxModFiles, maxModBytes, "This folder is too big to be just mods (over 50 GB or 100,000 files)."); err != nil {
		return err
	}
	if lg := e.cfg.Mods[id]; lg == nil || lg.Folder != dir || made {
		if e.cfg.Mods == nil {
			e.cfg.Mods = map[string]*LocalGame{}
		}
		e.cfg.Mods[id] = &LocalGame{Folder: dir}
		drop()
		e.setModState(id, func(s *ModState) { s.Folder, s.Status = dir, "checking" })
		e.say(g, "now syncs its mods here")
	}
	e.kickMods(true)
	return e.save()
}

// gameFolder recognises a game's own folder by a program in it, and names the mods folder inside if there is one.
func gameFolder(dir string) (mods, program string) {
	list, _ := os.ReadDir(dir)
	for _, x := range list {
		l := strings.ToLower(x.Name())
		if x.IsDir() && l == "mods" {
			mods = x.Name()
		}
		if !x.IsDir() && program == "" && (strings.HasSuffix(l, ".exe") || strings.HasSuffix(l, ".x86_64")) {
			program = x.Name()
		}
	}
	return
}

// chooseMods answers a question about mods, or goes back to an older version. The worker does the copying.
func (e *Engine) chooseMods(id, what, version string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	g, err := e.game(id)
	if err != nil {
		return err
	}
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	if lg := e.cfg.Mods[id]; lg == nil {
		return errors.New("Choose the mods folder on this device first.")
	}
	if !slices.Contains([]string{"local", "take", "back"}, what) {
		return errors.New("There's no such choice.")
	}
	if e.isRunning(g, e.running()) {
		return fmt.Errorf("Close %s first.", g.Name)
	}
	e.stateMu.Lock()
	e.mods.ask[id] = modAsk{what, version}
	s := e.mods.state[id]
	s.Status, s.Percent, s.Choices = "checking", 0, nil
	e.mods.state[id] = s
	e.stateMu.Unlock()
	e.kickMods(true)
	return nil
}

// modHistory lists the versions that can be gone back to, newest first.
func (e *Engine) modHistory(id string) ([]HistoryItem, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.game(id); err != nil {
		return nil, err
	}
	all, _, err := e.snapshots(id + modSuffix)
	if err != nil {
		return nil, err
	}
	hs := heads(all)
	out := []HistoryItem{}
	for _, s := range modKept(all) {
		out = append(out, HistoryItem{ID: s.ID, Device: s.Device, Time: s.Time, Saved: s.Time, Size: s.Size, Reason: s.Reason, Current: slices.Contains(hs, s)})
	}
	slices.Reverse(out)
	return out, nil
}

// PhoneMods is a game's mods as the phone shows them.
type PhoneMods struct {
	Size    int64        `json:"size"`
	From    string       `json:"from"`
	Made    int64        `json:"made"`
	Devices []PhoneModOn `json:"devices"`
}

type PhoneModOn struct {
	Device string `json:"device"`
	Status string `json:"status"`
	Latest bool   `json:"latest"`
}

func (e *Engine) phoneMods(id string, devs []DeviceInfo) *PhoneMods {
	any := slices.ContainsFunc(devs, func(d DeviceInfo) bool { _, ok := d.Mods[id]; return ok })
	if !any {
		return nil
	}
	p := &PhoneMods{Devices: []PhoneModOn{}}
	ids := map[string]bool{}
	told := false
	for _, d := range devs { // the device that knows of the newest version tells about it
		if m := d.Mods[id]; len(m.Heads) > 0 && m.Made >= p.Made {
			told = true
			if m.Status == "ok" || p.Size == 0 {
				p.Size = m.Size
			}
			p.From, p.Made, ids = m.From, m.Made, map[string]bool{}
			for _, h := range m.Heads {
				ids[h] = true
			}
		}
	}
	if !told { // only devices on an older version
		all, _, err := e.snapshots(id + modSuffix)
		if err != nil {
			return nil
		}
		for _, h := range heads(all) {
			p.Size, p.From, p.Made = h.Size, h.Device, h.Time
			ids[h.ID] = true
		}
	}
	for _, d := range devs {
		if m, ok := d.Mods[id]; ok {
			p.Devices = append(p.Devices, PhoneModOn{d.Name, m.Status, ids[m.Base]})
		}
	}
	return p
}

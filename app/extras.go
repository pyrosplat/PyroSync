package main

import (
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Settings shared by every device.
type Shared struct {
	Keep int `json:"keep"` // newest versions kept per game
	Days int `json:"days"` // plus one a day for this many days
	// NoAuto: install updates only when asked.
	NoAuto bool `json:"noAuto"`
	// Idle: minutes without input before play time stops counting. 0 is the usual 10, -1 is never.
	Idle int `json:"idle"`
}

const settingsFile = "PyroSync/settings.json"

func (s Shared) ok() bool {
	return s.Keep >= 3 && s.Keep <= 500 && s.Days >= 0 && s.Days <= 365 && s.Idle >= -1 && s.Idle <= 240
}

// readShared picks up the shared settings. If they can't be read, the last known ones stay in force, so a
// hiccup never makes this device clean up more than it should.
func (e *Engine) readShared() {
	var s Shared
	if readJSON(e.hub, settingsFile, &s) == nil && s.ok() && s != e.cfg.Shared {
		e.cfg.Shared = s
		if !e.quiet {
			e.save()
		}
	}
}

func (e *Engine) setShared(s Shared) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	if !s.ok() {
		return errors.New("Keep between 3 and 500 versions, and daily copies for up to 365 days.")
	}
	if err := writeJSON(e.hub, settingsFile, s); err != nil {
		return err
	}
	e.readGames() // a phone that was just opened may not know them yet
	e.cfg.Shared = s
	for _, g := range e.games() {
		e.prune(g.ID)
	}
	return e.save()
}

// The theme has a file of its own, so a device on an older version that saves the settings can't lose it.
const themeOnShare = "PyroSync/theme.json"

type sharedTheme struct {
	Name string `json:"name"`
}

// readTheme follows the theme chosen last on any device. One chosen while the share was out of reach is sent now.
func (e *Engine) readTheme() {
	if e.cfg.ThemeNew {
		if writeJSON(e.hub, themeOnShare, sharedTheme{e.cfg.Theme}) == nil {
			e.cfg.ThemeNew = false
			e.save()
		}
		return
	}
	var t sharedTheme
	if readJSON(e.hub, themeOnShare, &t) == nil && t.Name != e.cfg.Theme && slices.Contains(themes, t.Name) {
		e.cfg.Theme = t.Name
		e.save()
	}
}

func (e *Engine) setTheme(name string) error {
	if !slices.Contains(themes, name) {
		return errors.New("There's no theme with that name.")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cfg.Theme, e.cfg.ThemeNew = name, true
	if e.hubErr() == "" {
		e.readTheme()
	}
	e.stateMu.Lock()
	e.state.Theme = name
	e.stateMu.Unlock()
	return e.save()
}

// A sync request asks every device to upload and download now instead of waiting.
type syncRequest struct {
	ID     string `json:"id"`
	Time   int64  `json:"time"`
	By     string `json:"by"`
	Update bool   `json:"update"` // install the waiting update too
}

const requestFile = "PyroSync/requests/sync.json"

func (e *Engine) readRequest() (r syncRequest) {
	readJSON(e.hub, requestFile, &r)
	return
}

func (e *Engine) syncAll(update bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	return writeJSON(e.hub, requestFile, syncRequest{newID(6), time.Now().Unix(), e.cfg.Device, update})
}

// Pins: a file named after the version. It may hold a name the person gave it.
type pinInfo struct {
	Name string `json:"name"`
	Time int64  `json:"time"`
}

func (e *Engine) pinNames(id string) (map[string]string, error) {
	pins, err := e.pins(id)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for p := range pins {
		var i pinInfo
		readJSON(e.hub, gameDir(id)+"/pins/"+p, &i) // an empty file is a pin without a name
		out[p] = i.Name
	}
	return out, nil
}

// snapshotNow pins the newest version under a name. On a PC, sync first so it holds this device's saves.
func (e *Engine) snapshotNow(id, name string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	all, _, err := e.snapshots(id)
	if err != nil {
		return err
	}
	hs := heads(all)
	if len(hs) == 0 {
		return errors.New("There are no saves to keep yet.")
	}
	if len(hs) > 1 {
		return errors.New("Choose which saves to keep first.")
	}
	here := func(w *watch, s *Snapshot) bool { g, err := e.game(id); return err == nil && g.here(w, s) }
	places := e.folders(id)
	for _, lg := range places { // another folder may just be waiting for the game to close
		if w := e.watch[lg.at(id)]; w != nil && len(w.files) > 0 && !here(w, hs[0]) && (len(places) == 1 || w.hash != lg.BaseHash) {
			return errors.New("This device's saves aren't the latest yet. Wait for them to sync, then try again.")
		}
	}
	name = strings.TrimSpace(name)
	if r := []rune(name); len(r) > 60 {
		name = string(r[:60])
	}
	if name == "" {
		name = "Snapshot"
	}
	if err := writeJSON(e.hub, gameDir(id)+"/pins/"+hs[0].ID, pinInfo{name, time.Now().Unix()}); err != nil {
		return err
	}
	if g, err := e.game(id); err == nil {
		e.say(g, "saved a snapshot: %s", name)
	}
	return nil
}

// Warn says the game probably saves somewhere else.
type Warn struct {
	Path string `json:"path"` // where newer saves were found, if anywhere
	Name string `json:"name"`
}

const (
	suspectAfter = 10 * 60 // seconds of play without a save here before looking elsewhere
	surelyAfter  = 25 * 60 // and before saying so even if nothing newer was found
)

// checkFolder runs a minute after a game closes. A long session that left no trace here means the wrong folder.
func (e *Engine) checkFolder(g Game, lg *LocalGame, w *watch) {
	s := w.last
	w.last = nil
	if max(newest(w.files), e.savedLast(g.ID)) >= s.S-60 {
		if lg.Warn != nil {
			lg.Warn = nil
			e.save()
		}
		return
	}
	if s.E-s.S < suspectAfter {
		return
	}
	folderNow, hub := lg.Folder, e.cfg.Hub
	var known []string
	for _, x := range e.folders(g.ID) {
		known = append(known, x.Folder)
	}
	go func() { // searching disks can take a while
		var found *Warn
		if g.Builtin {
			for _, f := range e.detect(g, hub) {
				if !slices.Contains(known, f.Path) && f.Saved >= s.S-60 {
					found = &Warn{f.Path, f.Name}
					break
				}
			}
		}
		if found == nil && s.E-s.S >= surelyAfter {
			found = &Warn{}
		}
		if found == nil {
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		if now := e.cfg.Games[g.ID]; now != nil && now.Folder == folderNow {
			now.Warn = found
			e.save()
			e.say(g, "played, but nothing was saved in the synced folder")
			e.tell(g.Name+" may be saving somewhere else", "Nothing new was saved in the folder PyroSync watches. Open PyroSync to check it.")
		}
	}()
}

// copyOut keeps a second copy of the shared folder on this device, laid out the same way, so it can be
// chosen as the shared folder if the server is ever lost.
func (e *Engine) copyOut() {
	if e.cfg.Copy == "" || e.quiet || time.Since(e.copied) < time.Minute {
		return
	}
	e.copied = time.Now()
	e.copyErr = ""
	if !isDir(e.cfg.Copy) {
		e.copyErr = "The folder for the second copy can't be found: " + e.cfg.Copy
		return
	}
	dst := folder{e.cfg.Copy}
	one := func(name string) error {
		in, err := e.hub.Open(name)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := dst.MkdirAll(path.Dir(name)); err != nil {
			return err
		}
		tmp := name + ".pyrosync-tmp"
		out, err := dst.Create(tmp)
		if err != nil {
			return err
		}
		if _, err = io.Copy(out, in); err == nil {
			err = out.Sync()
		}
		if e := out.Close(); err == nil {
			err = e
		}
		if err != nil {
			dst.Remove(tmp)
			return err
		}
		return dst.Rename(tmp, name)
	}
	same := func(name string, size int64) bool {
		fi, err := dst.Stat(name)
		return err == nil && fi.Size() == size
	}
	err := func() error {
		if _, err := dst.Stat(marker); err != nil {
			if err := one(marker); err != nil {
				return err
			}
		}
		for _, g := range e.games() {
			dir := gameDir(g.ID)
			if !g.Builtin {
				if fi, err := e.hub.Stat(dir + "/game.json"); err == nil && !same(dir+"/game.json", fi.Size()) {
					if err := one(dir + "/game.json"); err != nil {
						return err
					}
				}
			}
			if _, err := e.hub.Stat(dir + "/options.json"); err == nil {
				if err := one(dir + "/options.json"); err != nil {
					return err
				}
			}
			pins, err := e.pins(g.ID)
			if err != nil {
				return err
			}
			for p := range pins {
				if _, err := dst.Stat(dir + "/pins/" + p); err != nil {
					if err := one(dir + "/pins/" + p); err != nil && !errors.Is(err, os.ErrNotExist) {
						return err
					}
				}
			}
			all, _, err := e.snapshots(g.ID)
			if err != nil {
				return err
			}
			here := map[string]bool{}
			for _, s := range all {
				here[path.Base(s.file)] = true
				if !same(s.file, s.stored) {
					if err := one(s.file); err != nil && !errors.Is(err, os.ErrNotExist) {
						return err
					}
				}
			}
			// Old copies stay well past the share's own clean-up, so a mistake there can still be undone.
			list, _ := dst.ReadDir(dir + "/snapshots")
			gone := []string{}
			for _, f := range list {
				if snapName.MatchString(f.Name()) && !here[f.Name()] && !pinnedFile(dst, dir, f.Name()) {
					gone = append(gone, f.Name())
				}
			}
			slices.Sort(gone)
			for len(gone) > e.shared().Keep {
				dst.Remove(dir + "/snapshots/" + gone[0])
				gone = gone[1:]
			}
		}
		return nil
	}()
	if err != nil {
		e.copyErr = "The second copy isn't up to date: " + err.Error()
		return
	}
	e.copyAt = time.Now().Unix()
}

func pinnedFile(dst storage, dir, name string) bool {
	id := strings.TrimSuffix(name[strings.LastIndexByte(name, '-')+1:], ".zip")
	_, err := dst.Stat(dir + "/pins/" + id)
	return err == nil
}

func (e *Engine) setCopy(dir string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if dir = strings.TrimSpace(dir); dir != "" {
		dir = filepath.Clean(dir)
		if !filepath.IsAbs(dir) || !isDir(dir) {
			return errors.New("That folder doesn't exist on this device.")
		}
		if _, local := e.hub.(folder); local && (inside(dir, e.cfg.Hub) || inside(e.cfg.Hub, dir)) {
			return errors.New("Choose a folder outside the shared one, best on another drive.")
		}
		for _, lg := range e.allFolders() {
			if inside(dir, lg.Folder) || inside(lg.Folder, dir) {
				return errors.New("Choose a folder outside the game's save folder.")
			}
		}
	}
	e.cfg.Copy, e.copied, e.copyAt, e.copyErr = dir, time.Time{}, 0, ""
	return e.save()
}

func (e *Engine) shared() Shared {
	if e.cfg.Shared.ok() {
		return e.cfg.Shared
	}
	return Shared{Keep: keepNewest, Days: keepDays, NoAuto: e.cfg.Shared.NoAuto, Idle: e.cfg.Shared.Idle}
}

// tell shows a desktop notification.
func (e *Engine) tell(title, text string) {
	if e.notify != nil && !e.cfg.Silent {
		go e.notify(title, text)
	}
}

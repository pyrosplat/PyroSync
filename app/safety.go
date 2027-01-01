package main

import (
	"archive/zip"
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// What counts as a save that may be damaged. It is the same for every game.
const (
	checkFrom   = 4 << 10 // saves smaller than this in total are too small to judge by size
	checkedZero = 64 << 20
)

func sizeText(n int64) string {
	switch {
	case n >= 1e6:
		return fmt.Sprintf("%.1f MB", float64(n)/1e6)
	case n > 0:
		return fmt.Sprintf("%d KB", max(1, (n+500)/1000))
	}
	return "empty"
}

// looksWrong says why these saves shouldn't replace the newest version without asking, or "".
func (e *Engine) looksWrong(g Game, root string, w *watch, s *Snapshot) string {
	if s == nil || g.Unchecked {
		return ""
	}
	was, now := without(s.Files, g.Exclude), without(w.files, g.covers(s))
	if len(was) == 0 || len(now) == 0 { // nothing left at all is already a question of its own
		return ""
	}
	old := map[string]FileInfo{}
	for _, f := range was {
		old[f.Path] = f
	}
	var empty []string
	for _, f := range now {
		o, ok := old[f.Path]
		if !ok || o.Size == 0 || o.Hash == f.Hash {
			continue
		}
		if f.Size == 0 || f.Size <= checkedZero && onlyZeros(filepath.Join(root, filepath.FromSlash(f.Path))) {
			empty = append(empty, path.Base(f.Path))
		}
	}
	switch gone := len(was) - len(now); {
	case len(empty) == 1:
		return empty[0] + " is blank now."
	case len(empty) > 1:
		return fmt.Sprintf("%s and %d more files are blank now.", empty[0], len(empty)-1)
	case gone >= 3 && gone*2 >= len(was):
		return fmt.Sprintf("%d of %d files are gone.", gone, len(was))
	}
	if a, b := total(was), total(now); a >= checkFrom && b*2 < a {
		return fmt.Sprintf("The saves shrank from %s to %s.", sizeText(a), sizeText(b))
	}
	return ""
}

// onlyZeros: a crash or power cut can leave a file with its size but nothing in it.
func onlyZeros(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 64<<10)
	any := false
	for {
		n, err := f.Read(buf)
		for _, c := range buf[:n] {
			if c != 0 {
				return false
			}
		}
		any = any || n > 0
		if err != nil {
			return any && err == io.EOF
		}
	}
}

// heldAnswer is a choice made on the phone for a save another device is holding back.
type heldAnswer struct {
	Hash string `json:"hash"`
	Keep bool   `json:"keep"`
}

func heldFile(device, game string) string {
	return "PyroSync/requests/held-" + device + "-" + game + ".json"
}

// hold keeps a doubtful save from being uploaded until somebody has looked. It returns true while waiting.
func (e *Engine) hold(g Game, lg *LocalGame, w *watch, gs *GameState, head *Snapshot) (bool, error) {
	if lg.Allow == w.hash {
		return false, nil
	}
	why := e.looksWrong(g, e.root(g, lg), w, head)
	if why == "" {
		return false, nil
	}
	var a heldAnswer
	file := heldFile(e.cfg.DeviceID, g.ID)
	if readJSON(e.hub, file, &a) == nil {
		if a.Hash != w.hash {
			if _, other := e.heldPlace(g.ID, a.Hash); other == nil {
				e.hub.Remove(file)
			}
		} else if a.Keep {
			lg.Allow = w.hash
			e.hub.Remove(file)
			return false, e.save()
		} else if !gs.Running {
			e.hub.Remove(file)
			return true, e.undoHeld(g, lg, w, head, gs)
		}
	}
	gs.Status, gs.Detail, gs.Hash = "held", why, w.hash
	if w.held != w.hash {
		w.held = w.hash
		e.say(g, "is holding back a save: %s", why)
		e.tell(g.Name+": is this save all right?", why+" It wasn't uploaded. Open PyroSync to choose.")
	}
	return true, nil
}

func (e *Engine) undoHeld(g Game, lg *LocalGame, w *watch, head *Snapshot, gs *GameState) error {
	if err := e.pull(g, lg, w, head); err != nil {
		return err
	}
	e.say(g, "put the last good save back")
	if gs != nil {
		gs.Status, gs.Saved, gs.Files, gs.Label = "ok", head.Saved, len(head.Files), head.Label
	}
	return nil
}

// answerHeld is the choice made on the device itself.
func (e *Engine) answerHeld(id string, keep bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if keep { // also possible while playing
		lg, w := e.heldPlace(id, "")
		if lg == nil {
			return errors.New("The saves changed. Check again in a moment.")
		}
		lg.Allow = w.hash
		return e.save()
	}
	lg, _ := e.heldPlace(id, "")
	if lg == nil {
		lg = e.cfg.Games[id]
	}
	g, w, all, err := e.readyAt(id, lg)
	if err != nil {
		return err
	}
	hs := heads(all)
	if len(hs) == 0 {
		return errors.New("There's no earlier save to go back to.")
	}
	return e.undoHeld(g, lg, w, hs[len(hs)-1], nil)
}

// answerFrom sends the choice from the phone to the device that is waiting.
func (e *Engine) answerFrom(id, device string, keep bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	for _, d := range e.devices() {
		if x := d.Games[id]; d.ID == device && x.Status == "held" && x.Hash != "" {
			return writeJSON(e.hub, heldFile(device, id), heldAnswer{x.Hash, keep})
		}
	}
	return errors.New("That device isn't waiting for an answer any more.")
}

// setCheck turns the check for damaged saves on or off for a game, on every device.
func (e *Engine) setCheck(id string, on bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	e.readGames()
	g, err := e.game(id)
	if err != nil || g.Unchecked == !on {
		return err
	}
	o := Options{Exclude: g.Exclude, Unchecked: !on}
	if was := e.cfg.Options[id]; was != nil {
		o.Procs = was.Procs
	}
	if err := writeJSON(e.hub, gameDir(id)+"/options.json", o); err != nil {
		return err
	}
	e.readGames()
	return nil
}

// ---- comparing two versions, and bringing back part of one

type diffRow struct {
	Path string `json:"p"`
	Kind string `json:"k"` // changed, old: only in the version looked at, new: only in the other one
	Old  int64  `json:"old"`
	New  int64  `json:"new"`
}

type diffView struct {
	Rows  []diffRow `json:"rows"`
	More  int       `json:"more"` // rows left out of the list
	Same  int       `json:"same"`
	Other string    `json:"other"` // the version compared with
	Pick  bool      `json:"pick"`  // files can be brought back from here
}

const showRows = 500

// version finds one in the shared history or this device's backups.
func (e *Engine) version(id, version string, all []*Snapshot) *Snapshot {
	for _, s := range append(slices.Clone(all), e.backups(id)...) {
		if s.ID == version {
			return s
		}
	}
	return nil
}

func (e *Engine) compare(id, a, b string) (*diffView, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	g, err := e.game(id)
	if err != nil {
		return nil, err
	}
	all, _, err := e.snapshots(id)
	if err != nil {
		return nil, err
	}
	hs := heads(all)
	x := e.version(id, a, all)
	var y *Snapshot
	if b != "" {
		y = e.version(id, b, all)
	} else if len(hs) > 0 {
		y = hs[len(hs)-1]
	}
	if x == nil || y == nil {
		return nil, errors.New("That version isn't there any more.")
	}
	v := &diffView{Rows: []diffRow{}, Other: y.ID}
	v.Pick = len(hs) == 1 && y == hs[0] && x != y
	old, now := g.both(x, y)
	at := map[string]FileInfo{}
	for _, f := range now {
		at[f.Path] = f
	}
	for _, f := range old {
		o, ok := at[f.Path]
		delete(at, f.Path)
		switch {
		case !ok:
			v.Rows = append(v.Rows, diffRow{f.Path, "old", f.Size, 0})
		case o.Hash != f.Hash:
			v.Rows = append(v.Rows, diffRow{f.Path, "changed", f.Size, o.Size})
		default:
			v.Same++
		}
	}
	for _, f := range at {
		v.Rows = append(v.Rows, diffRow{f.Path, "new", 0, f.Size})
	}
	sort.Slice(v.Rows, func(i, j int) bool { return v.Rows[i].Path < v.Rows[j].Path })
	if n := len(v.Rows); n > showRows {
		v.Rows, v.More = v.Rows[:showRows], n-showRows
	}
	return v, nil
}

// both gives the files two versions can be compared on.
func (g Game) both(a, b *Snapshot) (x, y []FileInfo) {
	return without(without(a.Files, g.covers(b)), g.Exclude), without(without(b.Files, g.covers(a)), g.Exclude)
}

// restoreSome makes a new version: the newest one, with some files or whole folders taken from an older one.
// Devices then download it like any other save.
func (e *Engine) restoreSome(id, version string, files, dirs []string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	g, err := e.game(id)
	if err != nil {
		return err
	}
	var w *watch
	if lg := e.cfg.Games[id]; lg != nil && lg.Folder != "" {
		if g, _, w, _, err = e.ready(id); err != nil {
			return err
		}
	}
	all, pending, err := e.snapshots(id)
	if err != nil {
		return err
	}
	hs := heads(all)
	src := e.version(id, version, all)
	switch {
	case src == nil:
		return errors.New("That version isn't there any more.")
	case pending:
		return errors.New("A newer version is still arriving. Try again in a moment.")
	case len(hs) != 1:
		return errors.New("Choose which saves to keep first.")
	case w != nil && !g.here(w, hs[0]):
		return errors.New("This device's saves aren't the latest yet. Wait for them to sync, then try again.")
	}
	head := hs[0]
	in := func(p string) bool {
		return slices.Contains(files, p) || slices.ContainsFunc(dirs, func(d string) bool { return d != "" && strings.HasPrefix(p, d+"/") })
	}
	from, to := g.both(src, head)
	take := map[string]FileInfo{}
	for _, f := range from {
		if in(f.Path) {
			take[f.Path] = f
		}
	}
	for _, f := range files {
		if _, ok := take[f]; !ok {
			return fmt.Errorf("%s can't be brought back from this version.", f)
		}
	}
	for _, d := range dirs {
		if !slices.ContainsFunc(from, func(f FileInfo) bool { return strings.HasPrefix(f.Path, d+"/") }) {
			return fmt.Errorf("The folder %s isn't in this version, so there's nothing to bring back.", d)
		}
	}
	drop := map[string]bool{} // newer files inside a folder that goes back as a whole
	for _, f := range to {
		if _, ok := take[f.Path]; !ok && in(f.Path) {
			drop[f.Path] = true
		}
	}
	var list []FileInfo
	for _, f := range head.Files {
		if _, ok := take[f.Path]; !ok && !drop[f.Path] {
			list = append(list, f)
		}
	}
	for _, f := range take {
		list = append(list, f)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
	hash := contentHash(list)
	if hash == head.Hash {
		return errors.New("Those files are already the same as in the latest save.")
	}
	open := func(s *Snapshot, name string) (*Snapshot, error) {
		c, err := fetch(s, filepath.Join(e.dir, name))
		if err == nil {
			err = verifySnapshot(c)
		}
		return c, err
	}
	defer os.Remove(filepath.Join(e.dir, "incoming.zip"))
	defer os.Remove(filepath.Join(e.dir, "incoming2.zip"))
	a, err := open(head, "incoming.zip")
	if err != nil {
		return err
	}
	b, err := open(src, "incoming2.zip")
	if err != nil {
		return err
	}
	now := time.Now()
	s := &Snapshot{ID: newID(8), Game: id, DeviceID: e.cfg.DeviceID, Device: e.cfg.Device, Time: now.Unix(), Saved: head.Saved,
		Hash: hash, Size: total(list), Label: head.Label, Reason: "some", Files: list, Exclude: g.covers(head)}
	if l := label("", id, list); l != "" {
		s.Label = l
	}
	s.descend(hs)
	s.st, s.file = e.hub, e.newFile(s)
	if err := joinSnapshots(s, a, b, take); err != nil {
		return err
	}
	e.mark(Mark{id, s.ID, s.Time, s.Size, s.Label, markKind(s.Reason)})
	what := fmt.Sprintf("%d files", len(take))
	if len(files)+len(dirs) == 1 {
		if what = "the folder "; len(files) == 1 {
			what = files[0]
		} else {
			what += dirs[0]
		}
	}
	e.say(g, "brought back %s from an earlier save", what)
	e.prune(id)
	return nil
}

// joinSnapshots writes s with the files in take from one zip and the rest from another.
func joinSnapshots(s, rest, from *Snapshot, take map[string]FileInfo) (err error) {
	index := func(x *Snapshot) (map[string]*zip.File, io.Closer, error) {
		c, z, err := openZip(x.st, x.file)
		if err != nil {
			return nil, nil, err
		}
		m := map[string]*zip.File{}
		for _, f := range z.File {
			m[f.Name] = f
		}
		return m, c, nil
	}
	a, ac, err := index(rest)
	if err != nil {
		return err
	}
	defer ac.Close()
	b, bc, err := index(from)
	if err != nil {
		return err
	}
	defer bc.Close()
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
	f, err := z.Create("snapshot.json")
	if err != nil {
		return err
	}
	if err = json.NewEncoder(f).Encode(s); err != nil {
		return err
	}
	for _, x := range s.Files {
		m := a
		if _, ok := take[x.Path]; ok {
			m = b
		}
		zf := m["files/"+x.Path]
		if zf == nil {
			return fmt.Errorf("%s is missing from this version. Nothing was changed.", x.Path)
		}
		if err = z.Copy(zf); err != nil {
			return err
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

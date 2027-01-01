package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Options are a game's settings that every device shares, in games/<id>/options.json.
type Options struct {
	Exclude   []string `json:"exclude"`
	Procs     []string `json:"procs,omitempty"`
	Unchecked bool     `json:"unchecked,omitempty"`
}

// Versions before this one would delete a left-out file that a newer save doesn't mention.
const leaveOutSince = "1.5.0"

// with applies shared options. Original keeps what applied before anyone changed them.
func (g Game) with(o *Options) Game {
	g.Original = append([]string{}, g.Exclude...)
	if o != nil {
		g.Exclude, g.Unchecked = o.Exclude, o.Unchecked
		if g.Builtin { // the known programs always count
			g.Procs = moreProcs(g.Procs, o.Procs)
		} else if len(o.Procs) > 0 {
			g.Procs = o.Procs
		}
	}
	g.Leave = []string{}
	for _, p := range g.Exclude {
		if !slices.Contains(g.Fixed, p) {
			g.Leave = append(g.Leave, p)
		}
	}
	g.Exclude = append(append([]string{}, g.Fixed...), g.Leave...)
	return g
}

// covers says what was left out when a version was made. Versions from before 1.5 don't record it.
func (g Game) covers(s *Snapshot) []string {
	if s.Exclude != nil {
		return s.Exclude
	}
	return g.Original
}

func (g Game) rules(lg *LocalGame) []string {
	if lg.Rules != nil {
		return lg.Rules
	}
	return g.Original
}

// sameFiles compares two sets of saves on the files both of them cover, so changing what is left out
// never looks like somebody played.
func sameFiles(a []FileInfo, aHash string, aOut []string, b []FileInfo, bHash string, bOut []string) bool {
	if aHash == bHash {
		return true
	}
	if slices.Equal(aOut, bOut) {
		return false
	}
	return contentHash(without(a, bOut)) == contentHash(without(b, aOut))
}

func without(files []FileInfo, exclude []string) (out []FileInfo) {
	for _, f := range files {
		if !skipped(f.Path, exclude) {
			out = append(out, f)
		}
	}
	return
}

// same compares two versions, ignoring what the game leaves out now.
func (g Game) same(a, b *Snapshot) bool {
	x, y := g.covers(a), g.covers(b)
	if a.Hash == b.Hash {
		return true
	}
	if slices.Equal(x, y) && slices.Equal(x, g.Exclude) {
		return false
	}
	return contentHash(without(without(a.Files, y), g.Exclude)) == contentHash(without(without(b.Files, x), g.Exclude))
}

// here compares this device's saves with a version.
func (g Game) here(w *watch, s *Snapshot) bool {
	return sameFiles(w.files, w.hash, w.rules, s.Files, s.Hash, g.covers(s))
}

// rebase carries "nothing changed here since the last sync" over to new rules.
func (e *Engine) rebase(g Game, lg *LocalGame, w *watch, all []*Snapshot) error {
	old := g.rules(lg)
	if slices.Equal(old, w.rules) {
		return nil
	}
	if lg.Base != "" {
		same := false
		if i := slices.IndexFunc(all, func(s *Snapshot) bool { return s.ID == lg.Base }); i >= 0 {
			same = g.here(w, all[i])
		} else if files, err := listFiles(e.root(g, lg), old); err != nil {
			return err
		} else if h, err := hashAll(e.root(g, lg), files); err != nil {
			return err
		} else {
			same = h == lg.BaseHash
		}
		if same {
			lg.BaseHash = w.hash
		}
	}
	lg.Rules = w.rules
	return e.save()
}

func cleanPatterns(in []string) ([]string, error) {
	out := []string{}
	for _, p := range in {
		p = strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"), "./")
		if p == "" || slices.ContainsFunc(out, func(x string) bool { return strings.EqualFold(x, p) }) {
			continue
		}
		if _, err := path.Match(p, "x"); err != nil || strings.Trim(p, "/") == "" || len(p) > 300 {
			return nil, fmt.Errorf("%q isn't a name PyroSync can use. Try something like settings.ini or *.log.", p)
		}
		out = append(out, p)
	}
	if len(out) > 100 {
		return nil, errors.New("That's more than 100 entries. Use a pattern such as *.log instead.")
	}
	return out, nil
}

// lines splits a list typed or sent one per line, or with commas.
func lines(s string) []string { return split(strings.ReplaceAll(s, "\n", ",")) }

// needsNewer names devices that don't understand these rules yet.
func (e *Engine) needsNewer() error {
	return e.needsVersion(leaveOutSince, "Older versions could delete the files you leave out.")
}

func (e *Engine) needsVersion(least, why string) error {
	var old []string
	for _, d := range e.devices() {
		if d.ID != e.cfg.DeviceID && newer(least, d.Version) && time.Since(time.Unix(d.Seen, 0)) < 30*24*time.Hour {
			old = append(old, d.Name)
		}
	}
	if len(old) > 0 {
		return fmt.Errorf("Update %s to PyroSync %s first. %s", strings.Join(old, " and "), strings.TrimSuffix(least, ".0"), why)
	}
	return nil
}

func (e *Engine) newestSave(id string) *Snapshot {
	all, _, err := e.snapshots(id)
	if hs := heads(all); err == nil && len(hs) > 0 {
		return hs[len(hs)-1]
	}
	return nil
}

func (e *Engine) setOptions(id string, leave, procs []string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	e.readGames()
	g, err := e.game(id)
	if err != nil {
		return err
	}
	if leave, err = cleanPatterns(leave); err != nil {
		return err
	}
	o := Options{Exclude: append(append([]string{}, g.Fixed...), leave...), Procs: programs(procs), Unchecked: g.Unchecked}
	changed := !slices.Equal(leave, g.Leave)
	if changed {
		if err := e.needsNewer(); err != nil {
			return err
		}
		all := func(files []FileInfo) bool { return len(files) > 0 && len(without(files, o.Exclude)) == 0 }
		bad := false
		if s := e.newestSave(id); s != nil {
			bad = all(s.Files)
		}
		for _, lg := range e.folders(id) {
			files, err := listFiles(e.root(g, lg), g.Fixed)
			bad = bad || err == nil && all(files)
		}
		if bad {
			return errors.New("That would leave out every file, so nothing would sync.")
		}
	}
	if g.Builtin {
		o.Procs = slices.DeleteFunc(o.Procs, func(p string) bool {
			return slices.ContainsFunc(builtins, func(b Game) bool { return b.ID == id && len(moreProcs(b.Procs, []string{p})) == len(b.Procs) })
		})
	}
	if err := writeJSON(e.hub, gameDir(id)+"/options.json", o); err != nil {
		return err
	}
	if changed {
		if len(leave) == 0 {
			e.say(g, "now syncs every file")
		} else {
			e.say(g, "now leaves out %s", strings.Join(leave, ", "))
		}
	}
	e.readGames()
	return nil
}

func moreProcs(have, extra []string) []string {
	out := slices.Clone(have)
	for _, p := range extra {
		if !slices.ContainsFunc(out, func(q string) bool { return strings.EqualFold(p, q) }) {
			out = append(out, p)
		}
	}
	return out
}

func programs(in []string) (out []string) {
	for _, p := range in {
		out = append(out, filepath.Base(strings.ReplaceAll(p, "\\", "/")))
	}
	return
}

type fileRow struct {
	Path string   `json:"p"`
	Size int64    `json:"s"`
	By   []string `json:"by"` // the entries that leave it out
}

type fileView struct {
	Files []fileRow      `json:"files"`
	Total int            `json:"total"`
	Out   int            `json:"out"`
	Match int            `json:"match"` // files the search found; Files may hold fewer
	Hits  map[string]int `json:"hits"`
	From  string         `json:"from"` // the device whose latest save this is, when there's no folder here
}

const showFiles = 300

// leaveView lists a game's files and what a set of entries would leave out.
func (e *Engine) leaveView(id, dir string, leave []string, find string) (*fileView, error) {
	leave, err := cleanPatterns(leave)
	if err != nil {
		return nil, err
	}
	var g Game
	v := &fileView{Files: []fileRow{}, Hits: map[string]int{}}
	var files []FileInfo
	e.mu.Lock()
	if id != "" {
		if g, err = e.game(id); err != nil {
			e.mu.Unlock()
			return nil, err
		}
		if lg := e.cfg.Games[id]; lg != nil && lg.Folder != "" {
			dir = e.root(g, lg)
		} else if s := e.newestSave(id); s != nil {
			files, v.From, dir = without(s.Files, g.Fixed), s.Device, ""
		}
	}
	e.mu.Unlock()
	if dir != "" {
		if !filepath.IsAbs(dir) {
			return nil, errors.New("Give the full path of the folder.")
		}
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return nil, errors.New("That folder doesn't exist on this device.")
		}
		if files, err = listFiles(dir, g.Fixed); err != nil { // too big: show it without what is left out already
			if files, err = listFiles(dir, append(append([]string{}, g.Fixed...), leave...)); err != nil {
				return nil, err
			}
		}
	}
	find = strings.ToLower(strings.TrimSpace(find))
	for _, f := range files {
		r := fileRow{f.Path, f.Size, []string{}}
		for _, p := range leave {
			if matches(f.Path, p) {
				r.By = append(r.By, p)
				v.Hits[p]++
			}
		}
		v.Total++
		if len(r.By) > 0 {
			v.Out++
		}
		if strings.Contains(strings.ToLower(f.Path), find) {
			v.Match++
			if len(v.Files) < showFiles {
				v.Files = append(v.Files, r)
			}
		}
	}
	return v, nil
}

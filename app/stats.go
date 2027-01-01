package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"
)

// Play time and save history. Each device writes only its own file, so nothing is lost when old versions are cleaned up.

type Session struct {
	G string `json:"g"`
	S int64  `json:"s"`
	E int64  `json:"e"`

	Fixed bool  `json:"-"`
	Was   int64 `json:"-"` // length before it was fixed
}

type Mark struct {
	G     string `json:"g"`
	ID    string `json:"id,omitempty"`
	T     int64  `json:"t"`
	Size  int64  `json:"size,omitempty"`
	Label string `json:"label,omitempty"`
	Kind  string `json:"kind"` // save, kept, restored, added
}

type deviceStats struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Since    int64           `json:"since"`
	Sessions []Session       `json:"sessions"`
	Marks    []Mark          `json:"marks"`
	Filled   map[string]bool `json:"filled"` // games whose older versions were already noted
}

const (
	statsDir   = "PyroSync/stats"
	sleepGap   = 180 // seconds without a look: the device slept, so that time doesn't count
	shortest   = 60
	maxEntries = 6000
)

func (e *Engine) loadStats() {
	readJSON(folder{}, filepath.Join(e.dir, "stats.json"), &e.stats)
	if e.stats.Since == 0 {
		e.stats.Since = time.Now().Unix()
		// Version 1.2 already logged when games were opened and closed.
		open := map[string]int64{}
		for _, l := range e.log {
			id := ""
			for _, g := range append(slices.Clone(builtins), e.cfg.Added...) {
				if g.Name == l.Game {
					id = g.ID
				}
			}
			switch {
			case id == "":
			case l.Text == "started playing":
				open[id] = l.Time
			case l.Text == "stopped playing" && open[id] > 0:
				if l.Time-open[id] >= shortest && l.Time-open[id] < 16*3600 {
					e.stats.Sessions = append(e.stats.Sessions, Session{G: id, S: open[id], E: l.Time})
				}
				delete(open, id)
			}
		}
	}
	if e.stats.Filled == nil {
		e.stats.Filled = map[string]bool{}
	}
	e.statsDirty = true
}

func (e *Engine) mark(m Mark) {
	if e.quiet {
		return
	}
	e.stats.Marks = append(e.stats.Marks, m)
	if n := len(e.stats.Marks); n > maxEntries {
		e.stats.Marks = e.stats.Marks[n-maxEntries:]
	}
	e.statsDirty = true
}

// playing notes that a game is open right now, and returns the current session.
func (e *Engine) playing(id string, now int64) *Session {
	for i := len(e.stats.Sessions) - 1; i >= 0; i-- {
		s := &e.stats.Sessions[i]
		if s.G != id {
			continue
		}
		if now >= s.E && now-s.E <= sleepGap {
			s.E = now
			return s
		}
		break
	}
	e.stats.Sessions = append(e.stats.Sessions, Session{G: id, S: now, E: now})
	if n := len(e.stats.Sessions); n > maxEntries {
		e.stats.Sessions = e.stats.Sessions[n-maxEntries:]
	}
	e.statsDirty = true
	return &e.stats.Sessions[len(e.stats.Sessions)-1]
}

// away takes idle time back off: the session ends at the last input. Coming back starts a new one.
func (e *Engine) away(id string, last int64) *Session {
	for i := len(e.stats.Sessions) - 1; i >= 0; i-- {
		if s := &e.stats.Sessions[i]; s.G == id {
			if last < s.E {
				s.E = max(last, s.S)
			}
			e.statsDirty = true
			return s
		}
	}
	return &Session{G: id, S: last, E: last}
}

// A fix corrects one session. It is its own small file, so any device or the phone can make one without
// touching another device's play time.
type fix struct {
	Device string `json:"device"`
	G      string `json:"g"`
	S      int64  `json:"s"`
	Length int64  `json:"length"` // seconds really played; 0 removes the session
}

const fixDir = "PyroSync/fixes"

func (e *Engine) fixes() map[string]int64 {
	out := map[string]int64{}
	for _, f := range e.jsonFiles(fixDir) {
		var x fix
		if json.Unmarshal(f.data, &x) == nil && x.Length >= 0 {
			out[fixKey(x.Device, x.G, x.S)] = x.Length
		}
	}
	return out
}

func fixKey(device, game string, start int64) string {
	return fmt.Sprintf("%s-%s-%d", device, game, start)
}

// fixSession changes how long a session counts for. A negative length undoes an earlier fix.
func (e *Engine) fixSession(device, game string, start, length int64) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	for _, d := range e.rawStats() {
		for _, s := range d.Sessions {
			if d.ID != device || s.G != game || s.S != start {
				continue
			}
			if time.Now().Unix()-s.E < sleepGap+4 && length >= 0 {
				return errors.New("That session is still going. Close the game first.")
			}
			if length > 24*3600 {
				return errors.New("A session can be at most 24 hours.")
			}
			name := fixDir + "/" + fixKey(device, game, start) + ".json"
			if length < 0 {
				if err := e.hub.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				return nil
			}
			return writeJSON(e.hub, name, fix{device, game, start, length})
		}
	}
	return errors.New("That session isn't there any more.")
}

// allStats is everyone's play time with the fixes applied.
func (e *Engine) allStats() []deviceStats {
	all, fixes := e.rawStats(), e.fixes()
	if len(fixes) == 0 {
		return all
	}
	for i := range all {
		out := []Session{}
		for _, s := range all[i].Sessions {
			if n, ok := fixes[fixKey(all[i].ID, s.G, s.S)]; ok {
				s.Was, s.Fixed, s.E = s.E-s.S, true, s.S+n
			}
			out = append(out, s)
		}
		all[i].Sessions = out
	}
	return all
}

// fillMarks remembers this device's versions from before play time was tracked.
func (e *Engine) fillMarks(id string, all []*Snapshot) {
	if e.stats.Filled[id] || e.quiet {
		return
	}
	have := map[string]bool{}
	for _, m := range e.stats.Marks {
		have[m.ID] = true
	}
	for _, s := range all {
		if s.DeviceID == e.cfg.DeviceID && !s.Aside && !have[s.ID] {
			e.mark(Mark{id, s.ID, s.Time, s.Size, s.Label, markKind(s.Reason)})
		}
	}
	e.stats.Filled[id] = true
	e.statsDirty = true
}

func markKind(reason string) string {
	if reason == "" {
		return "save"
	}
	return reason
}

// shareStats saves play time here every minute, and on the share when something finished or every five minutes.
func (e *Engine) shareStats(hub bool) {
	if e.quiet || e.stats.Since == 0 {
		return
	}
	now := time.Now()
	e.stats.ID, e.stats.Name = e.cfg.DeviceID, e.cfg.Device
	here := e.statsDirty || now.Sub(e.statsLocal) > time.Minute
	there := hub && (e.statsDirty || now.Sub(e.statsHub) > 5*time.Minute)
	if !here && !there {
		return
	}
	b, _ := json.Marshal(e.stats)
	is := string(b)
	if here {
		if is == e.statsWas || writeJSON(folder{}, filepath.Join(e.dir, "stats.json"), e.stats) == nil {
			e.statsLocal, e.statsWas = now, is
		}
	}
	if there {
		if is == e.statsSent || writeJSON(e.hub, statsDir+"/"+e.cfg.DeviceID+".json", e.stats) == nil {
			e.statsHub, e.statsDirty, e.statsSent = now, false, is
		}
	}
}

func (e *Engine) rawStats() []deviceStats {
	out := []deviceStats{}
	for _, f := range e.jsonFiles(statsDir) {
		var d deviceStats
		if json.Unmarshal(f.data, &d) == nil && d.ID != "" && d.ID != e.cfg.DeviceID {
			out = append(out, d)
		}
	}
	if e.stats.Since > 0 {
		mine := e.stats
		mine.ID, mine.Name = e.cfg.DeviceID, e.cfg.Device
		out = append(out, mine)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Since != out[j].Since {
			return out[i].Since < out[j].Since
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Played is play time for one game: in total and on each device, in seconds.
type Played struct {
	Total   int64            `json:"total"`
	Week    int64            `json:"week"`
	Devices map[string]int64 `json:"devices"`
}

func played(all []deviceStats, id string) Played {
	p := Played{Devices: map[string]int64{}}
	week := time.Now().Unix() - 7*86400
	for _, d := range all {
		for _, s := range d.Sessions {
			if s.G != id || s.E-s.S < shortest {
				continue
			}
			p.Total += s.E - s.S
			p.Devices[d.Name] += s.E - s.S
			if s.E > week {
				p.Week += s.E - max(s.S, week)
			}
		}
	}
	return p
}

type TimeSession struct {
	D int   `json:"d"` // index into devices
	S int64 `json:"s"`
	E int64 `json:"e"`

	ID    string `json:"id"` // the device's own id, for fixing it
	Fixed bool   `json:"fixed"`
	Was   int64  `json:"was"`
}

type TimeMark struct {
	Mark
	Device string `json:"device"`
	Have   bool   `json:"have"` // still in the history, so it can be brought back
	Now    bool   `json:"now"`
	Pinned bool   `json:"pinned"`
	Name   string `json:"name"`
}

type Timeline struct {
	Name     string        `json:"name"`
	Added    int64         `json:"added"`
	Devices  []string      `json:"devices"`
	Sessions []TimeSession `json:"sessions"`
	Marks    []TimeMark    `json:"marks"`
	Stored   int64         `json:"stored"`
	Count    int           `json:"count"`
}

func (e *Engine) timeline(id string) (*Timeline, error) {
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
	pins, err := e.pinNames(id)
	if err != nil {
		return nil, err
	}
	t := &Timeline{Name: g.Name, Devices: []string{}, Sessions: []TimeSession{}, Marks: []TimeMark{}, Count: len(all)}
	first := func(x int64) {
		if x > 0 && (t.Added == 0 || x < t.Added) {
			t.Added = x
		}
	}
	now := map[string]bool{}
	for _, h := range heads(all) {
		now[h.ID] = true
	}
	kept, seen := map[string]*Snapshot{}, map[string]bool{}
	for _, s := range all {
		kept[s.ID] = s
		t.Stored += s.stored
	}
	add := func(m Mark, device string) {
		first(m.T)
		if m.Kind == "added" || m.ID != "" && seen[m.ID] {
			return
		}
		seen[m.ID] = true
		name, pinned := pins[m.ID]
		t.Marks = append(t.Marks, TimeMark{m, device, kept[m.ID] != nil, now[m.ID], pinned, name})
	}
	for _, d := range e.allStats() {
		used := false
		for _, s := range d.Sessions {
			if s.G == id && (s.E-s.S >= shortest || s.Fixed) {
				used = true
				t.Sessions = append(t.Sessions, TimeSession{len(t.Devices), s.S, s.E, d.ID, s.Fixed, s.Was})
				first(s.S)
			}
		}
		if used {
			t.Devices = append(t.Devices, d.Name)
		}
		for _, m := range d.Marks {
			if m.G == id {
				who := d.Name
				if s := kept[m.ID]; s != nil {
					who = s.Device
				}
				add(m, who)
			}
		}
	}
	for _, s := range all {
		if !s.Aside {
			add(Mark{id, s.ID, s.Time, s.Size, s.Label, markKind(s.Reason)}, s.Device)
		}
	}
	sort.Slice(t.Sessions, func(i, j int) bool { return t.Sessions[i].S > t.Sessions[j].S })
	slices.Reverse(t.Marks) // newest first, also within the same second
	sort.SliceStable(t.Marks, func(i, j int) bool { return t.Marks[i].T > t.Marks[j].T })
	return t, nil
}

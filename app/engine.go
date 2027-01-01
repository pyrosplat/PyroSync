package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

type Game struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Procs   []string `json:"procs"`
	Exclude []string `json:"exclude"`
	Builtin bool     `json:"builtin"`

	Unchecked bool     `json:"unchecked,omitempty"` // don't ask about saves that look damaged
	Leave     []string `json:"leave,omitempty"`     // the part of Exclude that can be changed
	Fixed     []string `json:"-"`                   // the part that can't: half-made files
	Original  []string `json:"-"`                   // Exclude before anyone changed it
}

type LocalGame struct {
	Folder   string   `json:"folder"`
	Format   string   `json:"format,omitempty"` // the converter for a launcher with its own save format
	Base     string   `json:"base"`             // the snapshot this device last matched
	BaseHash string   `json:"baseHash"`         // and what its files hashed to
	Allow    string   `json:"allow,omitempty"`  // a doubtful save somebody said is fine
	Rules    []string `json:"rules"`            // what was left out when BaseHash was made
	Applying string   `json:"applying"`         // backup to go back to if we were cut off mid-download
	Warn     *Warn    `json:"warn,omitempty"`
	Art      bool     `json:"art"` // a cover was already looked for

	Key  string       `json:"key,omitempty"`  // tells a game's extra folders apart
	More []*LocalGame `json:"more,omitempty"` // other folders here that get the same saves
}

type Config struct {
	DeviceID string                `json:"deviceId"`
	Device   string                `json:"device"`
	Hub      string                `json:"hub"`
	User     string                `json:"user"` // for a share that needs a login
	Pass     string                `json:"pass"`
	Manual   bool                  `json:"manual"`
	Silent   bool                  `json:"silent"`  // no desktop notifications
	Copy     string                `json:"copy"`    // folder for a second copy of everything
	Shared   Shared                `json:"shared"`  // last known shared settings
	Request  string                `json:"request"` // last sync request answered
	Tried    string                `json:"tried"`   // last update attempted
	Theme    string                `json:"theme"`
	ThemeNew bool                  `json:"themeNew,omitempty"` // chosen here, not shared yet
	GridKey  string                `json:"gridKey"`            // the person's own SteamGridDB key
	Added    []Game                `json:"added"`              // games from the shared folder, for when it is out of reach
	Games    map[string]*LocalGame `json:"games"`
	Mods     map[string]*LocalGame `json:"mods,omitempty"`  // games whose mods sync here
	Options  map[string]*Options   `json:"options"`         // last known shared options of each game
	Sort     string                `json:"sort"`            // how this device lists games
	Known    []string              `json:"known,omitempty"` // known games that are on the server
	Gone     []string              `json:"gone,omitempty"`  // markers of deleted games already dealt with
	Sweep    []string              `json:"sweep,omitempty"` // deleted games with files left on the share
}

type Choice struct {
	ID     string `json:"id"` // snapshot id, or "local"
	Device string `json:"device"`
	Saved  int64  `json:"saved"`
	Size   int64  `json:"size"`
	Label  string `json:"label"`
	Via    string `json:"via,omitempty"` // which of this device's folders, if it has several
	hash   string
}

type GameState struct {
	Game
	Folder  string    `json:"folder"`
	Format  string    `json:"format"` // the launcher whose saves are converted
	Status  string    `json:"status"`
	Detail  string    `json:"detail"`
	Running bool      `json:"running"`
	Saved   int64     `json:"saved"`
	Label   string    `json:"label"`
	Files   int       `json:"files"`
	Base    string    `json:"base"`
	Heads   []string  `json:"heads"`
	Count   int       `json:"count"`
	Choices []Choice  `json:"choices"`
	Warn    *Warn     `json:"warn"`
	Idle    bool      `json:"idle"`
	Art     int64     `json:"art"`
	Played  Played    `json:"played"`
	Hash    string    `json:"hash"`   // of a save being held back
	Stored  int64     `json:"stored"` // space its history uses
	Size    int64     `json:"size"`   // of the saves on this device
	Mods    *ModState `json:"mods"`

	Folders []FolderState `json:"folders"`
}

type DeviceGame struct {
	Base    string `json:"base"`
	Status  string `json:"status"`
	Saved   int64  `json:"saved"`
	Detail  string `json:"detail"`
	Running bool   `json:"running"`
	Label   string `json:"label"`
	Idle    bool   `json:"idle"`
	Hash    string `json:"hash,omitempty"` // of a save being held back
}

type DeviceInfo struct {
	ID    string                `json:"id"`
	Name  string                `json:"name"`
	OS    string                `json:"os"`
	Seen  int64                 `json:"seen"`
	Games map[string]DeviceGame `json:"games"`

	Mods map[string]DeviceMods `json:"mods,omitempty"`

	Version string `json:"version"`
	Synced  string `json:"synced"` // last sync request it answered
}

type State struct {
	Device   string       `json:"device"`
	DeviceID string       `json:"deviceId"`
	OS       string       `json:"os"`
	Hub      string       `json:"hub"`
	HubError string       `json:"hubError"`
	Manual   bool         `json:"manual"`
	Autorun  bool         `json:"autorun"`
	Games    []GameState  `json:"games"`
	Devices  []DeviceInfo `json:"devices"`
	Log      []LogLine    `json:"log"`
	Version  string       `json:"version"`
	Work     []Work       `json:"work"`

	Shared     Shared      `json:"shared"`
	Request    syncRequest `json:"request"`
	Update     string      `json:"update"` // version waiting to be installed
	UpdateNote string      `json:"updateNote"`
	Silent     bool        `json:"silent"`
	Theme      string      `json:"theme"`
	Sort       string      `json:"sort"`
	IdleNote   string      `json:"idleNote"` // what this device can notice, for the settings
	Copy       string      `json:"copy"`
	CopyAt     int64       `json:"copyAt"`
	CopyError  string      `json:"copyError"`
	User       string      `json:"user"`
	HasPass    bool        `json:"hasPass"`
	HasGridKey bool        `json:"hasGridKey"`
}

type LogLine struct {
	Time   int64  `json:"time"`
	Text   string `json:"text"`
	Game   string `json:"game"`
	Bad    bool   `json:"bad,omitempty"`
	Device string `json:"device,omitempty"` // filled in when logs are combined
}

type watch struct {
	sig      string
	hash     string
	rules    []string // what was left out when files was read
	label    string
	files    []FileInfo
	changed  time.Time
	running  bool
	pushed   time.Time
	aside    time.Time // last time a conflicting save was shared
	seen     bool
	conflict bool
	held     string    // hash of the save last asked about
	left     time.Time // when the game was closed, until it's clear that its save is uploaded
	fresh    bool      // something was uploaded since the game was opened
	late     bool      // said that the save isn't uploaded yet
	counted  bool      // the game itself was open at the last look
	last     *Session  // finished, not checked yet
	check    time.Time
	open     Session // the one going on now
	idle     bool    // open, but nobody has touched anything for a while
}

type cached struct {
	size int64
	mod  int64
	snap *Snapshot
}

type Engine struct {
	mu    sync.Mutex // held while anything reads or writes saves
	dir   string     // this device's own settings and backups
	hub   storage
	cfg   Config
	watch map[string]*watch
	cache map[string]cached
	log   []LogLine
	quiet bool // look only: write nothing

	convSig map[string]string // what each converted launcher had at the last look
	files   map[string]cachedJSON

	logDirty bool

	stats                deviceStats
	statsDirty           bool
	statsLocal, statsHub time.Time
	statsWas, statsSent  string // what was last written here and on the share

	copied  time.Time
	copyAt  int64
	copyErr string

	updates    map[string]cachedUpdate
	noUpdates  bool // tests and the phone
	wantUpdate bool
	updateErr  string

	procs map[string]bool // from the last look
	// input says when somebody last touched a controller, keyboard or mouse, if that can be known. false lets go of the devices.
	input func(on bool) (last time.Time, known bool)

	notify func(title, text string)
	detect func(g Game, hub string) []Found

	beat    time.Time
	beatSig string

	stateMu  sync.Mutex
	state    State
	mods     modWork
	pace     pace
	work     working
	recalled bool        // the phone's memory was loaded
	before   *PhoneState // what the phone showed last time
	stored   *PhoneState
	shown    *PhoneState       // the last complete look
	leaving  map[string]bool   // deleted games whose saves still have to be put back
	modSeen  map[string]string // the mods each other device had when last heard from

	// Changed by tests.
	settle     time.Duration // quiet time after the game closes
	playSettle time.Duration // quiet time while it is still open
	playEvery  time.Duration // at most this often while it is open
	folderWait time.Duration // after closing, before checking the right folder was used
	running    func() map[string]bool
	fetching   sync.Mutex // one look at GitHub at a time
	everyKnown bool       // list the known games without adding them
}

const keepNewest, keepDays, keepBackups, keepLog = 20, 30, 10, 500

var builtins = []Game{
	{ID: "gta6", Name: "Grand Theft Auto VI", Builtin: true,
		// The programs the game runs in, one or more for each launcher.
		Procs: []string{"larp.exe", "larp-znver5.exe", "vodka.exe", "pengvin", "pengvin.exe", "cnf.exe",
			"darner.exe", "darner-3d-rtx-pareto-residency.exe", "justcity.exe", "victory.exe", "victory-amd.exe", "revive-runtime.exe",
			"vodka-continued.exe", "vodka-native.exe", "minixs.exe", "bandaid.exe", "revictory-rdna3.exe", "leonida.exe", "leila.exe",
			"kestrel-next.exe", "kestrel-native.exe", "darlinglucia.exe", "kelvaroq-engine.exe", "yotikz.exe", "clancy.exe", "clancy-game.exe",
			"wingvin.exe", "palmline.exe", "tequila.exe", "vcrr.exe", "coroq-engine.exe", "coroq-engine-znver4.exe", "coroq-engine-znver5.exe",
			"suspect-classic.exe", "suspect-classic-znver5.exe", "suspect-native.exe", "victory-suspect.exe", "victory-suspect-znver5.exe",
			"victory-suspect-native.exe", "shadder-v10-engine.exe", "shadder-v11-engine.exe", "shadder-v12-engine.exe"},
		// v<N>.new / <slot>.gone are half-made or deleted saves; the settings container stays per device.
		Fixed:   []string{"*.new", "*.gone"},
		Exclude: []string{"*.new", "*.gone", "SettingsProfileSettings*"}},
	{ID: "d2r", Name: "Diablo II: Resurrected", Builtin: true,
		Procs: []string{"D2R.exe"}, Exclude: []string{"Settings.json"}},
}

func newEngine(dir string) (*Engine, error) {
	e := &Engine{dir: dir, watch: map[string]*watch{}, cache: map[string]cached{}, convSig: map[string]string{}, files: map[string]cachedJSON{},
		settle: 8 * time.Second, playSettle: time.Minute, playEvery: 10 * time.Minute, running: processes, detect: detect, input: lastInput, folderWait: time.Minute}
	e.mods = newModWork()
	e.pace.wake = make(chan bool, 1)
	e.modSeen = map[string]string{}
	err := readJSON(folder{}, e.cfgFile(), &e.cfg)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("Could not read %s: %w", e.cfgFile(), err)
	}
	if e.cfg.DeviceID == "" {
		e.cfg.DeviceID = newID(4)
		e.cfg.Device, _ = os.Hostname()
	}
	if e.cfg.Games == nil {
		e.cfg.Games = map[string]*LocalGame{}
	}
	readJSON(folder{}, filepath.Join(dir, "log.json"), &e.log)
	e.logDirty = true
	e.loadStats()
	e.hub = e.openHub(e.cfg.Hub)
	return e, e.save()
}

// themes are defined in themes.css. "auto" follows the system's light or dark setting.
var themes = []string{"auto", "ember", "daylight", "midnight", "vice", "sanctuary", "frost", "terminal"}

func (c *Config) theme() string {
	if slices.Contains(themes, c.Theme) {
		return c.Theme
	}
	return "ember"
}

func (e *Engine) theme() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg.theme()
}

func (e *Engine) cfgFile() string { return filepath.Join(e.dir, "config.json") }
func (e *Engine) save() error {
	err := writeJSON(folder{}, e.cfgFile(), &e.cfg)
	os.Chmod(e.cfgFile(), 0o600) // it can hold the share's password
	return err
}

func (e *Engine) openHub(hub string) storage {
	st := openHub(hub)
	if s, ok := st.(*share); ok {
		s.user, s.pass = e.cfg.User, e.cfg.Pass
	}
	return st
}

const marker = "PyroSync/pyrosync.json"

func gameDir(id string) string               { return "PyroSync/games/" + id }
func (e *Engine) backupDir(id string) string { return filepath.Join(e.dir, "backups", id) }

func (e *Engine) say(g Game, format string, a ...any) { e.note(g, false, fmt.Sprintf(format, a...)) }

// sayBad records a problem once, not every few seconds while it lasts.
func (e *Engine) sayBad(g Game, text string) {
	for i := len(e.log) - 1; i >= 0; i-- {
		if l := e.log[i]; l.Game == g.Name {
			if l.Bad && l.Text == text {
				return
			}
			break
		}
	}
	e.note(g, true, text)
}

func (e *Engine) note(g Game, bad bool, text string) {
	if e.quiet {
		return
	}
	e.log = append(e.log, LogLine{Time: time.Now().Unix(), Text: text, Game: g.Name, Bad: bad})
	if len(e.log) > keepLog {
		e.log = e.log[len(e.log)-keepLog:]
	}
	e.logDirty = true
	writeJSON(folder{}, filepath.Join(e.dir, "log.json"), e.log)
}

// hubErr: a share that is not mounted often looks like an empty folder, so the marker file must be there.
func (e *Engine) hubErr() string {
	if e.cfg.Hub == "" {
		return "No shared folder chosen yet."
	}
	if _, err := e.hub.Stat(marker); err != nil {
		if s, ok := e.hub.(*share); ok && !errors.Is(err, os.ErrNotExist) {
			return s.plain(err) + " Your saves stay as they are until it's back."
		}
		return "Can't reach the shared folder. Your saves stay as they are until it's back."
	}
	return ""
}

func (e *Engine) games() []Game {
	out := []Game{}
	for _, g := range builtins {
		if e.added(g.ID) {
			out = append(out, g)
		}
	}
	out = append(out, e.cfg.Added...)
	for i, g := range out {
		out[i] = g.with(e.cfg.Options[g.ID])
	}
	return out
}

// readGames picks up games added on other devices.
func (e *Engine) readGames() {
	dirs, err := e.hub.ReadDir("PyroSync/games")
	if err != nil {
		return
	}
	names := []string{}
	for _, d := range dirs {
		names = append(names, d.Name())
	}
	gone := e.forget(names)
	var out []Game
	opts := map[string]*Options{}
	for _, d := range dirs {
		if _, marker := goneID(d.Name()); marker {
			continue
		}
		var g Game
		var o Options
		switch err := readJSON(e.hub, gameDir(d.Name())+"/options.json", &o); {
		case err == nil && o.Exclude != nil:
			opts[d.Name()] = &o
		case err == nil || !errors.Is(err, os.ErrNotExist): // can't be read just now: keep what we knew
			if was := e.cfg.Options[d.Name()]; was != nil {
				opts[d.Name()] = was
			}
		}
		err := readJSON(e.hub, gameDir(d.Name())+"/game.json", &g)
		if gone[d.Name()] && d.Name() == g.ID { // half deleted
			continue
		}
		if err == nil && g.ID == d.Name() && g.Name != "" {
			g.Builtin = false
			out = append(out, g)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return
		}
	}
	for id, really := range gone { // stays until its saves are put back
		if i := slices.IndexFunc(e.cfg.Added, func(g Game) bool { return g.ID == id }); !really && i >= 0 && !slices.ContainsFunc(out, func(g Game) bool { return g.ID == id }) {
			out = append(out, e.cfg.Added[i])
		}
	}
	if len(opts) == 0 {
		opts = nil
	}
	known := knownOn(names)
	if !slices.Equal(known, e.cfg.Known) || !reflect.DeepEqual(out, e.cfg.Added) || len(opts)+len(e.cfg.Options) > 0 && !reflect.DeepEqual(opts, e.cfg.Options) {
		e.cfg.Known, e.cfg.Added, e.cfg.Options = known, out, opts
		if !e.quiet {
			e.save()
		}
	}
}

func (e *Engine) game(id string) (Game, error) {
	g, ok := e.listedGame(id)
	if !ok && e.cfg.Hub != "" { // a phone that was just opened hasn't read the list yet
		e.readGames()
		g, ok = e.listedGame(id)
	}
	if !ok {
		return g, errors.New("That game isn't in the list any more.")
	}
	return g, nil
}

func (e *Engine) listedGame(id string) (Game, bool) {
	for _, g := range e.games() {
		if g.ID == id {
			return g, true
		}
	}
	return Game{}, false
}

// snapshots lists a game's history, oldest first. pending: a zip is still arriving.
func (e *Engine) snapshots(id string) ([]*Snapshot, bool, error) {
	return readHistory(e.hub, e.cache, id)
}

func readHistory(st storage, cache map[string]cached, id string) (out []*Snapshot, pending bool, err error) {
	dir := gameDir(id) + "/snapshots"
	list, err := st.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	type look struct {
		fi   fs.FileInfo
		full string
		snap *Snapshot
		err  error
	}
	var all, fresh []*look
	there := map[string]bool{}
	for _, fi := range list {
		if !snapName.MatchString(fi.Name()) {
			continue
		}
		l := &look{fi: fi, full: dir + "/" + fi.Name()}
		there[l.full] = true
		if c, ok := cache[l.full]; ok && c.size == fi.Size() && c.mod == fi.ModTime().UnixNano() {
			l.snap = c.snap
		} else {
			fresh = append(fresh, l)
		}
		all = append(all, l)
	}
	inParallel(len(fresh), func(i int) { fresh[i].snap, fresh[i].err = readSnapshot(st, fresh[i].full) })
	for _, l := range fresh {
		if errors.Is(l.err, os.ErrNotExist) {
			l.snap = nil // tidied away by another device just now
			continue
		}
		if l.err != nil && !damaged(l.err) {
			return nil, false, l.err // never decide from half a history
		}
		if l.err != nil || l.snap.Game != id {
			l.snap = nil
			if time.Since(l.fi.ModTime()) < 10*time.Minute {
				pending = true
			}
			continue
		}
		l.snap.stored = l.fi.Size()
		cache[l.full] = cached{l.fi.Size(), l.fi.ModTime().UnixNano(), l.snap}
	}
	for _, l := range all {
		if l.snap != nil {
			out = append(out, l.snap)
		}
	}
	for f := range cache {
		if strings.HasPrefix(f, dir+"/") && !there[f] {
			delete(cache, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		return out[i].Time < out[j].Time
	})
	return out, pending, nil
}

// heads are the versions nothing newer was built on. One is normal; two mean both sides went on alone.
func heads(all []*Snapshot) []*Snapshot {
	old := map[string]bool{}
	for _, s := range all {
		if s.Aside {
			continue
		}
		for _, a := range s.Ancestors {
			old[a] = true
		}
	}
	var out []*Snapshot
	for _, s := range all {
		if !old[s.ID] && !s.Aside {
			out = append(out, s)
		}
	}
	return out
}

// idleLimit is how long nobody may touch the game before the clock stops. 0 means never.
func (e *Engine) idleLimit() time.Duration {
	switch n := e.shared().Idle; {
	case n < 0:
		return 0
	case n == 0:
		return 10 * time.Minute
	default:
		return time.Duration(n) * time.Minute
	}
}

// clock counts play time while a game is open and somebody is there.
func (e *Engine) clock(g Game, w *watch, now time.Time) {
	last, known := e.input(true)
	limit := e.idleLimit()
	if known && limit > 0 && now.Sub(last) > limit {
		if !w.idle {
			w.idle = true
			w.open = *e.away(g.ID, last.Unix())
		}
		return
	}
	w.idle = false
	w.open = *e.playing(g.ID, now.Unix())
}

func (e *Engine) look(g Game, lg *LocalGame, isRunning bool) (*watch, error) {
	w := e.watch[lg.at(g.ID)]
	if w == nil {
		w = &watch{changed: time.Now()}
		e.watch[lg.at(g.ID)] = w
	}
	now := time.Now()
	// A launcher that just opened may be about to start the game, so saves are left alone, but no time counts yet.
	counts := isRunning && !e.starting(g)
	lead := e.leads(g.ID, lg) // play time counts once, however many folders there are
	if lead && counts && !e.quiet {
		e.clock(g, w, now)
		w.last = nil
	}
	if w.running && !isRunning {
		w.changed = now // it may still be writing its last save
	}
	if counts && !w.counted {
		w.fresh, w.late, w.left = false, false, time.Time{}
	}
	if w.counted && !counts {
		w.left = now
		done := w.open
		if lead {
			w.last, w.check = &done, now.Add(e.folderWait)
		}
		w.idle = false
		e.statsDirty = true
	}
	if lead && w.seen && w.counted != counts {
		if counts {
			e.say(g, "started playing")
		} else {
			e.say(g, "stopped playing")
		}
	}
	w.running, w.counted, w.seen = isRunning, counts, true
	if err := e.convertIn(g, lg, isRunning); err != nil {
		return w, err
	}
	root := e.root(g, lg)
	files, err := listFiles(root, g.Exclude)
	if err != nil {
		return w, err
	}
	sig := signature(files)
	if sig != w.sig {
		if w.sig != "" {
			w.changed = time.Now()
		}
		h, err := hashAll(root, files)
		if err != nil {
			return w, err
		}
		w.sig, w.hash, w.files, w.label = sig, h, files, label(root, g.ID, files)
	}
	w.rules = g.Exclude
	if w.last != nil && !isRunning && now.After(w.check) {
		e.checkFolder(g, lg, w)
	}
	return w, nil
}

func (e *Engine) starting(g Game) bool {
	return slices.ContainsFunc(g.Procs, func(p string) bool { return e.procs[strings.ToLower(p)+" (starting)"] })
}

func (e *Engine) isRunning(g Game, procs map[string]bool) bool {
	for _, p := range g.Procs {
		p = strings.ToLower(p)
		if procs[p] || len(p) > 15 && procs[p[:15]] { // Linux cuts names to 15 letters
			return true
		}
	}
	return false
}

// tick looks at every game once and does whatever is safe to do.
func (e *Engine) tick(force string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	defer func() { e.pace.last.Store(time.Now().UnixNano()) }()
	defer e.oneLook()()
	st := State{Games: []GameState{}, Device: e.cfg.Device, DeviceID: e.cfg.DeviceID, OS: runtime.GOOS, Hub: e.cfg.Hub,
		Manual: e.cfg.Manual, HubError: e.hubErr(), Version: version, Silent: e.cfg.Silent, Copy: e.cfg.Copy, Theme: e.cfg.theme(), Sort: e.cfg.Sort,
		User: e.cfg.User, HasPass: e.cfg.Pass != "", HasGridKey: e.cfg.GridKey != ""}
	on := st.HubError == ""
	asked := false
	if on {
		e.readGames()
		e.readShared()
		e.readTheme()
		st.Theme = e.cfg.theme()
		st.Request = e.readRequest()
		asked = st.Request.ID != "" && st.Request.ID != e.cfg.Request
	}
	procs := e.running()
	e.procs = procs
	stats := []deviceStats{}
	if on {
		stats = e.allStats()
	}
	settled, anyone, soon := true, false, false
	for _, g := range e.games() {
		gs := GameState{Game: g}
		if lgs := e.folders(g.ID); len(lgs) > 0 {
			soon = e.stepAll(g, &gs, e.isRunning(g, procs), !on, asked || force == "*" || force == g.ID) || soon
			if w := e.watch[lgs[0].at(g.ID)]; w != nil {
				anyone = anyone || w.counted
			}
			settled = settled && gs.Status != "settling" && gs.Status != "arriving"
		} else {
			gs.Status = "setup"
			if on {
				all, _, _ := e.snapshots(g.ID)
				gs.Count = len(all)
			}
		}
		if on {
			gs.Art, gs.Played = e.artVersion(g.ID), played(stats, g.ID)
		}
		gs.Mods = e.modState(g.ID)
		st.Games = append(st.Games, gs)
	}
	if !anyone {
		e.input(false)
	}
	open := slices.ContainsFunc(st.Games, func(g GameState) bool { return g.Running })
	if !open && (on && (asked || force != "") || e.pace.playing.Load()) { // asked for, or a game was just closed
		e.kickMods(true)
	}
	e.pace.playing.Store(open)
	e.pace.soon.Store(soon)
	st.IdleNote = idleNote()
	if on {
		if asked && settled {
			e.cfg.Request = st.Request.ID
			e.save()
		}
		e.heartbeat(st.Games)
		st.Devices = e.devices()
		if e.modNews(st.Devices) && !open {
			e.kickMods(false)
		}
		e.shareLog()
		st.Log = recent(e.allLogs())
		e.copyOut()
		e.sweep()
	} else {
		st.Log = slices.Clone(e.log)
		slices.Reverse(st.Log)
		st.Log = recent(st.Log)
	}
	e.shareStats(on)
	st.Shared, st.CopyAt, st.CopyError = e.shared(), e.copyAt, e.copyErr
	if on {
		e.mayUpdate(&st, asked && settled && st.Request.Update)
	}
	e.stateMu.Lock()
	st.Autorun = e.state.Autorun
	e.state = st
	e.stateMu.Unlock()
}

func (e *Engine) step(g Game, lg *LocalGame, gs *GameState, noHub, force bool) {
	fail := func(err error) {
		gs.Status, gs.Detail = "error", err.Error()
		if errors.Is(err, errChanged) {
			gs.Status = "settling"
			return
		}
		e.sayBad(g, err.Error())
	}
	if lg.Applying != "" && !gs.Running {
		s, err := readSnapshot(folder{}, lg.Applying)
		if err == nil {
			err = e.write(g, lg, s)
		}
		if err != nil {
			fail(fmt.Errorf("A download was cut off and putting your saves back failed: %w", err))
			return
		}
		lg.Applying = ""
		if err := e.save(); err != nil {
			fail(err)
			return
		}
		e.say(g, "a download was cut off, so your earlier saves were put back")
		if e.leaving[g.ID] { // deleted on another device: that was the last thing to do here
			gs.Status = "settling"
			return
		}
	}
	if lg.Applying != "" {
		gs.Status, gs.Detail = "error", "A download was cut off. Close the game so your earlier saves can be put back."
		return
	}
	w, err := e.look(g, lg, gs.Running)
	if err != nil {
		fail(err)
		return
	}
	gs.Saved, gs.Files, gs.Label = newest(w.files), len(w.files), w.label
	if noHub {
		gs.Status = "offline"
		return
	}
	all, pending, err := e.snapshots(g.ID)
	if err != nil {
		fail(err)
		return
	}
	if err := e.rebase(g, lg, w, all); err != nil {
		fail(err)
		return
	}
	hs := heads(all)
	gs.Count = len(all)
	for _, s := range all {
		gs.Stored += s.stored
	}
	e.fillMarks(g.ID, all)
	for _, h := range hs {
		gs.Heads = append(gs.Heads, h.ID)
	}
	if pending {
		gs.Status = "arriving"
		return
	}
	defer func() {
		if gs.Status != "error" && gs.Status != "settling" {
			w.conflict = gs.Status == "conflict"
		}
	}()
	local := Choice{ID: "local", Device: e.cfg.Device, Saved: gs.Saved, Size: total(w.files), Label: w.label, Via: e.via(g.ID, lg), hash: w.hash}
	if local.Via != "" {
		local.ID = "local:" + lg.Key
	}
	switch todo, head := decide(g, lg, w, hs, all); todo {
	case "none":
		gs.Status = "empty"
	case "same":
		gs.Status = "ok"
		if lg.Base != head.ID || lg.BaseHash != w.hash {
			lg.Base, lg.BaseHash, lg.Rules = head.ID, w.hash, w.rules
			if err := e.save(); err != nil {
				fail(err)
			}
		}
	case "up":
		wait, every := e.settle, time.Duration(0)
		if gs.Running {
			wait, every = e.playSettle, e.playEvery
		}
		if !force && e.cfg.Manual {
			gs.Status = "up"
			return
		}
		if force {
			wait, every = min(wait, 3*time.Second), 0 // still never in the middle of a write
		}
		if time.Since(w.changed) < wait || time.Since(w.pushed) < every {
			gs.Status = "settling"
			return
		}
		if wait, err := e.hold(g, lg, w, gs, head); err != nil {
			fail(err)
			return
		} else if wait {
			return
		}
		s, err := e.push(g, lg, w, hs, "", false)
		if err != nil {
			fail(err)
			return
		}
		if v := e.via(g.ID, lg); v != "" {
			e.say(g, "uploaded this device's saves from %s", v)
		} else {
			e.say(g, "uploaded this device's saves")
		}
		gs.Status, gs.Heads, gs.Count = "ok", []string{s.ID}, gs.Count+1
	case "down":
		gs.Detail = head.Device
		if gs.Running {
			gs.Status = "behind"
			return
		}
		if !force && e.cfg.Manual {
			gs.Status = "down"
			return
		}
		if err := e.pull(g, lg, w, head); err != nil {
			fail(err)
			return
		}
		if v := e.via(g.ID, lg); v != "" && (head.DeviceID == e.cfg.DeviceID || !e.leads(g.ID, lg)) {
			e.say(g, "updated the saves in %s", v)
		} else if head.DeviceID == e.cfg.DeviceID {
			e.say(g, "updated the saves here")
		} else {
			e.say(g, "downloaded newer saves from %s", head.Device)
			e.tell(g.Name+" is ready to play", "Downloaded newer saves from "+head.Device+".")
		}
		gs.Status, gs.Saved, gs.Files, gs.Label = "ok", head.Saved, len(head.Files), head.Label
	case "ask":
		gs.Status = "conflict"
		if len(w.files) == 0 {
			gs.Detail = "gone"
		}
		known := false
		for _, h := range hs {
			known = known || g.here(w, h) || slices.ContainsFunc(all, func(s *Snapshot) bool {
				return slices.Contains(h.Ancestors, s.ID) && g.here(w, s)
			})
		}
		if !known && len(w.files) > 0 {
			gs.Choices = append(gs.Choices, local)
		}
		for _, h := range hs {
			gs.Choices = append(gs.Choices, Choice{ID: h.ID, Device: h.from(), Saved: h.Saved, Size: h.Size, Label: h.Label})
		}
		asked := slices.ContainsFunc(e.folders(g.ID), func(x *LocalGame) bool {
			o := e.watch[x.at(g.ID)]
			return o != nil && o.conflict
		})
		if !asked {
			w.conflict = true
			e.tell(g.Name+": which saves do you want to keep?", "Open PyroSync here or on your phone to choose.")
			if gs.Detail == "gone" {
				e.say(g, "needs your choice: the saves are gone from this device")
			} else {
				e.say(g, "needs your choice: these saves were played separately")
			}
		}
		// Share this side too, so the choice can also be made on the phone.
		if !known && len(w.files) > 0 && !slices.ContainsFunc(waiting(all), func(s *Snapshot) bool {
			return s.DeviceID == e.cfg.DeviceID && s.Place == lg.Key && g.here(w, s)
		}) {
			wait, every := e.settle, time.Duration(0)
			if gs.Running {
				wait, every = e.playSettle, e.playEvery
			}
			if time.Since(w.changed) >= wait && time.Since(w.aside) >= every {
				if _, err := e.push(g, lg, w, hs, "waiting", true); err != nil && !errors.Is(err, errChanged) {
					e.sayBad(g, err.Error())
				}
				w.aside = time.Now()
			}
		}
	}
}

// decide compares this device's saves with the shared history.
func decide(g Game, lg *LocalGame, w *watch, hs, all []*Snapshot) (string, *Snapshot) {
	empty := len(w.files) == 0
	if len(hs) == 0 {
		if empty {
			return "none", nil
		}
		return "up", nil
	}
	head := hs[len(hs)-1]
	for _, h := range hs {
		if !g.same(h, head) {
			return "ask", nil
		}
	}
	switch {
	case g.here(w, head):
		return "same", head
	case empty && lg.Base == "":
		return "down", head
	case empty:
		return "ask", head // saves vanished here: never pass that on by itself
	case lg.Base != "" && w.hash == lg.BaseHash:
		return "down", head
	case slices.ContainsFunc(hs, func(h *Snapshot) bool { return h.ID == lg.Base }):
		return "up", head
	}
	for _, s := range all {
		if slices.Contains(head.Ancestors, s.ID) && g.here(w, s) {
			return "down", head // exactly an older version the newest one was built on
		}
	}
	return "ask", head
}

// descend makes s build on its parents and everything they were built on.
func (s *Snapshot) descend(parents []*Snapshot) {
	seen := map[string]bool{}
	for _, p := range parents {
		s.Seq = max(s.Seq, p.Seq)
		for _, a := range append(slices.Clone(p.Ancestors), p.ID) {
			if !seen[a] {
				seen[a] = true
				s.Ancestors = append(s.Ancestors, a)
			}
		}
	}
	if n := len(s.Ancestors); n > maxChain {
		s.Ancestors = s.Ancestors[n-maxChain:]
	}
	s.Seq++
}

func (e *Engine) newFile(s *Snapshot) string {
	return fmt.Sprintf("%s/snapshots/%06d-%s-%s-%s.zip", gameDir(s.Game), s.Seq, time.Unix(s.Time, 0).UTC().Format("20060102T150405"), e.cfg.DeviceID, s.ID)
}

// waiting lists the newest unsettled side each folder of each device has shared during a conflict.
func waiting(all []*Snapshot) (out []*Snapshot) {
	settled := map[string]bool{}
	for _, s := range all {
		if !s.Aside {
			for _, a := range s.Ancestors {
				settled[a] = true
			}
		}
	}
	done := map[string]bool{}
	for i := len(all) - 1; i >= 0; i-- {
		if s := all[i]; s.Aside && s.Reason == "waiting" && !settled[s.ID] && !done[s.DeviceID+"/"+s.Place] {
			done[s.DeviceID+"/"+s.Place] = true
			out = append(out, s)
		}
	}
	return
}

func (e *Engine) push(g Game, lg *LocalGame, w *watch, parents []*Snapshot, reason string, aside bool) (*Snapshot, error) {
	defer e.startWork(g, "up")()
	now := time.Now()
	s := &Snapshot{ID: newID(8), Game: g.ID, DeviceID: e.cfg.DeviceID, Device: e.cfg.Device, Time: now.Unix(),
		Saved: newest(w.files), Hash: w.hash, Size: total(w.files), Label: w.label, Reason: reason, Aside: aside, Files: w.files, Exclude: w.rules, Place: lg.Key, Via: e.via(g.ID, lg)}
	if !aside { // it settles what this device was asking about
		all, _, err := e.snapshots(g.ID)
		if err != nil {
			return nil, err
		}
		for _, x := range waiting(all) {
			if x.DeviceID == e.cfg.DeviceID && (x.Place == lg.Key || reason == "kept" || !e.stillAsking(g.ID, x.Place)) {
				parents = append(slices.Clone(parents), x)
			}
		}
	}
	s.descend(parents)
	s.st, s.file = e.hub, e.newFile(s)
	if err := writeSnapshot(s.st, s.file, e.root(g, lg), s); err != nil {
		return nil, err
	}
	if !aside {
		w.pushed, w.fresh = now, true
		e.mark(Mark{g.ID, s.ID, s.Time, s.Size, s.Label, markKind(reason)})
		lg.Base, lg.BaseHash, lg.Rules = s.ID, w.hash, w.rules
		if err := e.save(); err != nil {
			return nil, err
		}
	}
	e.prune(g.ID)
	return s, nil
}

func (e *Engine) backup(g Game, lg *LocalGame, w *watch) (string, error) {
	if len(w.files) == 0 {
		return "", nil
	}
	now := time.Now()
	s := &Snapshot{ID: newID(8), Game: g.ID, DeviceID: e.cfg.DeviceID, Device: e.cfg.Device, Time: now.Unix(),
		Saved: newest(w.files), Seq: 1, Hash: w.hash, Size: total(w.files), Label: w.label, Files: w.files, Exclude: w.rules}
	dst := filepath.Join(e.backupDir(g.ID), fmt.Sprintf("%06d-%s-%s-%s.zip", 1, now.UTC().Format("20060102T150405"), e.cfg.DeviceID, s.ID))
	if err := writeSnapshot(folder{}, filepath.ToSlash(dst), e.root(g, lg), s); err != nil {
		return "", err
	}
	old := e.backups(g.ID)
	for i := keepBackups * max(1, len(e.folders(g.ID))); i < len(old); i++ {
		os.Remove(old[i].file)
	}
	return dst, nil
}

// backups on this device, newest first.
func (e *Engine) backups(id string) []*Snapshot {
	list, _ := os.ReadDir(e.backupDir(id))
	var out []*Snapshot
	for _, d := range list {
		if snapName.MatchString(d.Name()) {
			if s, err := readSnapshot(folder{}, filepath.Join(e.backupDir(id), d.Name())); err == nil {
				out = append(out, s)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return filepath.Base(out[i].file) > filepath.Base(out[j].file) })
	return out
}

// pull replaces this device's saves with a version: check it, back up, write, and undo on any error.
func (e *Engine) pull(g Game, lg *LocalGame, w *watch, s *Snapshot) error {
	defer e.startWork(g, "down")()
	id := s.ID
	tmp := filepath.Join(e.dir, "incoming.zip")
	s, err := fetch(s, tmp)
	defer os.Remove(tmp)
	if err == nil {
		err = verifySnapshot(s)
	}
	if err != nil {
		return err
	}
	bak, err := e.backup(g, lg, w)
	if err != nil {
		return fmt.Errorf("Could not back up your saves first, so nothing was changed: %w", err)
	}
	if e.isRunning(g, e.running()) {
		return errors.New("The game started, so nothing was changed.")
	}
	lg.Applying = bak
	if err := e.save(); err != nil {
		lg.Applying = ""
		return err
	}
	if err := e.write(g, lg, s); err != nil {
		if bak == "" {
			return err
		}
		b, e2 := readSnapshot(folder{}, bak)
		if e2 == nil {
			e2 = e.write(g, lg, b)
		}
		if e2 != nil {
			return fmt.Errorf("Download failed (%v), and putting your saves back failed too. They are safe in %s", err, bak)
		}
		lg.Applying = ""
		e.save()
		return fmt.Errorf("Download failed, so your saves were put back: %w", err)
	}
	root := e.root(g, lg)
	files, err := listFiles(root, g.Exclude)
	if err != nil {
		return err
	}
	h, err := hashAll(root, files)
	if err != nil {
		return err
	}
	w.files, w.sig, w.hash, w.label = files, signature(files), h, label(root, g.ID, files)
	w.rules = g.Exclude
	lg.Applying, lg.Base, lg.BaseHash, lg.Rules = "", id, h, g.Exclude
	return e.save()
}

func (e *Engine) prune(id string) {
	all, _, err := e.snapshots(id)
	if err != nil {
		return
	}
	limit := e.shared()
	keep, err := e.pins(id)
	if err != nil {
		return
	}
	for _, h := range append(heads(all), waiting(all)...) {
		keep[h.ID] = true
	}
	days := map[string]bool{}
	for i := len(all) - 1; i >= 0; i-- {
		s := all[i]
		if len(all)-i <= limit.Keep {
			keep[s.ID] = true
		}
		t := time.Unix(s.Time, 0)
		if day := t.Format("2006-01-02"); !days[day] && time.Since(t) < time.Duration(limit.Days)*24*time.Hour {
			days[day] = true
			keep[s.ID] = true
		}
	}
	for _, s := range all {
		if !keep[s.ID] {
			e.hub.Remove(s.file)
			delete(e.cache, s.file)
		}
	}
}

// ready gets a game's current picture for a button press, from its first folder.
func (e *Engine) ready(id string) (g Game, lg *LocalGame, w *watch, all []*Snapshot, err error) {
	lg = e.cfg.Games[id]
	g, w, all, err = e.readyAt(id, lg)
	return
}

func (e *Engine) readyAt(id string, lg *LocalGame) (g Game, w *watch, all []*Snapshot, err error) {
	if msg := e.hubErr(); msg != "" {
		err = errors.New(msg)
		return
	}
	if g, err = e.game(id); err != nil {
		return
	}
	if lg == nil || lg.Folder == "" {
		err = errors.New("Choose this game's save folder first.")
		return
	}
	run := e.isRunning(g, e.running())
	if run {
		err = fmt.Errorf("Close %s first.", g.Name)
		return
	}
	if lg.Applying != "" {
		err = errors.New("Still putting back your earlier saves. Try again in a moment.")
		return
	}
	if w, err = e.look(g, lg, run); err != nil {
		return
	}
	all, _, err = e.snapshots(id)
	return
}

// restore brings back an old version and makes it the newest for every device.
func (e *Engine) restore(id, version string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	g, lg, w, all, err := e.ready(id)
	if err != nil {
		return err
	}
	var s *Snapshot
	for _, x := range append(slices.Clone(all), e.backups(id)...) {
		if x.ID == version {
			s = x
		}
	}
	if s == nil {
		return errors.New("That version isn't there any more.")
	}
	hs := heads(all)
	if len(w.files) > 0 && !slices.ContainsFunc(all, func(x *Snapshot) bool { return g.here(w, x) }) {
		if _, err := e.push(g, lg, w, hs, "aside", true); err != nil {
			return err
		}
	}
	if err := e.pull(g, lg, w, s); err != nil {
		return err
	}
	if _, err := e.push(g, lg, w, hs, "restored", false); err != nil {
		return err
	}
	e.say(g, "went back to an earlier save from %s", s.Device)
	return nil
}

func (e *Engine) heartbeat(games []GameState) {
	d := DeviceInfo{ID: e.cfg.DeviceID, Name: e.cfg.Device, OS: runtime.GOOS, Games: map[string]DeviceGame{}, Version: version, Synced: e.cfg.Request, Mods: map[string]DeviceMods{}}
	for _, g := range games {
		if g.Mods != nil && g.Mods.Folder != "" {
			d.Mods[g.ID] = DeviceMods{g.Mods.Base, g.Mods.Status, g.Mods.Detail, g.Mods.Heads, g.Mods.Size, g.Mods.From, g.Mods.Made}
		}
		if g.Folder != "" {
			d.Games[g.ID] = DeviceGame{g.Base, g.Status, g.Saved, g.Detail, g.Running, g.Label, g.Idle, g.Hash}
		}
	}
	every := beatIdle
	if slices.ContainsFunc(games, func(g GameState) bool { return g.Running }) {
		every = beatPlaying
	}
	sig := fmt.Sprint(d)
	if sig == e.beatSig && time.Since(e.beat) < every {
		return
	}
	d.Seen = time.Now().Unix()
	if writeJSON(e.hub, "PyroSync/devices/"+d.ID+".json", d) == nil {
		e.beat, e.beatSig = time.Now(), sig
	}
}

func (e *Engine) devices() []DeviceInfo {
	out := []DeviceInfo{}
	for _, f := range e.jsonFiles("PyroSync/devices") {
		var d DeviceInfo
		if json.Unmarshal(f.data, &d) == nil && d.ID != "" {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].ID == e.cfg.DeviceID) != (out[j].ID == e.cfg.DeviceID) {
			return out[i].ID == e.cfg.DeviceID
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func inside(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

func (e *Engine) setHub(typed string) error { return e.setHubAs(typed, "", "") }

func (e *Engine) setHubAs(typed, user, pass string) (err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	was, wasPass := e.cfg.User, e.cfg.Pass
	e.cfg.User, e.cfg.Pass = strings.TrimSpace(user), pass
	defer func() {
		if err != nil {
			e.cfg.User, e.cfg.Pass = was, wasPass
		}
	}()
	hub := parseHub(typed)
	if e.cfg.Hub != "" && strings.TrimSpace(typed) == e.cfg.Hub {
		hub = e.cfg.Hub
	}
	st := e.openHub(hub)
	explain := func(err error) error { return fmt.Errorf("Can't save to that folder: %w", err) }
	if s, ok := st.(*share); ok {
		explain = func(err error) error { return errors.New(s.plain(err)) }
	} else {
		if fi, err := os.Stat(hub); err != nil || !fi.IsDir() || !filepath.IsAbs(hub) {
			return errors.New("That folder doesn't exist on this device.")
		}
		for _, lg := range e.allFolders() {
			if inside(hub, lg.Folder) || inside(lg.Folder, hub) {
				return errors.New("The shared folder can't be inside a game's save folder, or the other way round.")
			}
		}
		for _, lg := range e.cfg.Mods {
			if overlaps(hub, lg.Folder) {
				return errors.New("The shared folder can't be inside a mods folder, or the other way round.")
			}
		}
	}
	if _, err := st.Stat(marker); errors.Is(err, os.ErrNotExist) {
		if err := writeJSON(st, marker, map[string]any{"app": "PyroSync", "format": 1}); err != nil {
			return explain(err)
		}
	} else if err != nil {
		return explain(err)
	}
	test := "PyroSync/" + e.cfg.DeviceID + ".pyrosync-tmp" // reading isn't enough: uploads must work too
	f, err := st.Create(test)
	if err != nil {
		return explain(err)
	}
	f.Close()
	st.Remove(test)
	if s, ok := e.hub.(*share); ok {
		s.close()
	}
	e.hub = st
	if e.cfg.Hub != hub {
		e.recalled, e.before = true, nil
		e.cfg.Hub, e.cache, e.beatSig = hub, map[string]cached{}, ""
		e.files, e.logDirty, e.updates, e.statsDirty = map[string]cachedJSON{}, true, nil, true
		e.statsSent = ""
		e.cfg.Shared, e.cfg.Request, e.cfg.Known = Shared{}, "", nil
		for _, lg := range e.allFolders() { // another shared folder has another history
			lg.Base, lg.BaseHash = "", ""
		}
		for _, lg := range e.cfg.Mods {
			lg.Base, lg.BaseHash, lg.Applying = "", "", ""
		}
	}
	return e.save()
}

// setFolder chooses a game's save folder, or the first of several. No folder stops syncing the game here.
func (e *Engine) setFolder(id, dir string) error {
	e.mu.Lock()
	key := ""
	if lg := e.cfg.Games[id]; lg != nil {
		key = lg.Key
	}
	e.mu.Unlock()
	return e.placeFolder(id, key, dir, false)
}

// placeFolder changes the folder with that key, or adds one more.
func (e *Engine) placeFolder(id, key, dir string, more bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.hubErr() == "" {
		e.readGames() // so markers of earlier deletions don't count against what is set up now
	}
	g, err := e.game(id)
	if err != nil {
		return err
	}
	all := e.folders(id)
	if dir == "" {
		if e.applying(id) {
			return errors.New("Still putting back your earlier saves. Try again in a moment.")
		}
		e.dropFolders(id)
		return e.save()
	}
	var lg *LocalGame
	if more = more && len(all) > 0; !more {
		if i := slices.IndexFunc(all, func(x *LocalGame) bool { return x.Key == key }); i >= 0 {
			lg = all[i]
		} else if len(all) > 0 {
			return errors.New("That folder isn't synced any more.")
		}
	}
	if lg != nil && lg.Applying != "" {
		return errors.New("Still putting back your earlier saves. Try again in a moment.")
	}
	dir = filepath.Clean(strings.TrimSpace(dir))
	if !filepath.IsAbs(dir) {
		return errors.New("Give the full path of the folder.")
	}
	conv, dir := converterFor(id, dir)
	if conv != nil {
		if _, err := conv.files(dir); err != nil {
			return err
		}
	} else if id == "gta6" {
		var ok bool
		if dir, ok = gtaSaves(dir); !ok {
			return errors.New("There's no GTA VI data (7952987A) in that folder. Start the game once and save, or choose the runner's data folder.")
		}
	} else if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return errors.New("That folder doesn't exist on this device.")
	}
	home, _ := os.UserHomeDir()
	if dir == filepath.Dir(dir) || inside(home, dir) {
		return errors.New("That's too much to sync. Choose the save folder itself.")
	}
	if _, local := e.hub.(folder); local && e.cfg.Hub != "" && (inside(dir, e.cfg.Hub) || inside(e.cfg.Hub, dir)) {
		return errors.New("That's the shared folder. Choose the folder the game saves to.")
	}
	for _, m := range e.cfg.Mods {
		if overlaps(dir, m.Folder) {
			return errors.New("That overlaps with a mods folder that already syncs.")
		}
	}
	for _, x := range all {
		if x != lg && samePlace(dir, x.Folder) {
			return errors.New("That folder syncs here already.")
		}
	}
	if _, err := listFiles(dir, g.Exclude); err != nil {
		return err
	}
	if lg != nil {
		lg.Warn = nil
	}
	if lg == nil || lg.Folder != dir {
		was, next := lg, LocalGame{Folder: dir}
		if conv != nil {
			next.Format = conv.ID
		}
		switch {
		case was != nil: // same place in the list, but another folder has nothing to do with the old one
			next.Key, next.More, next.Art = was.Key, was.More, was.Art
			*was = next
			lg = was
		case more:
			next.Key = newID(4)
			lg = &next
			all[0].More = append(all[0].More, lg)
		default:
			lg = &next
			e.cfg.Games[id] = lg
		}
		e.forgetConverted(lg.at(id))
		if !slices.ContainsFunc(e.stats.Marks, func(m Mark) bool { return m.G == id && m.Kind == "added" }) {
			e.mark(Mark{G: id, T: time.Now().Unix(), Kind: "added"})
		}
		delete(e.watch, lg.at(id))
	}
	return e.save()
}

func split(s string) []string {
	out := []string{}
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

func (e *Engine) addGame(name, procs, exclude string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return "", errors.New(msg)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("Give the game a name.")
	}
	e.readGames()
	if err := e.inList(name); err != nil {
		return "", err
	}
	leave, err := cleanPatterns(lines(exclude))
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(leave, func(p string) bool { return strings.Contains(p, "/") }) {
		if err := e.needsNewer(); err != nil {
			return "", err
		}
	}
	if g, ok := knownGame(name); ok {
		return e.addKnown(g, leave)
	}
	g := Game{ID: "c" + newID(5), Name: name, Procs: programs(split(procs)), Exclude: leave}
	if err := writeJSON(e.hub, gameDir(g.ID)+"/game.json", g); err != nil {
		return "", err
	}
	e.readGames()
	return g.ID, nil
}

// dropGame undoes addGame when its folder turned out to be unusable.
func (e *Engine) dropGame(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hub.Remove(gameDir(id) + "/options.json")
	e.hub.Remove(gameDir(id) + "/game.json")
	e.hub.Remove(gameDir(id) + "/snapshots") // only goes when empty
	e.hub.Remove(gameDir(id))
	e.readGames()
}

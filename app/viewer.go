package main

import (
	"archive/zip"
	"bufio"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Viewer mode is the phone app: it has no saves of its own. It reads the shared folder, and a choice made
// here becomes a new version built on everything it settles, which the devices then pick up as usual.

//go:embed web/phone.html
var phonePage []byte

type PhoneGame struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Status    string     `json:"status"` // ok, empty, conflict, arriving, error
	Detail    string     `json:"detail"`
	Latest    *Choice    `json:"latest"`
	Made      int64      `json:"made"` // when the latest version was uploaded
	Reason    string     `json:"reason"`
	Heads     []string   `json:"heads"`
	Count     int        `json:"count"`
	Choices   []Choice   `json:"choices"`
	Devices   []PhoneOn  `json:"devices"`
	Art       int64      `json:"art"`
	Played    Played     `json:"played"`
	Stored    int64      `json:"stored"`
	Leave     []string   `json:"leave"`
	Procs     []string   `json:"procs"`
	Builtin   bool       `json:"builtin"`
	Unchecked bool       `json:"unchecked"`
	Mods      *PhoneMods `json:"mods"`
	settling  []*Snapshot
}

// PhoneOn is one game on one device.
type PhoneOn struct {
	Device  string `json:"device"`
	Status  string `json:"status"`
	Detail  string `json:"detail"`
	Running bool   `json:"running"`
	Latest  bool   `json:"latest"`
	Saved   int64  `json:"saved"`
	Label   string `json:"label"`
	Idle    bool   `json:"idle"`
	ID      string `json:"id"`
}

type PhoneState struct {
	Hub      string       `json:"hub"`
	HubError string       `json:"hubError"`
	Games    []PhoneGame  `json:"games"`
	Devices  []DeviceInfo `json:"devices"`
	Log      []LogLine    `json:"log"`
	Version  string       `json:"version"`
	At       int64        `json:"at"`
	Shared   Shared       `json:"shared"`
	Request  syncRequest  `json:"request"`
	Update   string       `json:"update"` // newest version in the updates folder
	Mine     bool         `json:"mine"`   // and it is newer than this app
	Note     string       `json:"note"`
	User     string       `json:"user"`
	HasPass  bool         `json:"hasPass"`
	Theme    string       `json:"theme"`
	Sort     string       `json:"sort"`
	Old      bool         `json:"old"` // from the last launch; the real one is on its way
	HasKey   bool         `json:"hasGridKey"`
}

func (e *Engine) phoneGame(g Game, devs []DeviceInfo) PhoneGame {
	p := PhoneGame{ID: g.ID, Name: g.Name, Heads: []string{}, Choices: []Choice{}, Devices: []PhoneOn{}, Leave: g.Leave, Procs: g.Procs, Builtin: g.Builtin, Unchecked: g.Unchecked}
	all, pending, err := e.snapshots(g.ID)
	if err != nil {
		p.Status, p.Detail = "error", err.Error()
		return p
	}
	hs := heads(all)
	p.Count = len(all)
	for _, s := range all {
		p.Stored += s.stored
	}
	for _, h := range hs {
		p.Heads = append(p.Heads, h.ID)
	}
	asking := map[string]bool{}
	for _, d := range devs {
		x, ok := d.Games[g.ID]
		if !ok {
			continue
		}
		asking[d.ID] = x.Status == "conflict"
		p.Devices = append(p.Devices, PhoneOn{d.Name, x.Status, x.Detail, x.Running, slices.Contains(p.Heads, x.Base), x.Saved, x.Label, x.Idle, d.ID})
	}
	choice := func(s *Snapshot) Choice {
		return Choice{ID: s.ID, Device: s.from(), Saved: s.Saved, Size: s.Size, Label: s.Label}
	}
	if n := len(hs); n > 0 {
		c := choice(hs[n-1])
		p.Latest, p.Made, p.Reason = &c, hs[n-1].Time, hs[n-1].Reason
	}
	p.settling = slices.Clone(hs)
	var sides []*Snapshot
	offer := func(s *Snapshot) {
		if !slices.ContainsFunc(sides, func(x *Snapshot) bool { return g.same(x, s) }) {
			sides = append(sides, s)
			p.Choices = append(p.Choices, choice(s))
		}
	}
	for _, h := range hs {
		offer(h)
	}
	for _, s := range waiting(all) {
		if asking[s.DeviceID] {
			p.settling = append(p.settling, s)
			offer(s)
		}
	}
	switch {
	case pending:
		p.Status = "arriving"
	case len(p.Choices) > 1:
		p.Status = "conflict"
	case len(hs) == 0:
		p.Status = "empty"
	default:
		p.Status = "ok"
	}
	if p.Status != "conflict" {
		p.Choices = []Choice{}
	}
	return p
}

func (e *Engine) phone() PhoneState {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.remember()
	st := e.phoneLook()
	e.memorize(st)
	if st.HubError == "" {
		e.shown = &st
	}
	return st
}

// lastTime is what the phone showed when it was last open, for right after the launch.
func (e *Engine) lastTime() *PhoneState {
	if !e.mu.TryLock() {
		return nil
	}
	defer e.mu.Unlock()
	e.remember()
	st := e.before
	e.before = nil
	if st != nil {
		st.Old, st.Version, st.Theme, st.Sort = true, version, e.cfg.theme(), e.cfg.Sort
	}
	return st
}

func (e *Engine) phoneLook() PhoneState {
	defer e.oneLook()()
	st := PhoneState{Theme: e.cfg.theme(), Sort: e.cfg.Sort, HasKey: e.cfg.GridKey != "", User: e.cfg.User, HasPass: e.cfg.Pass != "", Hub: e.cfg.Hub, HubError: e.hubErr(), Version: version, Games: []PhoneGame{}, Devices: []DeviceInfo{}, Log: []LogLine{}, At: time.Now().Unix()}
	if st.HubError != "" {
		return st
	}
	e.readGames()
	st.Devices = e.devices()
	e.readShared()
	e.readTheme()
	st.Theme = e.cfg.theme()
	stats := e.allStats()
	for _, g := range e.games() {
		p := e.phoneGame(g, st.Devices)
		p.Mods = e.phoneMods(g.ID, st.Devices)
		p.Art, p.Played = e.artVersion(g.ID), played(stats, g.ID)
		st.Games = append(st.Games, p)
	}
	st.Shared, st.Request = e.shared(), e.readRequest()
	if m, note := e.newestUpdate(); m != nil {
		_, forPhone := m.Files["android/arm64"]
		st.Update, st.Mine, st.Note = m.Version, forPhone && newer(m.Version, version), note
	} else {
		st.Note = note
	}
	e.shareLog()
	e.shareStats(true)
	st.Log = recent(e.allLogs())
	return st
}

// promote makes a version the newest one for every device. It settles every open choice for that game.
func (e *Engine) promote(id, versionID, reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	g, err := e.game(id)
	if err != nil {
		return err
	}
	p := e.phoneGame(g, e.devices())
	if p.Status == "error" {
		return errors.New(p.Detail)
	}
	if p.Status == "arriving" {
		return errors.New("A newer version is still arriving. Try again in a moment.")
	}
	all, _, err := e.snapshots(id)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(all, func(s *Snapshot) bool { return s.ID == versionID })
	if i < 0 {
		return errors.New("That version isn't there any more.")
	}
	if reason == "kept" && !slices.ContainsFunc(p.Choices, func(c Choice) bool { return c.ID == versionID }) {
		return errors.New("Things changed while you were choosing. Check the choices again.")
	}
	tmp := filepath.Join(e.dir, "incoming.zip")
	defer os.Remove(tmp)
	src, err := fetch(all[i], tmp)
	if err == nil {
		err = verifySnapshot(src)
	}
	if err != nil {
		return err
	}
	s := *all[i]
	s.ID, s.Time, s.Reason, s.Aside, s.Seq, s.Ancestors = newID(8), time.Now().Unix(), reason, false, 0, nil
	s.descend(p.settling)
	s.st, s.file = e.hub, e.newFile(&s)
	if err := copySnapshot(src, &s); err != nil {
		return err
	}
	e.mark(Mark{g.ID, s.ID, s.Time, s.Size, s.Label, markKind(reason)})
	if reason == "kept" {
		e.say(g, "chose the saves from %s for all devices", s.Device)
	} else {
		e.say(g, "went back to an earlier save from %s for all devices", s.Device)
	}
	e.shareLog()
	return nil
}

// copySnapshot writes the same files under a new snapshot.json.
func copySnapshot(src, s *Snapshot) (err error) {
	c, z, err := openZip(src.st, src.file)
	if err != nil {
		return err
	}
	defer c.Close()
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
	w := zip.NewWriter(buf)
	f, err := w.Create("snapshot.json")
	if err != nil {
		return err
	}
	if err = json.NewEncoder(f).Encode(s); err != nil {
		return err
	}
	for _, x := range z.File {
		if strings.HasPrefix(x.Name, "files/") {
			if err = w.Copy(x); err != nil {
				return err
			}
		}
	}
	if err = w.Close(); err != nil {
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

// Alert is something the phone may notify about. Key stays the same until something new happens.
type Alert struct {
	Key   string `json:"key"`
	Kind  string `json:"kind"` // conflict, error, save
	Title string `json:"title"`
	Text  string `json:"text"`
}

func (e *Engine) alerts() ([]Alert, error) {
	st := e.phone()
	if st.HubError != "" {
		return nil, errors.New(st.HubError)
	}
	return alertsFrom(st), nil
}

func alertsFrom(st PhoneState) []Alert {
	out := []Alert{}
	for _, g := range st.Games {
		if g.Status == "conflict" {
			key, names := "conflict:"+g.ID, []string{}
			for _, c := range g.Choices {
				key += ":" + c.ID
				names = append(names, c.Device)
			}
			out = append(out, Alert{key, "conflict", g.Name + ": which saves do you want to keep?", "New progress on " + strings.Join(names, " and ")})
		} else if g.Latest != nil {
			text := "From " + g.Latest.Device
			if g.Latest.Label != "" {
				text = g.Latest.Label + ", from " + g.Latest.Device
			}
			out = append(out, Alert{"save:" + g.ID + ":" + g.Latest.ID, "save", g.Name + ": new save", text})
		}
		for _, d := range g.Devices {
			if d.Status == "held" {
				out = append(out, Alert{"held:" + g.ID + ":" + d.Device + ":" + d.Detail, "conflict", g.Name + ": is this save all right?", d.Device + " is holding it back. " + d.Detail})
			}
			if d.Status == "error" {
				out = append(out, Alert{"error:" + g.ID + ":" + d.Device + ":" + d.Detail, "error", g.Name + " isn't syncing on " + d.Device, d.Detail})
			}
		}
	}
	if st.Mine {
		out = append(out, Alert{"update:" + st.Update, "error", "PyroSync " + st.Update + " is ready", "Open the app to update it."})
	}
	return out
}

// widgetLines is what the home screen widget shows: a title, a status and a detail for each game.
func widgetLines(st PhoneState) [][3]string {
	out := [][3]string{}
	for _, g := range st.Games {
		if g.Latest == nil {
			continue
		}
		status := "Up to date"
		for _, d := range g.Devices {
			if !d.Latest && status == "Up to date" {
				status = "Waiting for " + d.Device
			}
		}
		for _, d := range g.Devices {
			for _, x := range st.Devices {
				if d.Running && !d.Idle && x.Name == d.Device && st.At-x.Seen < int64(onFor/time.Second) {
					status = "Playing on " + d.Device
				}
			}
		}
		held := slices.ContainsFunc(g.Devices, func(d PhoneOn) bool { return d.Status == "held" })
		if g.Status == "conflict" || held {
			status = "Needs your choice"
		}
		name := g.Latest.Label
		if name == "" {
			name = "Latest save"
		}
		out = append(out, [3]string{g.Name, status, name + ", " + g.Latest.Device})
	}
	return out
}

// runViewer serves the phone's own window. Only the app knows the key, so other apps on the phone can't use it.
func runViewer(dir string, check bool) error {
	if check {
		e := &Engine{dir: dir, cache: map[string]cached{}, files: map[string]cachedJSON{}}
		if err := readJSON(folder{}, e.cfgFile(), &e.cfg); err != nil || e.cfg.Hub == "" {
			return errors.New("not set up")
		}
		e.hub, e.quiet = e.openHub(e.cfg.Hub), true
		st := e.phone()
		if st.HubError != "" {
			return errors.New(st.HubError)
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"alerts": alertsFrom(st), "widget": widgetLines(st)})
	}
	key := os.Getenv("PYROSYNC_KEY")
	if len(key) < 16 {
		return errors.New("PYROSYNC_KEY is missing")
	}
	e, err := newEngine(dir)
	if err != nil {
		return err
	}
	e.noUpdates = true
	if e.cfg.Device == "" || e.cfg.Device == "localhost" {
		e.cfg.Device = "Phone"
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	go func() { // the app keeps our input open; when it ends, so do we
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}()
	fmt.Println("PORT", l.Addr().(*net.TCPAddr).Port)
	return http.Serve(l, e.viewerHandler(l.Addr().String(), key))
}

func (e *Engine) viewerHandler(addr, key string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", e.servePage(withPlay(phonePage)))
	mux.HandleFunc("POST /api/upload", e.upload)
	api := apiOn(mux)
	api("state", func(q map[string]string) (any, error) {
		if st := e.lastTime(); st != nil {
			return st, nil
		}
		return e.phone(), nil
	})
	api("setup", func(q map[string]string) (any, error) {
		if n := strings.TrimSpace(q["device"]); n != "" {
			e.mu.Lock()
			e.cfg.Device = n[:min(len(n), 40)]
			e.mu.Unlock()
		}
		if !strings.HasPrefix(parseHub(q["hub"]), "smb://") {
			return nil, errors.New("Type your server's IP address, such as 192.168.1.10.")
		}
		if err := e.setHubAs(q["hub"], q["user"], e.passFrom(q)); err != nil {
			return nil, err
		}
		return e.phone(), nil
	})
	common(e, api)
	api("setart", func(q map[string]string) (any, error) { return nil, e.setArt(q["game"], q["from"]) })
	api("widget", func(q map[string]string) (any, error) {
		e.mu.Lock()
		st := e.shown
		e.mu.Unlock()
		if st == nil {
			return widgetLines(e.phone()), nil
		}
		return widgetLines(*st), nil // what the screen shows; no need to ask the server again
	})
	api("apk", func(q map[string]string) (any, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if msg := e.hubErr(); msg != "" {
			return nil, errors.New(msg)
		}
		m, _ := e.waitingUpdate()
		if m == nil {
			return nil, errors.New("There's no newer version for this phone.")
		}
		file := filepath.Join(e.dir, "update.apk")
		if err := e.download(m, file); err != nil {
			return nil, fmt.Errorf("Couldn't get the update: %w", err)
		}
		return map[string]string{"file": file}, nil
	})
	api("held", func(q map[string]string) (any, error) {
		return nil, e.answerFrom(q["game"], q["device"], q["keep"] == "true")
	})
	api("find", func(q map[string]string) (any, error) { return scan(prefixes(q["nets"])), nil })
	api("resolve", func(q map[string]string) (any, error) {
		if err := e.promote(q["game"], q["choice"], "kept"); err != nil {
			return nil, err
		}
		return e.phone(), nil
	})
	api("restore", func(q map[string]string) (any, error) {
		if err := e.promote(q["game"], q["version"], "restored"); err != nil {
			return nil, err
		}
		return e.phone(), nil
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != addr || r.Method == "POST" && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-PyroSync")), []byte(key)) != 1 {
			http.Error(w, "forbidden", 403)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

// prefixes reads "192.168.1,10.0.0"; Android won't let us list networks ourselves, so the app passes them in.
func prefixes(s string) map[[3]byte]bool {
	out := map[[3]byte]bool{}
	for _, p := range split(s) {
		if ip := net.ParseIP(p + ".1").To4(); ip != nil && ip.IsPrivate() && len(out) < 4 {
			out[[3]byte(ip[:3])] = true
		}
	}
	return out
}

// Logs: each device writes only its own file, and everyone reads them all.

type deviceLog struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Lines []LogLine `json:"lines"`
}

const logDir = "PyroSync/log"

func (e *Engine) shareLog() {
	if !e.logDirty || e.quiet {
		return
	}
	if writeJSON(e.hub, logDir+"/"+e.cfg.DeviceID+".json", deviceLog{e.cfg.DeviceID, e.cfg.Device, e.log}) == nil {
		e.logDirty = false
	}
}

func (e *Engine) allLogs() []LogLine {
	out := []LogLine{}
	mine := false
	for _, f := range e.jsonFiles(logDir) {
		var d deviceLog
		if json.Unmarshal(f.data, &d) != nil {
			continue
		}
		if d.ID == e.cfg.DeviceID {
			mine = true
			d.Lines = e.log
		}
		for _, l := range d.Lines {
			l.Device = d.Name
			out = append(out, l)
		}
	}
	if !mine {
		for _, l := range e.log {
			l.Device = e.cfg.Device
			out = append(out, l)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time > out[j].Time })
	return out[:min(len(out), 3000)]
}

// recent is the part of the log that goes with every update of a screen.
func recent(l []LogLine) []LogLine { return l[:min(len(l), 20)] }

// common are the buttons the PC window and the phone share.
func common(e *Engine, api func(string, func(map[string]string) (any, error))) {
	api("history", func(q map[string]string) (any, error) { return e.history(q["game"]) })
	api("pin", func(q map[string]string) (any, error) { return nil, e.pin(q["game"], q["version"], q["on"] == "true") })
	api("timeline", func(q map[string]string) (any, error) { return e.timeline(q["game"]) })
	api("art", func(q map[string]string) (any, error) { return e.art(q["game"]) })
	api("snapshot", func(q map[string]string) (any, error) {
		if e.running != nil && !e.noUpdates {
			e.tick(q["game"])
		}
		return nil, e.snapshotNow(q["game"], q["name"])
	})
	api("syncall", func(q map[string]string) (any, error) { return nil, e.syncAll(q["update"] == "true") })
	api("shared", func(q map[string]string) (any, error) {
		k, err1 := strconv.Atoi(q["keep"])
		d, err2 := strconv.Atoi(q["days"])
		if err1 != nil || err2 != nil {
			return nil, errors.New("Type whole numbers.")
		}
		idle, err := strconv.Atoi(q["idle"])
		if err != nil {
			idle = e.idleSetting()
		}
		return nil, e.setShared(Shared{k, d, q["auto"] != "true", idle})
	})
	after := func(err error) (any, error) {
		if err == nil && e.running != nil && !e.noUpdates {
			e.tick("")
		}
		return nil, err
	}
	api("delgame", func(q map[string]string) (any, error) { return after(e.deleteGame(q["game"])) })
	api("deldevice", func(q map[string]string) (any, error) { return after(e.deleteDevice(q["device"])) })
	api("log", func(q map[string]string) (any, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.hubErr() != "" {
			out := slices.Clone(e.log)
			slices.Reverse(out)
			for i := range out {
				out[i].Device = e.cfg.Device
			}
			return append([]LogLine{}, out...), nil
		}
		return e.allLogs(), nil
	})
	api("files", func(q map[string]string) (any, error) {
		return e.leaveView(q["game"], q["path"], lines(q["leave"]), q["find"])
	})
	api("game", func(q map[string]string) (any, error) {
		if err := e.setOptions(q["game"], lines(q["leave"]), split(q["procs"])); err != nil {
			return nil, err
		}
		return nil, e.setCheck(q["game"], q["check"] != "false")
	})
	api("compare", func(q map[string]string) (any, error) { return e.compare(q["game"], q["version"], q["with"]) })
	api("some", func(q map[string]string) (any, error) {
		err := e.restoreSome(q["game"], q["version"], paths(q["files"]), paths(q["dirs"]))
		if err == nil && e.running != nil && !e.noUpdates {
			e.tick(q["game"])
		}
		return nil, err
	})
	api("sort", func(q map[string]string) (any, error) {
		if !slices.Contains([]string{"saved", "played", "name"}, q["by"]) {
			return nil, errors.New("There's no such order.")
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		e.cfg.Sort = q["by"]
		return nil, e.save()
	})
	api("theme", func(q map[string]string) (any, error) {
		return nil, e.setTheme(q["name"])
	})
	api("artsearch", func(q map[string]string) (any, error) {
		e.mu.Lock()
		if k := strings.TrimSpace(q["key"]); k != "" {
			e.cfg.GridKey = k
			e.save()
		}
		key := e.cfg.GridKey
		e.mu.Unlock()
		if q["dns"] != "" {
			useDNS(split(q["dns"]))
		}
		return searchArt(q["term"], key)
	})
	api("fix", func(q map[string]string) (any, error) {
		s, err1 := strconv.ParseInt(q["start"], 10, 64)
		n, err2 := strconv.ParseInt(q["length"], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, errors.New("Type whole numbers.")
		}
		return nil, e.fixSession(q["device"], q["game"], s, n)
	})
}

func (e *Engine) idleSetting() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.shared().Idle
}

// passFrom keeps the stored password when the box was left empty for the same user.
func (e *Engine) passFrom(q map[string]string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if q["pass"] == "" && strings.TrimSpace(q["user"]) == e.cfg.User {
		return e.cfg.Pass
	}
	return q["pass"]
}

type cachedJSON struct {
	size, mod int64
	data      []byte
}

// jsonFiles reads the .json files in a shared folder, skipping ones that haven't changed.
func (e *Engine) jsonFiles(dir string) []cachedJSON {
	list, err := e.hub.ReadDir(dir)
	if err != nil {
		return nil
	}
	type want struct {
		fi   fs.FileInfo
		name string
		data []byte
	}
	var names []string
	var todo []*want
	for _, fi := range list {
		name := dir + "/" + fi.Name()
		if !strings.HasSuffix(name, ".json") || fi.Size() > 4<<20 {
			continue
		}
		names = append(names, name)
		c, ok := e.files[name]
		// A file written twice in one second can keep its date, so recent ones are read again.
		if !ok || c.size != fi.Size() || c.mod != fi.ModTime().UnixNano() || time.Since(fi.ModTime()) < 10*time.Second {
			todo = append(todo, &want{fi: fi, name: name})
		}
	}
	inParallel(len(todo), func(i int) {
		f, err := e.hub.Open(todo[i].name)
		if err != nil {
			return
		}
		defer f.Close()
		if b, err := io.ReadAll(f); err == nil && json.Valid(b) {
			todo[i].data = b
		}
	})
	for _, w := range todo {
		if w.data != nil {
			e.files[w.name] = cachedJSON{w.fi.Size(), w.fi.ModTime().UnixNano(), w.data}
		}
	}
	var out []cachedJSON
	for _, n := range names {
		if c := e.files[n]; c.data != nil {
			out = append(out, c)
		}
	}
	return out
}

// Pins are empty marker files, so any device can add or remove one.

func (e *Engine) pins(id string) (map[string]bool, error) {
	out := map[string]bool{}
	list, err := e.hub.ReadDir(gameDir(id) + "/pins")
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	for _, f := range list {
		out[f.Name()] = true
	}
	return out, err
}

func (e *Engine) pin(id, versionID string, on bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	if _, err := e.game(id); err != nil {
		return err
	}
	all, _, err := e.snapshots(id)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(all, func(s *Snapshot) bool { return s.ID == versionID }) {
		return errors.New("That version isn't there any more.")
	}
	name := gameDir(id) + "/pins/" + versionID
	if !on {
		if err := e.hub.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := e.hub.MkdirAll(gameDir(id) + "/pins"); err != nil {
		return err
	}
	f, err := e.hub.Create(name)
	if err != nil {
		return err
	}
	return f.Close()
}

// paths reads one file name per line; unlike patterns they may hold commas.
func paths(s string) (out []string) {
	for _, l := range strings.Split(s, "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return
}

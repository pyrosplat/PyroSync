package main

import (
	"archive/zip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSyncNowReachesEveryDevice(t *testing.T) {
	a, b, _, hub := three(t)
	p := phoneOn(t, hub)
	a.put(slot+"v1/0", "one")
	a.sync("gta6", "ok")
	a.settle, a.playSettle, a.playEvery = 0, time.Hour, time.Hour
	b.cfg.Manual = true
	a.run["vodka.exe"] = true
	a.put(slot+"v1/0", "while playing")
	a.sync("gta6", "settling")
	b.sync("gta6", "down") // waits for a button on this device
	a.ok(p.syncAll(false))
	a.sync("gta6", "settling") // changed a moment ago: never copy in the middle of a write
	if a.cfg.Request != "" {
		t.Fatal("answered before it was done")
	}
	a.watch["gta6"].changed = time.Now().Add(-5 * time.Second)
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	b.has(slot+"v1/0", "while playing")
	st := p.phone()
	for _, d := range st.Devices {
		if d.Name != "Handheld" && (d.Synced != st.Request.ID || d.Version != version) {
			t.Fatalf("%+v", d)
		}
	}
}

func TestKeepSettingIsSharedAndSafe(t *testing.T) {
	a, b, _, hub := three(t)
	p := phoneOn(t, hub)
	for i := range 30 {
		a.put(slot+"v1/0", string(rune('A'+i)))
		a.sync("gta6", "ok")
	}
	count := func() int { all, _, _ := a.snapshots("gta6"); return len(all) }
	if count() != 20 {
		t.Fatal(count())
	}
	if p.setShared(Shared{Keep: 1}) == nil {
		t.Fatal("accepted 1")
	}
	a.ok(p.setShared(Shared{Keep: 40, Days: 0}))
	b.sync("gta6", "ok")
	os.Remove(filepath.Join(hub, settingsFile)) // the file goes missing for a moment
	for i := range 25 {
		b.put(slot+"v1/0", string(rune('a'+i)))
		b.sync("gta6", "ok")
	}
	if count() != 40 {
		t.Fatal(count())
	}
	a.ok(p.setShared(Shared{Keep: 5, Days: 0}))
	if count() != 5 {
		t.Fatal(count())
	}
}

func TestPlayTimeAndTimeline(t *testing.T) {
	a, b, _, hub := three(t)
	p := phoneOn(t, hub)
	a.put(slot+"v1/0", "one")
	a.sync("gta6", "ok")
	now := time.Now().Unix()
	// 30 minutes, then asleep for two hours with the game open, then 10 more minutes
	for x := now - 10000; x <= now-10000+1800; x += 60 {
		a.playing("gta6", x)
	}
	for x := now - 600; x < now; x += 60 {
		a.playing("gta6", x)
	}
	b.playing("gta6", now-5000)
	b.playing("gta6", now-4900)
	b.playing("d2r", now-30) // too short to count
	a.shareStats(true)
	b.shareStats(true)
	b.sync("gta6", "ok")
	pl := p.phone().Games[0].Played
	if pl.Devices["Desktop"] != 1800+540 || pl.Devices["Laptop"] != 100 || pl.Total != 2440 || pl.Week != 2440 {
		t.Fatalf("%+v", pl)
	}
	for i := range 30 {
		a.put(slot+"v1/0", string(rune('A'+i)))
		a.sync("gta6", "ok")
	}
	a.shareStats(true)
	a.ok(p.snapshotNow("gta6", "Before the big heist"))
	l, err := p.timeline("gta6")
	a.ok(err)
	if len(l.Sessions) != 3 || len(l.Devices) != 2 || len(l.Marks) != 31 || l.Added == 0 || l.Added > now {
		t.Fatalf("%d sessions, %d devices, %d saves", len(l.Sessions), len(l.Devices), len(l.Marks))
	}
	if m := l.Marks[0]; !m.Now || !m.Have || m.Name != "Before the big heist" {
		t.Fatalf("%+v", m)
	}
	if m := l.Marks[30]; m.Have { // cleaned up, but still on the timeline
		t.Fatalf("%+v", m)
	}
	// restarting keeps the time
	again, err := newEngine(a.dir)
	a.ok(err)
	if len(again.stats.Sessions) != 2 {
		t.Fatal(again.stats.Sessions)
	}
}

func TestPlayTimeFrom12Log(t *testing.T) {
	dir := t.TempDir()
	n := builtins[0].Name
	writeJSON(folder{}, filepath.Join(dir, "log.json"), []LogLine{{Time: 1000, Game: n, Text: "stopped playing"}, {Time: 2000, Game: n, Text: "started playing"}, {Time: 5600, Game: n, Text: "stopped playing"}, {Time: 9000, Game: n, Text: "started playing"}})
	e, err := newEngine(dir)
	if err != nil || len(e.stats.Sessions) != 1 || e.stats.Sessions[0].E != 5600 {
		t.Fatal(err, e.stats.Sessions)
	}
}

func TestWrongFolderWarning(t *testing.T) {
	a, _, _, _ := three(t)
	a.folderWait = 0
	a.detect = func(g Game, hub string) []Found {
		return []Found{{Path: "/other/7952987A/saves", Name: "VODKA", Saved: time.Now().Unix()}}
	}
	a.put(slot+"v1/0", "one")
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(a.folder, filepath.FromSlash(slot+"v1/0")), old, old)
	a.sync("gta6", "ok")
	play := func(minutes int64) {
		now := time.Now().Unix()
		for x := now - minutes*60; x < now; x += 60 {
			a.playing("gta6", x)
		}
		a.run["vodka.exe"] = true
		a.sync("gta6", "ok")
		a.run["vodka.exe"] = false
		a.tick("")
		a.tick("")
		time.Sleep(50 * time.Millisecond)
	}
	play(5) // too short to say
	if a.sync("gta6", "ok").Warn != nil {
		t.Fatal("too eager")
	}
	a.stats.Sessions = nil
	play(20)
	if w := a.sync("gta6", "ok").Warn; w == nil || w.Name != "VODKA" {
		t.Fatal(w)
	}
	a.stats.Sessions = nil
	now := time.Now().Unix()
	for x := now - 1200; x < now; x += 60 {
		a.playing("gta6", x)
	}
	a.run["vodka.exe"] = true
	a.tick("")
	a.put(slot+"v2/0", "saved here after all")
	a.run["vodka.exe"] = false
	a.tick("")
	a.tick("")
	if w := a.sync("gta6", "ok").Warn; w != nil {
		t.Fatal("should have cleared")
	}
}

func TestSecondCopyCanReplaceTheShare(t *testing.T) {
	a, b, _, hub := three(t)
	copyTo := t.TempDir()
	if a.setCopy(hub) == nil || a.setCopy(a.folder) == nil || a.setCopy("/nope/x") == nil {
		t.Fatal("accepted a bad folder")
	}
	a.ok(a.setCopy(copyTo))
	a.put(slot+"v1/0", "one")
	a.sync("gta6", "ok")
	a.ok(a.snapshotNow("gta6", "Keep"))
	a.copied = time.Time{}
	a.tick("")
	if a.state.CopyError != "" || a.state.CopyAt == 0 {
		t.Fatal(a.state.CopyError)
	}
	os.RemoveAll(filepath.Join(hub, "PyroSync")) // the server is gone
	b.ok(b.setHub(copyTo))
	b.sync("gta6", "ok")
	b.has(slot+"v1/0", "one")
	if n, _ := b.pinNames("gta6"); len(n) != 1 {
		t.Fatal(n)
	}
}

const jpg = "\xFF\xD8\xFF\xE0 picture"

func TestCovers(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/storesearch/":
			fmt.Fprintf(w, `{"total":2,"items":[{"type":"app","name":"Diablo® II: Resurrected™","id":7,"tiny_image":"http://%s/tiny"},{"type":"app","name":"Other","id":8,"tiny_image":"http://%s/tiny"}]}`, r.Host, r.Host)
		case r.URL.Path == "/7/library_600x900.jpg", r.URL.Path == "/tiny", r.URL.Path == "/thumb":
			fmt.Fprint(w, jpg)
		case r.URL.Path == "/search/autocomplete/Diablo II":
			if r.Header.Get("Authorization") != "Bearer k" {
				w.WriteHeader(401)
			}
			fmt.Fprint(w, `{"success":true,"data":[{"id":5,"name":"Diablo II"}]}`)
		case r.URL.Path == "/grids/game/5":
			fmt.Fprintf(w, `{"data":[{"url":"https://x/full.png","thumb":"http://%s/thumb"}]}`, r.Host)
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	steamStore, steamCDN, gridDB = s.URL, s.URL, s.URL
	hits, err := searchArt("Diablo II", "k")
	if err != nil || len(hits) != 3 || hits[0].From != "SteamGridDB" || hits[2].URL != s.URL+"/tiny" {
		t.Fatalf("%v %+v", err, hits)
	}
	hub := t.TempDir()
	a := device(t, "A", hub, "d2r")
	a.firstArt()
	p := phoneOn(t, hub)
	if g := p.phone().Games[0]; g.Art == 0 {
		t.Fatal("no cover on the phone")
	}
	if d, err := p.art("d2r"); err != nil || !strings.HasPrefix(d, "data:image/jpeg") {
		t.Fatal(d, err)
	}
	for _, bad := range []string{"http://x/y.jpg", "file:///etc/passwd", "data:text/html;base64,PGI+"} {
		if a.setArt("d2r", bad) == nil {
			t.Fatal("accepted", bad)
		}
	}
	a.ok(a.setArt("d2r", ""))
}

// release makes a signed update zip holding one program for this system.
func release(t *testing.T, key ed25519.PrivateKey, ver string, program []byte, tamper bool) []byte {
	h := sha256.Sum256(program)
	m, _ := json.Marshal(manifest{Version: ver, Files: map[string]updateFile{platform(): {"pyrosync", hex.EncodeToString(h[:]), 1}}})
	u, _ := json.Marshal(signed{string(m), base64.StdEncoding.EncodeToString(ed25519.Sign(key, m))})
	if tamper {
		program = append([]byte("x"), program...)
	}
	f, _ := os.Create(filepath.Join(t.TempDir(), "u.zip"))
	z := zip.NewWriter(f)
	for n, b := range map[string][]byte{"PyroSync/update.json": u, "PyroSync/pyrosync": program, "PyroSync/README.md": []byte("hi")} {
		w, _ := z.Create(n)
		w.Write(b)
	}
	z.Close()
	f.Close()
	b, _ := os.ReadFile(f.Name())
	return b
}

func TestUpdatesMustBeSignedAndNewer(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	_, other, _ := ed25519.GenerateKey(nil)
	was := releaseKey
	releaseKey = base64.StdEncoding.EncodeToString(pub)
	defer func() { releaseKey = was }()
	a, _, _, hub := three(t)
	a.noUpdates = true
	drop := func(name string, b []byte) {
		f := filepath.Join(hub, updatesDir, name)
		os.MkdirAll(filepath.Dir(f), 0o755)
		os.WriteFile(f, b, 0o644)
		old := time.Now().Add(-time.Hour)
		os.Chtimes(f, old, old)
	}
	drop("fake.zip", release(t, other, "9.0.0", []byte("evil"), false))
	drop("old.zip", release(t, key, "1.2.9", []byte("old"), false))
	drop("half.zip", release(t, key, "8.0.0", []byte("half"), false)[:200])
	a.tick("")
	if a.state.Update != "" || !strings.Contains(a.state.UpdateNote, "ignored") {
		t.Fatal(a.state.Update, a.state.UpdateNote)
	}
	drop("PyroSync-new.zip", release(t, key, "99.10.0", []byte("good"), false))
	a.tick("")
	if a.state.Update != "99.10.0" {
		t.Fatal(a.state.Update)
	}
	m, _ := a.waitingUpdate()
	dst := filepath.Join(t.TempDir(), "x")
	a.ok(a.download(m, dst))
	drop("PyroSync-new.zip", release(t, key, "1.10.1", []byte("good"), true)) // program swapped after signing
	m, _ = a.waitingUpdate()
	if m.Version != "1.10.1" || a.download(m, dst) == nil {
		t.Fatal("installed a changed program")
	}
}

func TestAddUpdateZip(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	_, other, _ := ed25519.GenerateKey(nil)
	was := releaseKey
	releaseKey = base64.StdEncoding.EncodeToString(pub)
	defer func() { releaseKey = was }()
	hub := t.TempDir()
	p := phoneOn(t, hub)
	p.noUpdates = true
	h := p.viewerHandler("127.0.0.1:9", "0123456789abcdef")
	send := func(b []byte, k string) (int, string) {
		r := httptest.NewRequest("POST", "/api/upload", strings.NewReader(string(b)))
		r.Host = "127.0.0.1:9"
		r.Header.Set("X-PyroSync", k)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	k := "0123456789abcdef"
	good := release(t, key, "2.0.0", []byte("program"), false)
	for want, b := range map[string][]byte{"signed": release(t, other, "9.0.0", []byte("evil"), false), "changed": release(t, key, "9.0.0", []byte("x"), true),
		"complete": good[:len(good)/2], "isn't a complete": []byte("hello")} {
		if c, s := send(b, k); c != 422 || !strings.Contains(s, want) {
			t.Fatal(want, c, s)
		}
	}
	if c, _ := send(good, "wrong"); c != 403 {
		t.Fatal(c)
	}
	list := func() int { l, _ := os.ReadDir(filepath.Join(hub, updatesDir)); return len(l) }
	if list() != 0 {
		t.Fatal("left something behind")
	}
	if c, s := send(good, k); c != 200 || !strings.Contains(s, "2.0.0") || list() != 1 {
		t.Fatal(c, s)
	}
	if c, s := send(release(t, key, "1.9.9", []byte("older"), false), k); c != 422 || !strings.Contains(s, "already has 2.0.0") {
		t.Fatal(c, s)
	}
	if st := p.phone(); st.Update != "2.0.0" {
		t.Fatal(st.Update, st.Note)
	}
	if l, _ := filepath.Glob(filepath.Join(p.dir, "upload-*")); len(l) != 0 {
		t.Fatal(l)
	}
}

func TestLookupsUseTheGivenServers(t *testing.T) {
	was := web
	defer func() { web = was }()
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	useDNS([]string{"nonsense"})
	if web != was {
		t.Fatal("accepted nonsense")
	}
	useDNS([]string{"127.0.0.1"})
	if web == was {
		t.Fatal("ignored a server")
	}
}

// A real program updates itself from the share and carries on with the same settings.
func TestSelfUpdate(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	pub, key, _ := ed25519.GenerateKey(nil)
	k := base64.StdEncoding.EncodeToString(pub)
	dir := t.TempDir()
	build := func(ver, out string) []byte {
		c := exec.Command("go", "build", "-ldflags", "-X main.version="+ver+" -X main.releaseKey="+k, "-o", out, ".")
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatal(string(b))
		}
		b, _ := os.ReadFile(out)
		return b
	}
	exe := filepath.Join(dir, "pyrosync")
	build("1.3.0", exe)
	next := build("1.3.1", filepath.Join(dir, "next"))
	broken := []byte("#!/bin/sh\necho 1.3.2\nexit 1\n")
	hub, save := t.TempDir(), filepath.Join(dir, "saves")
	os.MkdirAll(save, 0o755)
	os.WriteFile(filepath.Join(save, "Sorc.d2s"), []byte("x"), 0o644)
	port := "47977"
	c := exec.Command(exe, "--background", "--port", port)
	c.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin"}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { c.Process.Kill(); c.Wait() }()
	call := func(name string, q map[string]string) (s State) {
		b, _ := json.Marshal(q)
		r, _ := http.NewRequest("POST", "http://127.0.0.1:"+port+"/api/"+name, strings.NewReader(string(b)))
		r.Header.Set("X-PyroSync", "1")
		if res, err := http.DefaultClient.Do(r); err == nil {
			json.NewDecoder(res.Body).Decode(&s)
			res.Body.Close()
		}
		return
	}
	until := func(what string, ok func(State) bool) State {
		for range 80 {
			if s := call("state", map[string]string{}); ok(s) {
				return s
			}
			time.Sleep(250 * time.Millisecond)
		}
		t.Fatalf("never: %s: %+v", what, call("state", map[string]string{}))
		return State{}
	}
	until("up", func(s State) bool { return s.Version == "1.3.0" })
	call("setup", map[string]string{"device": "Test", "hub": hub})
	call("add", map[string]string{"name": "D2R", "path": save})
	until("synced", func(s State) bool { return len(s.Games) == 1 && s.Games[0].Status == "ok" })
	drop := func(n string, b []byte) {
		os.MkdirAll(filepath.Join(hub, updatesDir), 0o755)
		os.WriteFile(filepath.Join(hub, updatesDir, n), b, 0o644)
	}
	drop("a.zip", release(t, key, "1.3.2", broken, false))
	until("refused the broken one", func(s State) bool { return strings.Contains(s.UpdateNote, "Couldn't update to 1.3.2") })
	os.Remove(filepath.Join(hub, updatesDir, "a.zip"))
	drop("b.zip", release(t, key, "1.3.1", next, false))
	s := until("updated", func(s State) bool { return s.Version == "1.3.1" && len(s.Games) == 1 && s.Games[0].Status == "ok" })
	if s.Device != "Test" {
		t.Fatal(s.Device)
	}
	if c.ProcessState != nil {
		t.Fatal("the process ended, so systemd would have noticed")
	}
}

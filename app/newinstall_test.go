package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fresh(t *testing.T, dir, name, hub string) *dev {
	e, err := newEngine(dir)
	if err != nil {
		t.Fatal(err)
	}
	d := &dev{Engine: e, t: t, run: map[string]bool{}, folder: t.TempDir()}
	e.cfg.Device, e.settle, e.playSettle, e.playEvery = name, 0, 0, 0
	e.running = func() map[string]bool { return d.run }
	if hub != "" {
		d.ok(e.setHub(hub))
	}
	d.tick("")
	return d
}

func TestStartsEmpty(t *testing.T) {
	hub := t.TempDir()
	a, b := fresh(t, t.TempDir(), "A", hub), fresh(t, t.TempDir(), "B", hub)
	if g := a.nowState().Games; g == nil || len(g) != 0 {
		t.Fatal(a.state.Games)
	}
	id, err := a.addGame("diablo 2 resurrected", "x.exe", "*.log, settings.json")
	if a.ok(err); id != "d2r" {
		t.Fatal(id)
	}
	a.ok(a.setFolder(id, a.folder))
	a.put("Ham.d2s", "1")
	a.put("Settings.json", "mine")
	a.put("x.log", "l")
	if g := a.sync("d2r", "ok"); g.Name != "Diablo II: Resurrected" || g.Procs[0] != "D2R.exe" {
		t.Fatalf("%+v", g)
	}
	if s, _, _ := a.snapshots("d2r"); len(s) != 1 || len(s[0].Files) != 1 {
		t.Fatal(s)
	}
	b.tick("")
	if len(b.state.Games) != 1 || b.state.Games[0].ID != "d2r" || b.state.Games[0].Status != "setup" {
		t.Fatalf("%+v", b.state.Games)
	}
	for _, n := range []string{"D2R", "Diablo II: Resurrected"} {
		if _, err := b.addGame(n, "", ""); err == nil {
			t.Fatal("added twice")
		}
	}
	b.ok(b.setFolder("d2r", b.folder))
	b.sync("d2r", "ok")
	b.has("Ham.d2s", "1")

	// GTA VI in a folder that isn't one leaves nothing behind
	if id, err = a.addGame("GTA 6", "", ""); err != nil || id != "gta6" {
		t.Fatal(id, err)
	}
	if a.setFolder(id, t.TempDir()) == nil {
		t.Fatal("took any folder")
	}
	a.dropGame(id)
	if a.tick(""); len(a.state.Games) != 1 {
		t.Fatal(a.state.Games)
	}

	// deleted everywhere, then added again
	a.ok(a.deleteGame("d2r"))
	a.tick("")
	b.tick("")
	if len(a.state.Games)+len(b.state.Games) != 0 {
		t.Fatal(a.state.Games, b.state.Games)
	}
	b.has("Ham.d2s", "1")
	id, err = b.addGame("D2R", "", "")
	b.ok(err)
	b.ok(b.setFolder(id, b.folder))
	b.sync("d2r", "ok")
	if a.tick(""); len(a.state.Games) != 1 || a.cfg.Games["d2r"] != nil {
		t.Fatal(a.state.Games)
	}
}

// Somebody who used 1.8.0 keeps what was set up, even while the server is away.
func TestKeepsOldSetup(t *testing.T) {
	hub, dir, saves := t.TempDir(), t.TempDir(), t.TempDir()
	a := device(t, "A", hub, "d2r")
	a.put("Ham.d2s", "1")
	a.sync("d2r", "ok")
	os.WriteFile(filepath.Join(saves, "Ham.d2s"), []byte("1"), 0o644)
	a.ok(writeJSON(folder{}, filepath.Join(dir, "config.json"), map[string]any{"deviceId": "0011", "device": "Old", "hub": hub, "games": map[string]any{"d2r": map[string]string{"folder": saves}}}))
	e := fresh(t, dir, "Old", "")
	if len(e.state.Games) != 1 || e.state.Games[0].Status != "ok" || e.state.Games[0].Folder != saves {
		t.Fatalf("%+v", e.state.Games)
	}
	os.Rename(hub, hub+"x")
	if e.tick(""); len(e.state.Games) != 1 {
		t.Fatal("lost while the server is away")
	}
	os.Rename(hub+"x", hub)
}

func TestPublishedReleases(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	_, other, _ := ed25519.GenerateKey(nil)
	was, api := releaseKey, githubAPI
	releaseKey = base64.StdEncoding.EncodeToString(pub)
	defer func() { releaseKey, githubAPI = was, api }()
	a := fresh(t, t.TempDir(), "A", t.TempDir())
	var zip []byte
	tag, asked, short := "", 0, false
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/PyroSync.zip":
			asked++
			if short {
				w.Write(zip[:len(zip)/2])
				return
			}
			w.Write(zip)
		case tag == "" || r.URL.Path != "/repos/"+repo+"/releases/latest":
			http.NotFound(w, r)
		default:
			json.NewEncoder(w).Encode(map[string]any{"tag_name": tag, "assets": []asset{{"Source.zip", s.URL + "/no", 1}, {"PyroSync.zip", s.URL + "/PyroSync.zip", int64(len(zip))}}})
		}
	}))
	defer s.Close()
	githubAPI = s.URL
	check := func(want, bad string) {
		t.Helper()
		v, err := a.checkPublished()
		if v != want || (err == nil) != (bad == "") || err != nil && !strings.Contains(err.Error(), bad) {
			t.Fatal(v, err)
		}
	}
	check("", "published yet")
	zip, tag = release(t, key, version, []byte("p"), false), "v"+version
	check("", "")
	if asked != 0 {
		t.Fatal("fetched the same version")
	}
	zip, tag = release(t, other, "9.0.0", []byte("evil"), false), "v9.0.0"
	check("", "signed")
	zip = release(t, key, "9.0.0", []byte("evil"), true)
	check("", "changed")
	zip, short = release(t, key, "9.0.0", []byte("p"), false), true
	check("", "cut off")
	short = false
	check("9.0.0", "")
	asked = 0
	check("", "")
	if m, _ := a.newestUpdate(); asked != 0 || m == nil || m.Version != "9.0.0" {
		t.Fatal(asked, m)
	}
	if left, _ := filepath.Glob(filepath.Join(a.dir, "upload-*")); len(left) != 0 {
		t.Fatal(left)
	}
}

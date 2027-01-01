package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func listen(d *dev) chan string {
	c := make(chan string, 50)
	d.notify = func(title, text string) { c <- title + " | " + text }
	return c
}

func heard(t *testing.T, c chan string, want string) {
	t.Helper()
	select {
	case got := <-c:
		if want == "" || !strings.Contains(got, want) {
			t.Fatalf("heard %q, want %q", got, want)
		}
	case <-time.After(300 * time.Millisecond):
		if want != "" {
			t.Fatal("silence instead of", want)
		}
	}
}

func TestSafeToSwitch(t *testing.T) {
	a, b, _, _ := d2(t)
	a.put("Ham.d2s", "1")
	a.sync("d2r", "ok")
	b.sync("d2r", "ok")
	c := listen(a)
	closed := a.running
	play := func() { a.running = d2rOpen; a.tick("") }
	stop := func() { a.running = closed; a.tick("") }

	play()
	a.put("Ham.d2s", "2")
	stop()
	a.sync("d2r", "ok")
	heard(t, c, "safe to switch | Ham is uploaded")
	heard(t, c, "")
	// opened and closed without playing: nothing to say
	play()
	stop()
	a.sync("d2r", "ok")
	heard(t, c, "")
	// everything already went up while playing
	a.playSettle, a.playEvery = 0, 0
	play()
	a.put("Ham.d2s", "3")
	a.tick("")
	a.tick("")
	heard(t, c, "")
	stop()
	a.sync("d2r", "ok")
	heard(t, c, "safe to switch")
	// a game may still be writing: not yet
	a.settle = time.Hour
	play()
	a.put("Ham.d2s", "4")
	stop()
	a.tick("")
	heard(t, c, "")
	if !a.pace.soon.Load() || !a.due() {
		t.Fatal("should keep an eye on it")
	}
	a.settle = 0
	a.sync("d2r", "ok")
	heard(t, c, "safe to switch")
	// the server is out of reach
	hub := a.hub
	play()
	a.put("Ham.d2s", "5")
	a.hub = folder{t.TempDir()}
	stop()
	heard(t, c, "")
	a.watch["d2r"].left = time.Now().Add(-time.Minute)
	a.tick("")
	heard(t, c, "not uploaded yet | PyroSync can't reach the server")
	a.tick("")
	heard(t, c, "")
	if a.pace.soon.Load() {
		t.Fatal("no need to hurry any more")
	}
	a.hub = hub
	a.sync("d2r", "ok")
	heard(t, c, "safe to switch")
	b.sync("d2r", "ok")
	b.has("Ham.d2s", "5")
	// a doubtful save asks its own question and is not called safe
	a.put("Ham.d2s", rep("x", 9000))
	a.sync("d2r", "ok")
	play()
	a.put("Ham.d2s", "")
	stop()
	a.sync("d2r", "held")
	heard(t, c, "is this save all right")
	heard(t, c, "")
}

func TestDeleteGame(t *testing.T) {
	a, b, c, hub := d2(t)
	p := phoneOn(t, hub)
	A, B := modDev(t, a), modDev(t, b)
	putIn(A, "m/1", "one")
	a.put("Ham.d2s", "1")
	a.sync("d2r", "ok")
	b.sync("d2r", "ok")
	a.mod("ok")
	b.mod("ok")
	all, _, _ := a.snapshots("d2r")
	a.ok(a.pin("d2r", all[0].ID, true))
	id, err := a.addGame("Other", "o.exe", "")
	a.ok(err)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "s"), []byte("s"), 0o644)
	a.ok(a.setFolder(id, dir))
	a.sync(id, "ok")
	b.tick("")

	// an older version doesn't understand it
	a.ok(writeJSON(a.hub, "PyroSync/devices/0000.json", DeviceInfo{ID: "0000", Name: "Old one", Seen: time.Now().Unix(), Version: "1.7.3"}))
	if err := p.deleteGame("d2r"); err == nil || !strings.Contains(err.Error(), "Old one") {
		t.Fatal(err)
	}
	a.ok(p.deleteDevice("0000"))
	// nor while somebody plays it
	b.running = d2rOpen
	b.tick("")
	if err := a.deleteGame("d2r"); err == nil || !strings.Contains(err.Error(), "Laptop") {
		t.Fatal(err)
	}
	b.running = a.running
	b.tick("")

	a.ok(a.deleteGame("d2r"))
	if n := len(a.log); !strings.Contains(a.log[n-1].Text, "deleted from the server") || strings.Contains(a.log[n-1].Text, "no longer") {
		t.Fatal(a.log[n-1].Text)
	}
	a.ok(p.deleteGame(id))
	for _, x := range []string{"d2r", "d2r.mods", id} {
		if _, err := os.Stat(filepath.Join(hub, "PyroSync", "games", x)); err == nil {
			t.Fatal(x, "is still there")
		}
	}
	// b was off with progress of its own; it must not bring the game back
	b.put("Ham.d2s", "newer")
	for range 3 {
		for _, d := range []*dev{a, b, c} {
			d.tick("d2r")
			d.modRun(true)
		}
	}
	if all, _, _ := a.snapshots("d2r"); len(all) != 0 || a.cfg.Games["d2r"] != nil || b.cfg.Games["d2r"] != nil || len(b.cfg.Mods) != 0 {
		t.Fatal("came back", len(all), a.cfg.Games, b.cfg.Games)
	}
	if slices.ContainsFunc(b.games(), func(g Game) bool { return g.ID == id }) || len(p.phone().Games) != 0 {
		t.Fatal("still listed")
	}
	a.has("Ham.d2s", "1")
	b.has("Ham.d2s", "newer")
	if tree(A) != "m/1=one" || tree(B) != "m/1=one" {
		t.Fatal("touched the mods")
	}
	if _, err := os.Stat(filepath.Join(dir, "s")); err != nil {
		t.Fatal(err)
	}
	// a built-in game can be set up again, and that isn't undone by the old marker
	b.ok(b.setFolder("d2r", b.folder))
	b.sync("d2r", "ok")
	b.sync("d2r", "ok")
	e2, err := newEngine(b.dir) // also after a restart
	b.ok(err)
	e2.tick("")
	if e2.cfg.Games["d2r"] == nil {
		t.Fatal("forgot a game that was set up again")
	}
	d := device(t, "New", hub, "d2r")
	d.sync("d2r", "ok")
	d.sync("d2r", "ok")
	d.has("Ham.d2s", "newer")
}

func TestDeleteWaitsForACutOffDownload(t *testing.T) {
	a, b, _, _ := d2(t)
	id, err := a.addGame("Other", "o.exe", "")
	a.ok(err)
	b.tick("")
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "s"), []byte("mine"), 0o644)
	b.ok(b.setFolder(id, dir))
	b.sync(id, "ok")
	g, _ := b.game(id)
	w := b.watch[id]
	bak, err := b.backup(g, b.cfg.Games[id], w)
	b.ok(err)
	os.WriteFile(filepath.Join(dir, "s"), []byte("half"), 0o644)
	b.cfg.Games[id].Applying = bak
	a.ok(a.deleteGame(id))
	b.tick("")
	b.tick("")
	if s, _ := os.ReadFile(filepath.Join(dir, "s")); string(s) != "mine" || b.cfg.Games[id] != nil {
		t.Fatal(string(s), b.cfg.Games[id])
	}
	if all, _, _ := b.snapshots(id); len(all) != 0 {
		t.Fatal("uploaded again")
	}
}

func TestDeleteDevice(t *testing.T) {
	a, b, _, hub := d2(t)
	p := phoneOn(t, hub)
	b.put("Ham.d2s", "1")
	b.sync("d2r", "ok")
	a.sync("d2r", "ok")
	if a.deleteDevice(a.cfg.DeviceID) == nil || a.deleteDevice("../games/d2r") == nil {
		t.Fatal("deleted something else")
	}
	a.ok(p.deleteDevice(b.cfg.DeviceID))
	a.tick("")
	if len(a.state.Devices) != 1 {
		t.Fatal(a.state.Devices)
	}
	if all, _, _ := a.snapshots("d2r"); len(all) != 1 {
		t.Fatal("its saves should stay")
	}
	b.put("Ham.d2s", "2") // it's still in use after all
	b.sync("d2r", "ok")
	b.tick("")
	a.sync("d2r", "ok")
	a.has("Ham.d2s", "2")
	if a.tick(""); len(a.state.Devices) != 2 {
		t.Fatal("should come back by itself")
	}
}

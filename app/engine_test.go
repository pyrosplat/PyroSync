package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

type dev struct {
	*Engine
	t      *testing.T
	folder string
	run    map[string]bool
}

func device(t *testing.T, name, hub, game string) *dev {
	e, err := newEngine(filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	d := &dev{Engine: e, t: t, run: map[string]bool{}}
	e.everyKnown = true
	e.cfg.Device, e.settle, e.playSettle, e.playEvery = name, 0, 0, 0
	e.running = func() map[string]bool { return d.run }
	d.folder = filepath.Join(t.TempDir(), "7952987A", "saves")
	os.MkdirAll(d.folder, 0o755)
	if hub != "" {
		d.ok(e.setHub(hub))
	}
	d.ok(e.setFolder(game, d.folder))
	if hub != "" {
		d.ok(e.hub.MkdirAll(gameDir(game) + "/snapshots")) // as adding it does
	}
	return d
}
func (d *dev) ok(err error) {
	d.t.Helper()
	if err != nil {
		d.t.Fatal(err)
	}
}
func (d *dev) put(p, s string) {
	d.t.Helper()
	f := filepath.Join(d.folder, filepath.FromSlash(p))
	os.MkdirAll(filepath.Dir(f), 0o755)
	d.ok(os.WriteFile(f, []byte(s), 0o644))
	time.Sleep(2 * time.Millisecond)
}
func (d *dev) del(p string) { os.RemoveAll(filepath.Join(d.folder, filepath.FromSlash(p))) }
func (d *dev) has(p, want string) {
	d.t.Helper()
	b, _ := os.ReadFile(filepath.Join(d.folder, filepath.FromSlash(p)))
	if string(b) != want {
		d.t.Fatalf("%s: %s = %q, want %q", d.cfg.Device, p, b, want)
	}
}
func (d *dev) sync(id, want string) GameState {
	d.t.Helper()
	d.tick("")
	for _, g := range d.state.Games {
		if g.ID == id {
			if g.Status != want {
				d.t.Fatalf("%s: status %q (%s), want %q", d.cfg.Device, g.Status, g.Detail, want)
			}
			return g
		}
	}
	d.t.Fatal("no game")
	return GameState{}
}

const slot = "0009000000000001/scid/SARC0000~aa/"

func three(t *testing.T) (a, b, c *dev, hub string) {
	hub = t.TempDir()
	return device(t, "Desktop", hub, "gta6"), device(t, "Laptop", hub, "gta6"), device(t, "Handheld", hub, "gta6"), hub
}

func TestThreeDevicesInTurn(t *testing.T) {
	a, b, c, _ := three(t)
	a.put(slot+"v1/0", "one")
	a.put("0009000000000001/scid/SettingsProfileSettings~1/v1/0", "desktop graphics")
	b.put("0009000000000001/scid/SettingsProfileSettings~1/v1/0", "amd graphics")
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	c.sync("gta6", "ok")
	c.has(slot+"v1/0", "one")
	b.has("0009000000000001/scid/SettingsProfileSettings~1/v1/0", "amd graphics")
	// the handheld saves: a new version folder replaces the old one
	c.put(slot+"v2/0", "two")
	c.put(slot+"v3.new/0", "half")
	c.del(slot + "v1")
	c.sync("gta6", "ok")
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	for _, d := range []*dev{a, b} {
		d.has(slot+"v2/0", "two")
		d.has(slot+"v3.new/0", "")
		if isDir(filepath.Join(d.folder, filepath.FromSlash(slot+"v1"))) {
			t.Fatal("old version folder left behind")
		}
	}
	all, _, _ := a.snapshots("gta6")
	if len(all) != 2 {
		t.Fatalf("%d snapshots, want 2 (nothing should echo back)", len(all))
	}
}

func TestHandCopiedSavesNeedNoQuestion(t *testing.T) {
	a, b, _, _ := three(t)
	a.put(slot+"v1/0", "one")
	b.put(slot+"v1/0", "one")
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	c := device(t, "Late", a.cfg.Hub, "gta6")
	c.put(slot+"v1/0", "one")
	a.put(slot+"v2/0", "two")
	a.sync("gta6", "ok")
	c.sync("gta6", "ok") // still has the first version: safe to update
	c.has(slot+"v2/0", "two")
}

func TestConflictKeepsBoth(t *testing.T) {
	for _, pick := range []string{"local", "other"} {
		a, b, c, _ := three(t)
		a.put(slot+"v1/0", "one")
		a.sync("gta6", "ok")
		b.sync("gta6", "ok")
		c.sync("gta6", "ok")
		a.put(slot+"v1/0", "desktop")
		b.put(slot+"v1/0", "laptop")
		a.sync("gta6", "ok")
		g := b.sync("gta6", "conflict")
		b.has(slot+"v1/0", "laptop")
		if len(g.Choices) != 2 || g.Choices[0].ID != "local" {
			t.Fatalf("%+v", g.Choices)
		}
		want := "laptop"
		if pick == "local" {
			b.ok(b.resolve("gta6", "local"))
		} else {
			want = "desktop"
			b.ok(b.resolve("gta6", g.Choices[1].ID))
		}
		for _, d := range []*dev{b, a, c} {
			d.sync("gta6", "ok")
			d.has(slot+"v1/0", want)
		}
		all, _, _ := a.snapshots("gta6")
		if want := map[string]int{"local": 4, "other": 3}[pick]; len(all) != want || len(heads(all)) != 1 {
			t.Fatalf("%d versions, %d heads", len(all), len(heads(all)))
		}
	}
}

func TestTwoOfflineDevices(t *testing.T) { // both uploaded before the shared folder caught up
	a, b, c, hub := three(t)
	a.put(slot+"v1/0", "one")
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	c.sync("gta6", "ok")
	hub2 := t.TempDir()
	if err := os.CopyFS(hub2, os.DirFS(hub)); err != nil {
		t.Fatal(err)
	}
	b.cfg.Hub, b.hub = hub2, openHub(hub2)
	a.put(slot+"v1/0", "desktop")
	b.put(slot+"v1/0", "laptop")
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	b.cfg.Hub, b.hub = hub, openHub(hub)
	m, _ := filepath.Glob(filepath.Join(hub2, "PyroSync/games/gta6/snapshots/*"+b.cfg.DeviceID+"*"))
	for _, f := range m {
		raw, _ := os.ReadFile(f)
		os.WriteFile(filepath.Join(hub, "PyroSync/games/gta6/snapshots", filepath.Base(f)), raw, 0o644)
	}
	for _, d := range []*dev{a, b, c} {
		if g := d.sync("gta6", "conflict"); len(g.Choices) != 2 {
			t.Fatalf("%+v", g.Choices)
		}
	}
	c.has(slot+"v1/0", "one")
	id := ""
	for _, x := range c.state.Games[0].Choices {
		if x.Device == "Laptop" {
			id = x.ID
		}
	}
	c.ok(c.resolve("gta6", id))
	for _, d := range []*dev{c, a, b} {
		d.sync("gta6", "ok")
		d.has(slot+"v1/0", "laptop")
	}
}

func TestPlayingIsNeverOverwritten(t *testing.T) {
	a, b, _, _ := three(t)
	a.put(slot+"v1/0", "one")
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	b.run["pengvin"] = true
	a.put(slot+"v1/0", "two")
	a.sync("gta6", "ok")
	b.sync("gta6", "behind")
	b.has(slot+"v1/0", "one")
	if b.resolve("gta6", "local") == nil || b.restore("gta6", a.cfg.Games["gta6"].Base) == nil {
		t.Fatal("changed saves while the game runs")
	}
	b.run["pengvin"] = false
	b.sync("gta6", "ok")
	b.has(slot+"v1/0", "two")
	// a handheld that sleeps with the game open still shares its save
	b.run["pengvin"] = true
	b.put(slot+"v1/0", "three")
	b.sync("gta6", "ok")
	a.sync("gta6", "ok")
	a.has(slot+"v1/0", "three")
}

func TestMissingShareAndMissingSaves(t *testing.T) {
	a, b, _, hub := three(t)
	a.put(slot+"v1/0", "one")
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	os.Rename(filepath.Join(hub, "PyroSync"), filepath.Join(hub, "x")) // unmounted: an empty folder
	a.put(slot+"v1/0", "two")
	a.sync("gta6", "offline")
	if isDir(filepath.Join(hub, "PyroSync")) {
		t.Fatal("started a new history in an unmounted folder")
	}
	os.Rename(filepath.Join(hub, "x"), filepath.Join(hub, "PyroSync"))
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	b.del("0009000000000001")
	b.sync("gta6", "conflict")
	a.sync("gta6", "ok")
	a.has(slot+"v1/0", "two")
	b.ok(b.resolve("gta6", b.state.Games[0].Choices[0].ID))
	b.has(slot+"v1/0", "two")
}

func TestRestoreAndCutOffDownload(t *testing.T) {
	a, b, _, _ := three(t)
	a.put(slot+"v1/0", "one")
	a.sync("gta6", "ok")
	first := a.cfg.Games["gta6"].Base
	b.sync("gta6", "ok")
	a.put(slot+"v1/0", "two")
	a.sync("gta6", "ok")
	a.ok(a.restore("gta6", first))
	b.sync("gta6", "ok")
	b.has(slot+"v1/0", "one")
	if len(a.backups("gta6")) != 1 {
		t.Fatal("no backup before going back")
	}
	// power cut half way through a download
	lg := b.cfg.Games["gta6"]
	w := b.watch["gta6"]
	bak, err := b.backup(builtins[0], lg, w)
	b.ok(err)
	lg.Applying = bak
	b.ok(b.save())
	b.put(slot+"v1/0", "torn")
	b.put(slot+"v9/0", "torn")
	b.sync("gta6", "ok")
	b.has(slot+"v1/0", "one")
	b.has(slot+"v9/0", "")
}

func TestDamagedVersionChangesNothing(t *testing.T) {
	a, b, _, hub := three(t)
	a.put(slot+"v1/0", "one")
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	a.put(slot+"v1/0", "two-two-two-two")
	a.sync("gta6", "ok")
	m, _ := filepath.Glob(filepath.Join(hub, "PyroSync/games/gta6/snapshots/000002-*"))
	raw, _ := os.ReadFile(m[0])
	// half a file: still arriving
	os.WriteFile(m[0], raw[:len(raw)/2], 0o644)
	b.sync("gta6", "arriving")
	b.has(slot+"v1/0", "one")
	os.WriteFile(m[0], raw, 0o644)
	b.sync("gta6", "ok")
	b.has(slot+"v1/0", "two-two-two-two")
}

func TestPruneKeepsOneHead(t *testing.T) {
	a, _, _, _ := three(t)
	for i := range 45 {
		a.put(slot+"v1/0", string(rune('A'+i)))
		a.sync("gta6", "ok")
	}
	all, _, _ := a.snapshots("gta6")
	if len(all) != keepNewest || len(heads(all)) != 1 {
		t.Fatalf("%d kept, %d heads", len(all), len(heads(all)))
	}
}

func TestD2RAndCustomGame(t *testing.T) {
	hub := t.TempDir()
	a, b := device(t, "A", hub, "d2r"), device(t, "B", hub, "d2r")
	a.put("Sorc.d2s", "x")
	a.put("Settings.json", "4k")
	b.put("Settings.json", "800p")
	if g := a.sync("d2r", "ok"); g.Label != "Sorc" {
		t.Fatal(g.Label)
	}
	b.sync("d2r", "ok")
	b.has("Sorc.d2s", "x")
	b.has("Settings.json", "800p")
	id, err := a.addGame("Some Game", `C:\x\Game.exe, other`, "")
	a.ok(err)
	b.sync(id, "setup")
	if g, _ := b.game(id); g.Procs[0] != "Game.exe" {
		t.Fatal(g)
	}
	if a.setFolder(id, hub) == nil || a.setFolder(id, "/") == nil {
		t.Fatal("accepted a folder it must refuse")
	}
}

func TestPathsAndDetection(t *testing.T) {
	for _, p := range []string{"../x", "/x", "a/../../x", `a\b`, "c:x", "", "a//b"} {
		if safePath(p) {
			t.Fatal(p)
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	for _, p := range []string{".local/share/PengVIn/saves/7952987A/saves", "alt/7952987A/saves", ".config/PengVIn",
		".local/share/Steam/steamapps/compatdata/123/pfx/drive_c/users/steamuser/Saved Games/Diablo II Resurrected"} {
		os.MkdirAll(filepath.Join(home, p), 0o755)
	}
	os.WriteFile(filepath.Join(home, ".config/PengVIn/config.toml"), []byte("[paths]\nsaves = \"~/alt\" # mine\n"), 0o644)
	if f := detect(builtins[0], ""); len(f) != 2 || f[0].Path != filepath.Join(home, "alt/7952987A/saves") || f[1].Name != "PengVIn" {
		t.Fatalf("%+v", f)
	}
	if f := detect(builtins[1], ""); len(f) != 1 {
		t.Fatalf("%+v", f)
	}
}

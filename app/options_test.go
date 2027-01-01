package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func d2(t *testing.T) (a, b, c *dev, hub string) {
	hub = t.TempDir()
	return device(t, "Desktop", hub, "d2r"), device(t, "Laptop", hub, "d2r"), device(t, "Handheld", hub, "d2r"), hub
}

func TestNamesAndPaths(t *testing.T) {
	for _, x := range []struct {
		rel, pat string
		want     bool
	}{
		{"Settings.json", "settings.JSON", true}, {"mods/x/Settings.json", "Settings.json", true},
		{"Settings.json", "/Settings.json", true}, {"mods/x/Settings.json", "/Settings.json", false},
		{"mods/x/a.d2s", "mods/", true}, {"old/mods/a", "mods/", false}, {"mods/x/a.d2s", "mods/x", true},
		{"mods/x/a.log", "mods/*/*.log", true}, {"mods/xy/a", "mods/x", false}, {"mods", "mods/x", false}, {"a.log", "*.log", true},
	} {
		if matches(x.rel, x.pat) != x.want {
			t.Errorf("%s with %s", x.rel, x.pat)
		}
	}
	got, err := cleanPatterns([]string{" a.ini", "A.INI", `mods\x\b.txt`, "", "./c"})
	if err != nil || !slices.Equal(got, []string{"a.ini", "mods/x/b.txt", "c"}) {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"[", "/", "//"} {
		if _, err := cleanPatterns([]string{bad}); err == nil {
			t.Error("accepted", bad)
		}
	}
}

// The file everyone already shares is left out: each device keeps its own from then on.
func TestLeaveOutOnAGameAlreadySyncing(t *testing.T) {
	a, b, c, _ := d2(t)
	a.put("Ham.d2s", "1")
	a.put("keys.cfg", "desktop")
	for _, d := range []*dev{a, b, c} {
		d.sync("d2r", "ok")
	}
	c.has("keys.cfg", "desktop")
	a.ok(a.setOptions("d2r", []string{"Settings.json", "keys.cfg"}, nil))
	for _, d := range []*dev{a, b} {
		d.sync("d2r", "ok")
	}
	b.put("keys.cfg", "laptop")
	b.sync("d2r", "ok")
	all, _, _ := a.snapshots("d2r")
	if len(all) != 1 {
		t.Fatal("changing the list alone shouldn't upload anything", len(all))
	}
	b.put("Ham.d2s", "2")
	b.sync("d2r", "ok")
	a.sync("d2r", "ok")
	c.put("keys.cfg", "handheld") // it was off all this time and hears about everything at once
	c.sync("d2r", "ok")
	a.has("Ham.d2s", "2")
	c.has("Ham.d2s", "2")
	a.has("keys.cfg", "desktop")
	b.has("keys.cfg", "laptop")
	c.has("keys.cfg", "handheld")
	// going back to the version that still has the file doesn't bring the file back
	a.ok(a.restore("d2r", all[0].ID))
	b.sync("d2r", "ok")
	b.has("Ham.d2s", "1")
	b.has("keys.cfg", "laptop")
	a.has("keys.cfg", "desktop")
}

// A real difference in the saves must still be asked about.
func TestLeaveOutStillAsks(t *testing.T) {
	a, b, _, _ := d2(t)
	a.put("Ham.d2s", "1")
	a.put("keys.cfg", "k")
	a.sync("d2r", "ok")
	b.sync("d2r", "ok")
	b.put("Ham.d2s", "laptop")
	a.put("Ham.d2s", "desktop")
	a.ok(a.setOptions("d2r", []string{"keys.cfg"}, nil))
	a.sync("d2r", "ok")
	b.sync("d2r", "conflict")
	b.has("Ham.d2s", "laptop")
}

func TestLeavingOutSettlesAConflictThatWasOnlyAboutIt(t *testing.T) {
	a, b, _, hub := d2(t)
	p := phoneOn(t, hub)
	a.put("Ham.d2s", "1")
	a.put("keys.cfg", "k")
	a.sync("d2r", "ok")
	b.sync("d2r", "ok")
	a.put("keys.cfg", "desktop")
	b.put("keys.cfg", "laptop")
	a.sync("d2r", "ok")
	b.sync("d2r", "conflict")
	b.sync("d2r", "conflict")
	if g := p.phone().Games[0]; g.Status != "conflict" {
		t.Fatal(g.Status)
	}
	a.ok(p.setOptions("d2r", []string{"keys.cfg"}, nil))
	if g := p.phone().Games[0]; g.Status != "ok" || !slices.Equal(g.Leave, []string{"keys.cfg"}) {
		t.Fatal(g.Status, g.Leave)
	}
	b.sync("d2r", "ok")
	a.sync("d2r", "ok")
	b.has("keys.cfg", "laptop")
	b.put("Ham.d2s", "2")
	b.sync("d2r", "ok")
	a.sync("d2r", "ok")
	a.has("Ham.d2s", "2")
	a.has("keys.cfg", "desktop")
}

// Adding a file back must not delete anybody's copy or ask a question by itself.
func TestSyncAFileAgain(t *testing.T) {
	a, b, c, _ := d2(t)
	a.put("Ham.d2s", "1")
	for i, d := range []*dev{a, b, c} {
		d.put("Settings.json", []string{"da", "db", "dc"}[i])
		d.sync("d2r", "ok")
	}
	first, _, _ := a.snapshots("d2r")
	a.ok(a.setOptions("d2r", nil, nil))
	for _, d := range []*dev{a, b} {
		d.sync("d2r", "ok")
	}
	a.has("Settings.json", "da")
	b.has("Settings.json", "db")
	b.put("Ham.d2s", "2")
	b.sync("d2r", "ok")
	a.sync("d2r", "ok")
	c.sync("d2r", "ok")
	a.has("Settings.json", "db")
	c.has("Settings.json", "db")
	// an old version that never knew about the file leaves it alone
	a.ok(a.restore("d2r", first[0].ID))
	a.has("Ham.d2s", "1")
	a.has("Settings.json", "db")
}

func TestLeaveOutLimits(t *testing.T) {
	a, b, _, hub := d2(t)
	a.put("Ham.d2s", "1")
	a.put("x/log.txt", "l")
	a.sync("d2r", "ok")
	b.sync("d2r", "ok")
	p := phoneOn(t, hub)
	for _, e := range []*Engine{a.Engine, p} {
		if err := e.setOptions("d2r", []string{"*"}, nil); err == nil || !strings.Contains(err.Error(), "every file") {
			t.Fatal(err)
		}
	}
	v, err := p.leaveView("d2r", "", []string{"x/", "nope"}, "LOG")
	if err != nil || v.Total != 2 || v.Out != 1 || v.Match != 1 || v.From != "Desktop" || v.Hits["x/"] != 1 || v.Hits["nope"] != 0 || v.Files[0].Path != "x/log.txt" {
		t.Fatalf("%+v %v", v, err)
	}
	if v, err = a.leaveView("", a.folder, []string{"*.txt"}, ""); err != nil || v.Total != 2 || v.Out != 1 {
		t.Fatalf("%+v %v", v, err)
	}
	// half-made GTA saves can't be turned back on
	a.ok(a.setOptions("gta6", nil, nil))
	if g, _ := a.game("gta6"); !slices.Equal(g.Exclude, []string{"*.new", "*.gone"}) || len(g.Leave) != 0 {
		t.Fatal(g.Exclude, g.Leave)
	}
	// a device still on 1.4 would delete the file
	a.ok(writeJSON(a.hub, "PyroSync/devices/0000.json", DeviceInfo{ID: "0000", Name: "Old one", Seen: time.Now().Unix(), Version: "1.4.0"}))
	if err := a.setOptions("d2r", []string{"q"}, nil); err == nil || !strings.Contains(err.Error(), "Old one") {
		t.Fatal(err)
	}
	a.ok(writeJSON(a.hub, "PyroSync/devices/0000.json", DeviceInfo{ID: "0000", Name: "Old one", Seen: time.Now().Unix() - 40*86400, Version: "1.4.0"}))
	a.ok(a.setOptions("d2r", []string{"q"}, nil))
}

func TestAddedGameOptions(t *testing.T) {
	a, b, _, _ := d2(t)
	id, err := a.addGame("Other", "Other.exe", "keys.ini\nmods\\log.txt")
	a.ok(err)
	dir := t.TempDir()
	a.ok(a.setFolder(id, dir))
	a.ok(a.setOptions(id, []string{"keys.ini"}, []string{`C:\x\New.exe`}))
	b.tick("")
	g, err := b.game(id)
	b.ok(err)
	if !slices.Equal(g.Procs, []string{"New.exe"}) || !slices.Equal(g.Exclude, []string{"keys.ini"}) || !slices.Equal(g.Original, []string{"keys.ini", "mods/log.txt"}) {
		t.Fatalf("%+v", g)
	}
	b.hub = folder{t.TempDir()} // out of reach: carry on with what was known
	if g, _ = b.game(id); !slices.Equal(g.Exclude, []string{"keys.ini"}) {
		t.Fatal(g.Exclude)
	}
}

package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// story makes a save whose header adds up, like the game does.
func story(name, title, data string) *saveSlot {
	s := &saveSlot{name: name, data: []byte(data), head: make([]byte, headSize), mod: time.Now().Add(-time.Hour)}
	binary.LittleEndian.PutUint32(s.head[4:], uint32(len(data)))
	for i, c := range title {
		binary.LittleEndian.PutUint16(s.head[0x24+2*i:], uint16(c))
	}
	for v := uint32(0); !s.sumsUp(); v++ { // find the checksum the same way it is checked
		var x uint32
		for _, c := range s.data {
			x += uint32(int32(int8(c)))
			x += x << 10
			x ^= x >> 6
		}
		x += x << 3
		x ^= x >> 11
		x += x << 15
		binary.LittleEndian.PutUint32(s.head[8:], x)
		if v > 0 {
			panic("checksum")
		}
	}
	return s
}

func (d *dev) saves() string {
	return filepath.Join(d.folder, filepath.FromSlash(usualSub))
}

func (d *dev) putSave(s *saveSlot) {
	d.t.Helper()
	d.ok(putVersion(filepath.Join(d.saves(), s.name+"~"+slotHash(s.name)), s, nil, false))
}

// cnf makes a device that plays in CNF.
func cnf(t *testing.T, name, hub string, saves ...*saveSlot) (d *dev, real string) {
	d = device(t, name, hub, "gta6")
	game := filepath.Join(t.TempDir(), "cnf", "GameSave")
	real = filepath.Join(game, "000900002C4E0001", cnfScid)
	os.MkdirAll(real, 0o755)
	for _, s := range saves {
		d.ok(putVersion(filepath.Join(real, slotHash(s.name)), s, nil, true))
	}
	d.ok(d.setFolder("gta6", filepath.Dir(game)))
	if lg := d.cfg.Games["gta6"]; lg.Format != "cnf" || lg.Folder != game {
		t.Fatalf("%+v", lg)
	}
	return
}

func holds(t *testing.T, root string, isCNF bool, want ...*saveSlot) {
	t.Helper()
	have, err := readSlots(root, isCNF, true)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for name := range have {
		if isStory(name) {
			n++
		}
	}
	if n != len(want) {
		t.Fatalf("%d saves, want %d", n, len(want))
	}
	for _, w := range want {
		if h := have[w.name]; h == nil || !h.same(w) {
			t.Fatalf("%s isn't the one expected", w.name)
		}
	}
}

func TestCNFFormat(t *testing.T) {
	// Names and manifests as the launchers write them.
	if h := slotHash("SARC0015"); h != "f3ad35e1a05a7da0" {
		t.Fatal(h)
	}
	usual := "\x08\x00\x00\x00SARC0015\x08\x00\x00\x00SARC0015\x0e\x00\x00\x00Save Game Data\x10\x00\x00\x00Save Game Header"
	theirs := "\x08\x00\x00\x00SARC0015\x08\x00\x00\x00SARC0015\x02\x00\x00\x00\x10\x00\x00\x00Save Game Header\x0e\x00\x00\x00Save Game Data"
	if string(slotManifest("SARC0015", false)) != usual || string(slotManifest("SARC0015", true)) != theirs {
		t.Fatal("manifest")
	}
	for i := range theirs { // cut short anywhere, it must not pass
		if _, f, ok := readManifest([]byte(theirs[:i]), true); ok && len(f) == 2 {
			t.Fatal(i)
		}
	}
}

func TestCNFBothWays(t *testing.T) {
	hub := t.TempDir()
	a := device(t, "Handheld", hub, "gta6")
	one, auto := story("SARC0000", "One", "first save"), story("SARC0015", "(Autosave)", "autosave")
	player, settings := story("Player", "", "player a"), story("SettingsProfileSettings", "", "low")
	for _, s := range []*saveSlot{one, auto, player, settings} {
		a.putSave(s)
	}
	a.sync("gta6", "ok")

	mine, high := story("Player", "", "player c"), story("SettingsProfileSettings", "", "ultra")
	c, real := cnf(t, "Desktop", hub, mine, high)
	c.sync("gta6", "conflict") // only a player file there: nothing is replaced without asking
	c.ok(c.resolve("gta6", a.cfg.Games["gta6"].Base))
	g := c.sync("gta6", "ok")
	if g.Format != "CNF 2.0" {
		t.Fatal(g.Format)
	}
	holds(t, real, true, one, auto)
	left := func(s *saveSlot) {
		t.Helper()
		if v, err := readVersion(filepath.Join(real, slotHash(s.name)), 1, true); err != nil || v == nil || !v.same(s) {
			t.Fatal(s.name, "changed in CNF")
		}
	}
	left(mine)
	left(high)

	// Played in CNF: only that slot gets a new version, and the other launcher gets it in its own format.
	auto2 := story("SARC0015", "(Autosave) Two", "autosave, later on")
	was, _ := readVersion(filepath.Join(real, slotHash(auto.name)), 1, true)
	auto2.mod = time.Now().Add(-time.Minute)
	c.ok(putVersion(filepath.Join(real, slotHash(auto.name)), auto2, was, true))
	if g := c.sync("gta6", "ok"); g.Label != "(Autosave) Two" {
		t.Fatal(g.Label)
	}
	a.sync("gta6", "ok")
	holds(t, a.saves(), false, one, auto2)
	if s, _ := readSlots(a.saves(), false, false); !s["Player"].same(player) || !s["SettingsProfileSettings"].same(settings) {
		t.Fatal("player or settings changed")
	}

	// And back, with a new slot and a deleted one.
	two := story("SARC0001", "Two", "another slot")
	a.putSave(two)
	os.RemoveAll(filepath.Join(a.saves(), "SARC0000~"+slotHash("SARC0000")))
	a.sync("gta6", "ok")
	c.sync("gta6", "ok")
	holds(t, real, true, two, auto2)
	left(mine)
	left(high)
	for range 3 {
		c.sync("gta6", "ok")
		a.sync("gta6", "ok")
	}
	if all, _, _ := a.snapshots("gta6"); len(all) != 4 {
		t.Fatalf("%d versions, want 4 (with the side put away): converting must not look like playing", len(all))
	}
	// An older version comes back in both formats.
	c.ok(c.restore("gta6", firstOf(c)))
	holds(t, real, true, one, auto)
	a.sync("gta6", "ok")
	holds(t, a.saves(), false, one, auto)
}

func firstOf(d *dev) string {
	all, _, _ := d.snapshots("gta6")
	return all[0].ID
}

func TestCNFCutOff(t *testing.T) {
	hub := t.TempDir()
	a := device(t, "Handheld", hub, "gta6")
	old := story("SARC0000", "Old", "old")
	a.putSave(old)
	a.sync("gta6", "ok")
	c, real := cnf(t, "Desktop", hub)
	c.sync("gta6", "ok")
	new, more := story("SARC0000", "New", "new"), story("SARC0001", "More", "more")
	a.putSave(new)
	a.putSave(more)
	a.sync("gta6", "ok")

	// The power went out after the converted copy was written, before CNF's folder was.
	g, _ := c.game("gta6")
	all, _, _ := c.snapshots("gta6")
	c.ok(mirror(all[len(all)-1], c.converted("gta6"), g))
	c.ok(os.WriteFile(c.unwritten("gta6"), nil, 0o644))
	c.run["cnf.exe"] = true
	c.sync("gta6", "error")
	holds(t, real, true, old)
	c.run = map[string]bool{}
	c.sync("gta6", "ok")
	holds(t, real, true, new, more)
	if all, _, _ := a.snapshots("gta6"); len(all) != 2 {
		t.Fatalf("%d versions", len(all))
	}
}

func TestCNFHalfWrittenAndDamaged(t *testing.T) {
	hub := t.TempDir()
	good := story("SARC0000", "Good", "good")
	c, real := cnf(t, "Desktop", hub, good)
	c.sync("gta6", "ok")
	slot := filepath.Join(real, slotHash("SARC0000"))
	next := story("SARC0000", "Next", "next")
	os.MkdirAll(vDir(slot, 2), 0o755) // no manifest yet
	os.WriteFile(filepath.Join(vDir(slot, 2), "0"), next.head, 0o644)
	c.sync("gta6", "ok")
	holds(t, filepath.Join(c.converted("gta6"), filepath.FromSlash(usualSub)), false, good)

	os.WriteFile(filepath.Join(vDir(slot, 2), "1"), []byte("nex"), 0o644)
	os.WriteFile(filepath.Join(vDir(slot, 2), "manifest"), slotManifest("SARC0000", true), 0o644)
	c.sync("gta6", "settling") // just written: wait
	old := time.Now().Add(-time.Hour)
	for _, f := range []string{"0", "1"} {
		os.Chtimes(filepath.Join(vDir(slot, 2), f), old, old)
	}
	if g := c.sync("gta6", "error"); !strings.Contains(g.Detail, "slot 0000") {
		t.Fatal(g.Detail)
	}
	if all, _, _ := c.snapshots("gta6"); len(all) != 1 {
		t.Fatal("uploaded a damaged save")
	}
	next.mod = time.Now().Add(-time.Minute)
	c.ok(putVersion(slot, next, nil, true))
	c.sync("gta6", "ok")
}

func TestCNFWaitsWhilePlaying(t *testing.T) {
	hub := t.TempDir()
	a := device(t, "Handheld", hub, "gta6")
	one := story("SARC0000", "One", "one")
	a.putSave(one)
	a.sync("gta6", "ok")
	c, real := cnf(t, "Desktop", hub)
	c.sync("gta6", "ok")
	c.run["cnf.exe"] = true
	two := story("SARC0000", "Two", "two")
	a.putSave(two)
	a.sync("gta6", "ok")
	c.sync("gta6", "behind")
	holds(t, real, true, one)
	c.run = map[string]bool{}
	c.sync("gta6", "ok")
	holds(t, real, true, two)
}

func TestCNFFolders(t *testing.T) {
	d := device(t, "Desktop", t.TempDir(), "gta6")
	usual := d.folder
	empty := filepath.Join(t.TempDir(), "cnf", "GameSave")
	os.MkdirAll(empty, 0o755)
	if err := d.setFolder("gta6", empty); err == nil || !strings.Contains(err.Error(), "CNF") {
		t.Fatal(err)
	}
	// Saves copied in by hand in the other format don't count, and stay.
	stray := filepath.Join(empty, filepath.FromSlash(usualSub), "SARC0000~"+slotHash("SARC0000"))
	d.ok(putVersion(stray, story("SARC0000", "Stray", "x"), nil, false))
	if d.setFolder("gta6", empty) == nil {
		t.Fatal("took the wrong format")
	}
	real := filepath.Join(empty, "000900002C4E0001", cnfScid)
	d.ok(putVersion(filepath.Join(real, slotHash("SARC0001")), story("SARC0001", "Mine", "y"), nil, true))
	d.ok(d.setFolder("gta6", real)) // anything inside GameSave will do
	d.sync("gta6", "ok")
	if !isDir(stray) || d.cfg.Games["gta6"].Folder != empty {
		t.Fatal(d.cfg.Games["gta6"].Folder)
	}
	d.ok(d.setFolder("gta6", usual)) // back to a launcher with the usual format
	if lg := d.cfg.Games["gta6"]; lg.Format != "" || isDir(d.converted("gta6")) {
		t.Fatalf("%+v", lg)
	}
	if b, _ := os.ReadFile(filepath.Join(real, slotHash("SARC0001"), "v1", "1")); !bytes.Equal(b, []byte("y")) {
		t.Fatal("touched CNF's saves")
	}
}

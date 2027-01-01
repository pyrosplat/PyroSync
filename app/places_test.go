package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// runners makes one PC with four launchers, one of them with its own save format.
type runner struct {
	d     *dev
	name  string
	saves string
	cnf   bool
}

func (r runner) write(s *saveSlot) {
	r.d.t.Helper()
	name := s.name + "~" + slotHash(s.name)
	if r.cnf {
		name = slotHash(s.name)
	}
	slots, err := readSlots(r.saves, r.cnf, false)
	r.d.ok(err)
	s.mod = time.Now()
	r.d.ok(putVersion(filepath.Join(r.saves, name), s, slots[s.name], r.cnf))
	time.Sleep(3 * time.Millisecond)
}

func (r runner) holds(want ...*saveSlot) { r.d.t.Helper(); holds(r.d.t, r.saves, r.cnf, want...) }

func runners(t *testing.T, hub string) (*dev, []runner) {
	d := device(t, "Desktop", hub, "gta6")
	home := t.TempDir()
	var out []runner
	for i, n := range []string{"larp-more-better", "darner", "vodka"} {
		p := filepath.Join(home, n, "data")
		os.MkdirAll(filepath.Join(p, gtaTitle), 0o755)
		if i == 0 {
			d.ok(d.setFolder("gta6", p))
		} else {
			d.ok(d.placeFolder("gta6", "", p, true))
		}
		out = append(out, runner{d, n, filepath.Join(p, gtaTitle, "saves", filepath.FromSlash(usualSub)), false})
	}
	game := filepath.Join(home, "cnf", "GameSave")
	real := filepath.Join(game, "000900002C4E0001", cnfScid)
	os.MkdirAll(real, 0o755)
	d.ok(d.placeFolder("gta6", "", game, true))
	return d, append(out, runner{d, "cnf", real, true})
}

func TestEveryLauncherGetsEverySave(t *testing.T) {
	hub := t.TempDir()
	d, all := runners(t, hub)
	h := device(t, "Handheld", hub, "gta6")
	hr := runner{h, "handheld", h.saves(), false}
	one := story("SARC0000", "One", "the first save")
	all[0].write(one)
	g := d.sync("gta6", "ok")
	names := []string{}
	for _, f := range g.Folders {
		names = append(names, f.Name)
	}
	if strings.Join(names, ",") != "Larp More Better,Darner,VODKA,CNF 2.0" {
		t.Fatal(names)
	}
	for _, r := range all {
		r.holds(one)
	}
	h.sync("gta6", "ok")
	hr.holds(one)
	// Play in each of them in turn: everybody else gets it, in one look.
	for i, r := range append(slices.Clone(all), hr) {
		s := story("SARC0015", "Auto", "autosave from "+r.name)
		r.write(s)
		r.d.sync("gta6", "ok")
		d.sync("gta6", "ok")
		h.sync("gta6", "ok")
		for _, x := range append(slices.Clone(all), hr) {
			x.holds(one, s)
		}
		if snaps, _, _ := d.snapshots("gta6"); len(snaps) != i+2 {
			t.Fatalf("after %s: %d versions, want %d", r.name, len(snaps), i+2)
		}
	}
	for range 3 {
		d.sync("gta6", "ok")
		h.sync("gta6", "ok")
	}
	if snaps, _, _ := d.snapshots("gta6"); len(snaps) != 6 {
		t.Fatalf("%d versions: the folders keep passing saves around", len(snaps))
	}
	// Going back to an older version reaches all of them too.
	d.ok(d.restore("gta6", firstOf(d)))
	d.sync("gta6", "ok")
	for _, r := range all {
		r.holds(one)
	}
}

func TestOtherFoldersWaitWhilePlaying(t *testing.T) {
	hub := t.TempDir()
	d, all := runners(t, hub)
	one, two := story("SARC0000", "One", "one"), story("SARC0000", "Two", "two")
	all[1].write(one)
	d.sync("gta6", "ok")
	d.run["darner.exe"] = true
	all[1].write(two)
	g := d.sync("gta6", "ok")
	if !g.Running || g.Label != "Two" {
		t.Fatalf("%+v", g)
	}
	for i, f := range g.Folders {
		want := "after"
		if i == 1 {
			want = "ok"
		}
		if f.Status != want {
			t.Fatalf("%s: %s, want %s", f.Name, f.Status, want)
		}
	}
	all[0].holds(one)
	all[3].holds(one)
	d.run = map[string]bool{}
	d.sync("gta6", "ok")
	for _, r := range all {
		r.holds(two)
	}
	started := 0
	for _, l := range d.log {
		if l.Text == "started playing" {
			started++
		}
	}
	if started != 1 || len(d.stats.Sessions) != 1 {
		t.Fatalf("started %d times, %d sessions", started, len(d.stats.Sessions))
	}
}

func TestFoldersPlayedSeparately(t *testing.T) {
	for _, pick := range []string{"darner", "cnf", "handheld"} {
		hub := t.TempDir()
		d, all := runners(t, hub)
		h := device(t, "Handheld", hub, "gta6")
		hr := runner{h, "handheld", h.saves(), false}
		base := story("SARC0000", "Base", "base")
		all[0].write(base)
		d.sync("gta6", "ok")
		h.sync("gta6", "ok")
		sides := map[string]*saveSlot{"darner": story("SARC0000", "D", "darner side"), "cnf": story("SARC0000", "C", "cnf side"), "handheld": story("SARC0000", "H", "handheld side")}
		hr.write(sides["handheld"])
		h.sync("gta6", "ok")
		all[1].write(sides["darner"])
		all[3].write(sides["cnf"])
		g := d.sync("gta6", "conflict")
		if len(g.Choices) != 3 {
			t.Fatalf("%+v", g.Choices)
		}
		if p := d.phoneGame(mustGame(d, "gta6"), d.devices()); len(p.Choices) != 3 {
			t.Fatalf("phone: %+v", p.Choices)
		}
		all[0].holds(sides["handheld"]) // it wasn't played, so it just follows
		id := ""
		for _, c := range g.Choices {
			if pick == "darner" && c.Via == "Darner" || pick == "cnf" && c.Via == "CNF 2.0" || pick == "handheld" && !c.local() {
				id = c.ID
			}
		}
		d.ok(d.resolve("gta6", id))
		d.sync("gta6", "ok")
		h.sync("gta6", "ok")
		for _, r := range append(slices.Clone(all), hr) {
			r.holds(sides[pick])
		}
		// Nothing is lost: each side can be found in the history.
		snaps, _, _ := d.snapshots("gta6")
		for n, s := range sides {
			if !slices.ContainsFunc(snaps, func(x *Snapshot) bool {
				return slices.ContainsFunc(x.Files, func(f FileInfo) bool { return f.Size == int64(len(s.data)) })
			}) {
				t.Fatalf("picked %s: the %s side is gone", pick, n)
			}
		}
		if left := waiting(snaps); pick != "handheld" && len(left) != 0 {
			t.Fatalf("picked %s: %d sides still waiting", pick, len(left))
		}
	}
}

func mustGame(d *dev, id string) Game {
	g, err := d.game(id)
	d.ok(err)
	return g
}

func TestPhoneSettlesAllFolders(t *testing.T) {
	hub := t.TempDir()
	d, all := runners(t, hub)
	base := story("SARC0000", "Base", "base")
	all[0].write(base)
	d.sync("gta6", "ok")
	a, b := story("SARC0000", "A", "side a"), story("SARC0000", "B", "side number b")
	all[1].write(a)
	all[2].write(b)
	d.sync("gta6", "conflict") // the first one uploads, the second asks
	p, err := newEngine(t.TempDir())
	d.ok(err)
	p.everyKnown, p.noUpdates = true, true
	d.ok(p.setHub(hub))
	st := p.phone()
	var id string
	for _, c := range st.Games[0].Choices {
		if strings.HasSuffix(c.Device, "VODKA") {
			id = c.ID
		}
	}
	d.ok(p.promote("gta6", id, "kept"))
	d.sync("gta6", "ok")
	for _, r := range all {
		r.holds(b)
	}
}

func TestChangingFolders(t *testing.T) {
	hub := t.TempDir()
	d, all := runners(t, hub)
	one := story("SARC0000", "One", "one")
	all[2].write(one)
	d.sync("gta6", "ok")
	// The same place twice, also by another path, would only make work.
	link := filepath.Join(t.TempDir(), gtaTitle)
	if os.Symlink(filepath.Dir(filepath.Dir(filepath.Dir(all[1].saves))), link) == nil {
		for _, p := range []string{link, filepath.Dir(all[1].saves), all[3].saves} {
			if err := d.placeFolder("gta6", "", p, true); err == nil || !strings.Contains(err.Error(), "already") {
				t.Fatal(p, err)
			}
		}
	}
	// Without the first one the others go on, also after a restart.
	d.ok(d.dropFolder("gta6", ""))
	all[0].holds(one) // its saves stay
	again, err := newEngine(d.dir)
	d.ok(err)
	again.everyKnown, again.settle, again.playSettle, again.playEvery, again.running = true, 0, 0, 0, d.running
	d.Engine = again
	if g := d.sync("gta6", "ok"); len(g.Folders) != 3 || g.Folders[0].Name != "Darner" {
		t.Fatalf("%+v", g.Folders)
	}
	two := story("SARC0000", "Two", "two")
	all[3].write(two)
	d.sync("gta6", "ok")
	all[1].holds(two)
	all[2].holds(two)
	all[0].holds(one)
	// A launcher that was uninstalled: nothing is passed on, and removing its folder settles it.
	os.RemoveAll(filepath.Dir(filepath.Dir(all[2].saves)))
	if g := d.sync("gta6", "conflict"); g.Detail != "gone" {
		t.Fatalf("%+v", g)
	}
	three := story("SARC0000", "Three", "three")
	all[1].write(three)
	d.sync("gta6", "conflict")
	all[3].holds(three)
	d.ok(d.dropFolder("gta6", d.state.Games[0].Folders[1].Key))
	d.sync("gta6", "ok")
	d.ok(d.setFolder("gta6", ""))
	if d.sync("gta6", "setup"); len(d.allFolders()) != 0 {
		t.Fatal("still there")
	}
}

func TestHeldInOneOfSeveral(t *testing.T) {
	hub := t.TempDir()
	d, all := runners(t, hub)
	big := story("SARC0000", "Big", strings.Repeat("save", 4000))
	all[0].write(big)
	d.sync("gta6", "ok")
	small := story("SARC0000", "Small", "oops")
	all[3].holds(big)
	all[1].write(small) // launchers keep the version before, so it takes two to lose the big one
	all[1].write(story("SARC0000", "Small", "oops!"))
	d.sync("gta6", "held")
	all[2].holds(big)
	d.ok(d.answerHeld("gta6", false))
	d.sync("gta6", "ok")
	all[1].holds(big)
	all[2].write(story("SARC0000", "Small", "oops!"))
	all[2].write(small)
	d.sync("gta6", "held")
	d.ok(d.answerHeld("gta6", true))
	d.sync("gta6", "ok")
	for _, r := range all {
		r.holds(small)
	}
}

func TestAnyGameCanHaveMoreFolders(t *testing.T) {
	hub := t.TempDir()
	d := device(t, "Desktop", hub, "gta6")
	a, b := t.TempDir(), t.TempDir()
	id, err := d.addGame("Some Game", "game.exe", "")
	d.ok(err)
	d.ok(d.setFolder(id, a))
	d.ok(d.placeFolder(id, "", b, true))
	os.WriteFile(filepath.Join(b, "slot1.sav"), []byte("hello"), 0o644)
	d.sync(id, "ok")
	if x, _ := os.ReadFile(filepath.Join(a, "slot1.sav")); string(x) != "hello" {
		t.Fatal("not copied")
	}
	// More programs can be added to a known game, and the known ones always count.
	d.ok(d.setOptions("gta6", []string{"SettingsProfileSettings*"}, []string{"MyRunner.exe"}))
	g := mustGame(d, "gta6")
	if !d.isRunning(g, map[string]bool{"myrunner.exe": true}) || !d.isRunning(g, map[string]bool{"darner.exe": true}) {
		t.Fatal(g.Procs)
	}
}

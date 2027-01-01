package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func rep(s string, n int) string { return strings.Repeat(s, n) }

func TestDamagedSavesAreHeld(t *testing.T) {
	for name, spoil := range map[string]func(d *dev){
		"s is blank": func(d *dev) { d.put("Ham.d2s", "") },
		"blank ":     func(d *dev) { d.put("Ham.d2s", rep("\x00", 9000)) },
		"shrank":     func(d *dev) { d.put("Ham.d2s", "tiny") },
		"3 of 5 ":    func(d *dev) { d.del("a"); d.del("b"); d.del("c") },
	} {
		a, b, _, _ := d2(t)
		a.put("Ham.d2s", rep("x", 9000))
		for _, f := range []string{"a", "b", "c", "e"} {
			a.put(f, f)
		}
		a.sync("d2r", "ok")
		b.sync("d2r", "ok")
		told := 0
		a.notify = func(string, string) { told++ }
		spoil(a)
		g := a.sync("d2r", "held")
		if !strings.Contains(g.Detail, name) {
			t.Fatalf("%q doesn't say %q", g.Detail, name)
		}
		a.tick("d2r") // Sync now doesn't get past it
		a.sync("d2r", "held")
		b.sync("d2r", "ok")
		b.has("Ham.d2s", rep("x", 9000))
		if all, _, _ := a.snapshots("d2r"); len(all) != 1 {
			t.Fatal("uploaded anyway")
		}
		a.ok(a.answerHeld("d2r", false))
		a.sync("d2r", "ok")
		a.has("Ham.d2s", rep("x", 9000))
		a.has("a", "a")
		if len(a.backups("d2r")) != 1 {
			t.Fatal("the doubtful save should be in the backups")
		}
		spoil(a)
		a.sync("d2r", "held")
		a.ok(a.answerHeld("d2r", true))
		a.sync("d2r", "ok")
		b.sync("d2r", "ok")
		if all, _, _ := b.snapshots("d2r"); len(all) != 2 {
			t.Fatal("not uploaded after saying it's fine")
		}
	}
}

func TestOrdinaryChangesAreNotHeld(t *testing.T) {
	a, _, _, _ := three(t)
	a.put(slot+"v1/0", rep("a", 9000))
	a.put(slot+"v1/1", rep("b", 9000))
	a.put(slot+"v1/2", rep("c", 9000))
	a.sync("gta6", "ok")
	a.del(slot + "v1") // the game replaces its version folder on every save
	a.put(slot+"v2/0", rep("d", 8000))
	a.put(slot+"v2/1", rep("e", 9000))
	a.put(slot+"v2/2", rep("f", 9000))
	a.sync("gta6", "ok")
	a.put(slot+"v2/0", rep("d", 90000))
	a.sync("gta6", "ok")
}

func TestHeldAnsweredOnThePhone(t *testing.T) {
	for _, keep := range []bool{true, false} {
		a, b, _, hub := d2(t)
		p := phoneOn(t, hub)
		a.put("Ham.d2s", rep("x", 9000))
		a.sync("d2r", "ok")
		b.sync("d2r", "ok")
		a.put("Ham.d2s", "tiny")
		a.sync("d2r", "held")
		if p.answerFrom("d2r", b.cfg.DeviceID, true) == nil {
			t.Fatal("answered for a device that didn't ask")
		}
		al, _ := p.alerts()
		if !slices.ContainsFunc(al, func(x Alert) bool { return strings.HasPrefix(x.Key, "held:d2r:Desktop") }) {
			t.Fatal(al)
		}
		a.ok(p.answerFrom("d2r", a.cfg.DeviceID, keep))
		a.tick("")
		a.sync("d2r", "ok")
		b.sync("d2r", "ok")
		want := map[bool]string{true: "tiny", false: rep("x", 9000)}[keep]
		a.has("Ham.d2s", want)
		b.has("Ham.d2s", want)
	}
	// an answer about an older state doesn't count for a new one
	a, _, _, hub := d2(t)
	p := phoneOn(t, hub)
	a.put("Ham.d2s", rep("x", 9000))
	a.sync("d2r", "ok")
	a.put("Ham.d2s", "tiny")
	a.sync("d2r", "held")
	a.ok(p.answerFrom("d2r", a.cfg.DeviceID, true))
	a.put("Ham.d2s", "")
	a.sync("d2r", "held")
	// and the check can be turned off for a game
	a.ok(p.setCheck("d2r", false))
	if g, _ := a.game("d2r"); !slices.Contains(g.Exclude, "Settings.json") {
		t.Fatal(g.Exclude)
	}
	a.sync("d2r", "ok")
}

func TestCompareAndBringBackSome(t *testing.T) {
	for _, from := range []string{"pc", "phone"} {
		a, b, _, hub := d2(t)
		who := a.Engine
		if from == "phone" {
			who = phoneOn(t, hub)
		}
		a.put("Ham.d2s", "ham1")
		a.put("Sorc.d2s", "sorc1")
		a.put("slot, 1/v1/0", "one")
		a.put("Settings.json", "mine")
		a.sync("d2r", "ok")
		first, _, _ := a.snapshots("d2r")
		a.put("Ham.d2s", "ham22")
		a.put("Sorc.d2s", "sorc2")
		a.put("New.d2s", "n")
		a.del("slot, 1/v1")
		a.put("slot, 1/v2/0", "two")
		a.sync("d2r", "ok")
		b.sync("d2r", "ok")
		v, err := who.compare("d2r", first[0].ID, "")
		a.ok(err)
		got := []string{}
		for _, r := range v.Rows {
			got = append(got, r.Path+":"+r.Kind)
		}
		if want := []string{"Ham.d2s:changed", "New.d2s:new", "Sorc.d2s:changed", "slot, 1/v1/0:old", "slot, 1/v2/0:new"}; !slices.Equal(got, want) || !v.Pick || v.Same != 0 {
			t.Fatal(got, v)
		}
		if who.restoreSome("d2r", first[0].ID, []string{"New.d2s"}, nil) == nil {
			t.Fatal("brought back a file that version doesn't have")
		}
		if who.restoreSome("d2r", first[0].ID, nil, []string{"slot, 1/v2"}) == nil {
			t.Fatal("only deletes a newer folder")
		}
		a.ok(who.restoreSome("d2r", first[0].ID, []string{"Sorc.d2s"}, nil))
		a.sync("d2r", "ok")
		a.ok(who.restoreSome("d2r", first[0].ID, nil, []string{"slot, 1"}))
		a.sync("d2r", "ok")
		if who.restoreSome("d2r", first[0].ID, []string{"Sorc.d2s"}, nil) == nil {
			t.Fatal("nothing left to do")
		}
		for _, d := range []*dev{a, b} {
			d.sync("d2r", "ok")
			d.has("Sorc.d2s", "sorc1")
			d.has("Ham.d2s", "ham22")
			d.has("New.d2s", "n")
			d.has("slot, 1/v1/0", "one")
			if _, err := os.Stat(filepath.Join(d.folder, "slot, 1", "v2")); err == nil {
				t.Fatal("a folder brought back whole shouldn't keep newer files")
			}
		}
		a.has("Settings.json", "mine")
		// progress not uploaded yet is never thrown away
		b.put("Ham.d2s", "ham333")
		if err := b.restoreSome("d2r", first[0].ID, []string{"Ham.d2s"}, nil); err == nil {
			t.Fatal("ignored newer saves on this device")
		}
	}
}

func TestFinder(t *testing.T) {
	home := t.TempDir()
	put := func(p, s string) {
		f := filepath.Join(home, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(f), 0o755)
		os.WriteFile(f, []byte(s), 0o644)
	}
	u := "AppData/Roaming/"
	put(u+"EldenRing/7656/ER0000.sl2", "x")
	put(u+"EldenRing/GraphicsConfig.xml", "x")
	put(u+"stardewvalley/Saves/Farm/Farm", "x")
	put(u+"StardewValley2/x", "x")
	put("Documents/My Games/Terraria/Players/a.plr", "x")
	put("Documents/My Games/Terraria/config.json", "x")
	put("steam/userdata/1/105600/remotecache.vdf", "x")
	put("steam/steamapps/common/Factorio Copy/x", "x")
	list, err := readGameList()
	if err != nil || len(list) < 5000 {
		t.Fatal(err, len(list))
	}
	f := &finder{lists: map[string][]os.DirEntry{}, steam: steamInfo{map[int64]bool{}, map[string][]string{}, map[int64]bool{}}, where: []place{userFolders(home, 'w')}}
	f.readSteam([]string{filepath.Join(home, "steam")})
	got := f.search(list)
	by := map[string]FoundGame{}
	for _, g := range got {
		by[g.Name] = g
	}
	el, st, te := by["Elden Ring"], by["Stardew Valley"], by["Terraria"]
	if filepath.Base(el.Path) != "EldenRing" || !slices.Equal(el.Leave, []string{"/GraphicsConfig.xml"}) || el.Cloud {
		t.Fatalf("%+v", el)
	}
	if filepath.Base(st.Path) != "Saves" || filepath.Base(te.Path) != "Terraria" || !te.Cloud || !slices.Contains(te.Leave, "/config.json") {
		t.Fatalf("%+v %+v", st, te)
	}
	if got[len(got)-1].Name != "Terraria" {
		t.Fatal("Steam Cloud games go last")
	}
	for _, g := range got {
		if g.Path == home || filepath.Base(g.Path) == "My Games" || filepath.Base(g.Path) == "Documents" {
			t.Fatalf("too wide: %+v", g)
		}
	}
	// what already syncs isn't offered again, and looking adds nothing
	a, _, _, _ := d2(t)
	a.cfg.Games["d2r"].Folder = el.Path
	n := len(a.games())
	if left := a.notAdded(got); slices.ContainsFunc(left, func(g FoundGame) bool { return g.Name == "Elden Ring" }) || len(left) != len(got)-1 || len(a.games()) != n {
		t.Fatal(left)
	}
	if left := a.notAdded([]FoundGame{{Name: "Grand Theft Auto VI", Path: "/x"}}); left[0].Game != "gta6" {
		t.Fatal(left)
	}
	t.Log(got)
}

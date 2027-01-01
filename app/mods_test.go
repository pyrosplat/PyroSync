package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// modDev is a device with a mods folder for D2R.
func modDev(t *testing.T, d *dev) string {
	t.Helper()
	d.mods.settle = 0
	dir := filepath.Join(t.TempDir(), "Diablo II Resurrected", "mods")
	os.MkdirAll(filepath.Dir(dir), 0o755)
	d.ok(d.setMods("d2r", dir))
	return dir
}

func putIn(dir, p, s string) {
	f := filepath.Join(dir, filepath.FromSlash(p))
	os.MkdirAll(filepath.Dir(f), 0o755)
	os.WriteFile(f, []byte(s), 0o644)
}

func (d *dev) mod(want string) ModState {
	d.t.Helper()
	d.modRun(false)
	m := d.modState("d2r")
	if m == nil || m.Status != want {
		d.t.Fatalf("%s: mods %+v, want %s", d.cfg.Device, m, want)
	}
	return *m
}

func tree(dir string) string {
	files, _ := listUpTo(dir, nil, 1e6, 1e12, "")
	out := []string{}
	for _, f := range files {
		b, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.Path)))
		s := string(b)
		if len(s) > 8 {
			s = s[:8]
		}
		out = append(out, f.Path+"="+s)
	}
	return strings.Join(out, " ")
}

func TestModsSync(t *testing.T) {
	a, b, c, hub := d2(t)
	A, B := modDev(t, a), modDev(t, b)
	big := strings.Repeat("texture!", 400000)
	putIn(A, "D2RMM/D2RMM.mpq/modinfo.json", "info1")
	putIn(A, "D2RMM/D2RMM.mpq/data/hd.texture", big)
	putIn(A, "D2RMM/D2RMM.mpq/data/copy.texture", big)
	os.Chmod(filepath.Join(A, "D2RMM/D2RMM.mpq/modinfo.json"), 0o444)
	a.mod("ok")
	b.mod("ok")
	if tree(A) != tree(B) || !strings.Contains(tree(B), "modinfo.json=info1") {
		t.Fatal(tree(A), tree(B))
	}
	// only what changed travels
	os.Chmod(filepath.Join(B, "D2RMM/D2RMM.mpq/modinfo.json"), 0o444)
	os.Remove(filepath.Join(A, "D2RMM/D2RMM.mpq/modinfo.json"))
	putIn(A, "D2RMM/D2RMM.mpq/modinfo.json", "info2")
	os.Remove(filepath.Join(A, "D2RMM/D2RMM.mpq/data/copy.texture"))
	putIn(A, "Other/x.txt", "x")
	a.mod("ok")
	all, _, _ := a.snapshots("d2r.mods")
	if len(all) != 2 || all[1].stored > 2000 {
		t.Fatal(len(all), all[1].stored)
	}
	b.mod("ok")
	if tree(A) != tree(B) || strings.Contains(tree(B), "copy") {
		t.Fatal(tree(B))
	}
	// a device that never chose a folder gets nothing, but knows they exist
	c.modRun(false)
	if m := c.modState("d2r"); m.Status != "setup" || !m.Shared || m.From != "Desktop" {
		t.Fatalf("%+v", m)
	}
	if _, err := os.Stat(filepath.Join(c.dir, "mods")); err == nil || len(c.cfg.Mods) != 0 {
		t.Fatal("touched a device without a mods folder")
	}
	// saves and mods stay apart
	if s, _, _ := a.snapshots("d2r"); len(s) != 0 {
		t.Fatal("mods ended up in the saves")
	}
	a.tick("")
	if g := a.games(); len(g) != 2 {
		t.Fatal("the mods look like a game", len(g))
	}
	p := phoneOn(t, hub)
	b.tick("")
	if m := p.phone().Games[0].Mods; m == nil || len(m.Devices) != 2 || !m.Devices[0].Latest || !m.Devices[1].Latest {
		t.Fatalf("%+v", m)
	}
	// go back
	h, err := b.modHistory("d2r")
	b.ok(err)
	b.ok(b.chooseMods("d2r", "back", h[1].ID))
	b.mod("ok")
	a.mod("ok")
	if tree(A) != tree(B) || !strings.Contains(tree(A), "info1") || !strings.Contains(tree(A), "copy") || strings.Contains(tree(A), "Other") {
		t.Fatal(tree(A))
	}
	// many versions later the first big zip is still there for the files it holds
	for i := range 12 {
		putIn(A, "n.txt", strings.Repeat("n", i+1))
		a.mod("ok")
	}
	all, _, _ = a.snapshots("d2r.mods")
	if len(all) > modKeep+2 {
		t.Fatal("not tidied", len(all))
	}
	C := modDev(t, c)
	c.mod("ok")
	if tree(C) != tree(A) {
		t.Fatal(tree(C))
	}
}

func TestModsWaitWhilePlaying(t *testing.T) {
	a, b, _, _ := d2(t)
	A, B := modDev(t, a), modDev(t, b)
	putIn(A, "m/1", "one")
	a.mod("ok")
	b.running = func() map[string]bool { return map[string]bool{"d2r.exe": true} }
	b.mod("playing")
	if tree(B) != "" {
		t.Fatal("changed mods under a running game")
	}
	if err := b.chooseMods("d2r", "take", "x"); err == nil {
		t.Fatal("allowed while playing")
	}
	b.running = func() map[string]bool { return nil }
	b.mod("ok")
}

func TestModsDiffer(t *testing.T) {
	for _, pick := range []string{"local", "take"} {
		a, b, _, _ := d2(t)
		A, B := modDev(t, a), modDev(t, b)
		putIn(A, "m/1", "desktop")
		putIn(B, "m/1", "laptop")
		a.mod("ok")
		m := b.mod("conflict")
		b.mod("conflict")
		if tree(B) != "m/1=laptop" || len(m.Choices) != 2 {
			t.Fatal(tree(B), m)
		}
		b.ok(b.chooseMods("d2r", pick, m.Choices[1].ID))
		b.mod("ok")
		a.mod("ok")
		want := map[string]string{"local": "m/1=laptop", "take": "m/1=desktop"}[pick]
		if tree(A) != want || tree(B) != want {
			t.Fatal(pick, tree(A), tree(B))
		}
		h, _ := b.modHistory("d2r")
		if len(h) < 2 {
			t.Fatal("the mods not picked are lost")
		}
	}
}

// A game that is reinstalled, or a drive that isn't connected, must not wipe the mods everywhere.
func TestModsGone(t *testing.T) {
	a, b, _, _ := d2(t)
	A, B := modDev(t, a), modDev(t, b)
	putIn(A, "m/1", "one")
	a.mod("ok")
	b.mod("ok")
	os.RemoveAll(filepath.Join(A, "m"))
	m := a.mod("gone")
	b.mod("ok")
	a.ok(a.chooseMods("d2r", "take", m.Choices[0].ID))
	a.mod("ok")
	if tree(A) != "m/1=one" || tree(B) != "m/1=one" {
		t.Fatal(tree(A), tree(B))
	}
	os.RemoveAll(A)
	a.mod("missing")
	b.mod("ok")
	a.ok(a.setMods("d2r", A)) // choosing it again brings them back
	a.mod("ok")
	if tree(A) != "m/1=one" {
		t.Fatal(tree(A))
	}
	a.ok(a.setMods("d2r", ""))
	a.modRun(false)
	if m := a.modState("d2r"); m.Status != "setup" || tree(A) != "m/1=one" {
		t.Fatal(m, tree(A))
	}
}

func TestModsCutOff(t *testing.T) {
	a, b, _, _ := d2(t)
	A, B := modDev(t, a), modDev(t, b)
	putIn(A, "m/1", "one")
	putIn(A, "m/2", "two")
	a.mod("ok")
	b.mod("ok")
	os.Remove(filepath.Join(A, "m/2"))
	putIn(A, "m/1", "one more")
	putIn(A, "m/3", "three")
	a.mod("ok")
	all, _, _ := a.snapshots("d2r.mods")
	// as if the power went out halfway through swapping files
	b.cfg.Mods["d2r"].Applying = all[1].ID
	os.Remove(filepath.Join(B, "m/2"))
	putIn(B, "new.pyrosync-tmp/junk", "x")
	b.mod("ok")
	if tree(B) != tree(A) || b.cfg.Mods["d2r"].Applying != "" {
		t.Fatal(tree(B))
	}
	if _, err := os.Stat(filepath.Join(B, modStage)); err == nil {
		t.Fatal("left its own files behind")
	}
	// a damaged file on the server changes nothing here
	putIn(A, "m/1", strings.Repeat("z", 5000))
	a.mod("ok")
	all, _, _ = a.snapshots("d2r.mods")
	f := filepath.Join(b.cfg.Hub, filepath.FromSlash(all[2].file))
	raw, _ := os.ReadFile(f)
	i := strings.Index(string(raw), "data/") + 5 + 64 + 3
	raw[i] ^= 0xff
	os.WriteFile(f, raw, 0o644)
	was := tree(B)
	b.mod("error")
	if tree(B) != was {
		t.Fatal("half a damaged version was used")
	}
}

func TestModsFolderGuards(t *testing.T) {
	a, _, _, hub := d2(t)
	home, _ := os.UserHomeDir()
	inst := filepath.Join(t.TempDir(), "Game")
	putIn(inst, "D2R.exe", "x")
	for _, bad := range []string{"relative", "/", home, hub, a.folder, filepath.Join(a.folder, "mods"), filepath.Join(inst, "no", "such"), inst} {
		if a.setMods("d2r", bad) == nil {
			t.Error("accepted", bad)
		}
	}
	if len(a.cfg.Mods) != 0 {
		t.Fatal(a.cfg.Mods)
	}
	os.Mkdir(filepath.Join(inst, "Mods"), 0o755) // picking the game's folder finds the one inside
	a.ok(a.setMods("d2r", inst))
	if a.cfg.Mods["d2r"].Folder != filepath.Join(inst, "Mods") {
		t.Fatal(a.cfg.Mods["d2r"])
	}
	if a.setMods("gta6", filepath.Join(inst, "Mods", "x")) == nil {
		t.Error("two games in one folder")
	}
	if a.setFolder("d2r", filepath.Join(inst, "Mods")) == nil {
		t.Error("saves inside mods")
	}
}

// Saves carry on while mods are being copied.
func TestModsDontHoldUpSaves(t *testing.T) {
	a, b, _, _ := d2(t)
	A, B := modDev(t, a), modDev(t, b)
	blob := make([]byte, 60<<20)
	for i := range blob {
		blob[i] = byte(i*7 + i>>8)
	}
	for _, n := range []string{"1", "2", "3"} {
		blob[0]++
		putIn(A, "m/"+n, string(blob))
	}
	done := make(chan bool)
	go func() { a.modRun(false); b.modRun(false); close(done) }()
	n := 0
	for {
		select {
		case <-done:
			if n < 2 {
				t.Fatal("saves had to wait", n)
			}
			if tree(A) != tree(B) {
				t.Fatal("mods differ")
			}
			return
		default:
			a.put("Ham.d2s", strings.Repeat("x", n+1))
			at := time.Now()
			a.sync("d2r", "ok")
			b.sync("d2r", "ok")
			if time.Since(at) > 3*time.Second {
				t.Fatal("slow", time.Since(at))
			}
			n++
		}
	}
}

func TestSizeInList(t *testing.T) {
	a, _, _, _ := d2(t)
	a.put("Ham.d2s", "12345")
	if g := a.sync("d2r", "ok"); g.Size != 5 {
		t.Fatal(g.Size)
	}
	if !slices.Contains(alwaysSkip, "*.pyrosync-tmp") {
		t.Fatal("the staging folder would sync")
	}
}

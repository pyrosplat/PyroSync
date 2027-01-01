package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

var d2rOpen = func() map[string]bool { return map[string]bool{"d2r.exe": true} }

func TestPace(t *testing.T) {
	a, _, _, _ := d2(t)
	a.put("Ham.d2s", "1")
	if !a.due() {
		t.Fatal("must look right after starting")
	}
	a.sync("d2r", "ok")
	if a.due() {
		t.Fatal("nothing is going on")
	}
	was := a.running
	a.running = d2rOpen
	if !a.due() {
		t.Fatal("a game was opened")
	}
	a.tick("")
	a.running = was
	if !a.due() {
		t.Fatal("a game was just closed") // so its last save goes up at once
	}
	a.tick("")
	if a.due() {
		t.Fatal("quiet again")
	}
	a.pace.last.Store(time.Now().Add(-idleEvery).UnixNano())
	if !a.due() {
		t.Fatal("idle look")
	}
	a.tick("")
	a.seen()
	if !a.due() || len(a.pace.wake) != 1 {
		t.Fatal("the window is open")
	}
}

func drain(e *Engine) (n int) {
	for len(e.mods.kick) > 0 {
		<-e.mods.kick
		n++
	}
	return
}

func TestModsAreLeftAloneWhilePlaying(t *testing.T) {
	a, b, _, _ := d2(t)
	A, B := modDev(t, a), modDev(t, b)
	putIn(A, "m/1", "one")
	a.mod("ok")
	b.mod("ok")
	a.tick("")
	b.tick("")
	a.tick("")
	drain(a.Engine)
	drain(b.Engine)
	if w := a.modWait(); w != modsEvery {
		t.Fatal(w)
	}
	was := a.running
	a.running = d2rOpen
	putIn(A, "m/1", "two") // changed right before playing
	a.tick("")
	at := time.Now()
	a.modRun(false)
	if a.modState("d2r").Status != "ok" || time.Since(at) > time.Second || drain(a.Engine) != 0 {
		t.Fatal("looked at mods while playing", a.modState("d2r"))
	}
	a.tick("d2r") // Sync now doesn't either
	if drain(a.Engine) != 0 {
		t.Fatal("Sync now started a scan while playing")
	}
	a.running = was
	a.tick("")
	if drain(a.Engine) != 1 {
		t.Fatal("closing the game should bring a look at mods")
	}
	a.mod("ok")
	a.tick("")
	b.tick("") // hears of it without asking the share for anything extra
	if drain(b.Engine) != 1 {
		t.Fatal("the other device should hear about new mods")
	}
	b.mod("ok")
	if tree(B) != "m/1=two" {
		t.Fatal(tree(B))
	}
	b.tick("")
	drain(b.Engine)
	b.tick("")
	if drain(b.Engine) != 0 {
		t.Fatal("keeps looking")
	}
}

type counting struct {
	storage
	reads, writes *atomic.Int64
}

func (c counting) Stat(n string) (fs.FileInfo, error) { c.reads.Add(1); return c.storage.Stat(n) }
func (c counting) ReadDir(n string) ([]fs.FileInfo, error) {
	c.reads.Add(1)
	return c.storage.ReadDir(n)
}
func (c counting) Open(n string) (readFile, error)    { c.reads.Add(1); return c.storage.Open(n) }
func (c counting) Create(n string) (writeFile, error) { c.writes.Add(1); return c.storage.Create(n) }

// Nothing may be written to the share while nothing happens, or its disk never gets to sleep.
func TestIdleIsQuiet(t *testing.T) {
	a, _, _, _ := d2(t)
	a.put("Ham.d2s", "1")
	a.sync("d2r", "ok")
	for i := range 6 {
		id, err := a.addGame(fmt.Sprint("Game ", i), "x.exe", "")
		a.ok(err)
		d := t.TempDir()
		os.WriteFile(filepath.Join(d, "1"), []byte("s"), 0o644)
		a.ok(a.setFolder(id, d))
		a.sync(id, "ok")
	}
	a.tick("")
	var r, w atomic.Int64
	a.hub = counting{a.hub, &r, &w}
	a.beat = time.Now().Add(-10 * time.Minute)
	a.statsHub = time.Now().Add(-10 * time.Minute)
	a.statsLocal = a.statsHub
	a.tick("")
	first := w.Load()
	a.statsHub = time.Now().Add(-10 * time.Minute)
	a.tick("")
	if first > 1 || w.Load() != first {
		t.Fatal("wrote while idle:", first, w.Load())
	}
	r.Store(0)
	a.tick("")
	t.Logf("%d requests a look: %.0f a minute idle, %.0f before", r.Load(), float64(r.Load())*60/idleEvery.Seconds(), float64(r.Load())*60/lookEvery.Seconds())
	a.beat = time.Now().Add(-beatIdle)
	a.tick("")
	if w.Load() != first+1 {
		t.Fatal("never says it's on")
	}
}

func TestFullLog(t *testing.T) {
	a, b, _, hub := d2(t)
	for i := range 700 {
		a.say(Game{Name: "D2"}, "event %d", i)
	}
	b.say(Game{Name: "Other"}, "from b")
	a.tick("")
	b.tick("")
	p := phoneOn(t, hub)
	p.mu.Lock()
	all := p.allLogs()
	p.mu.Unlock()
	if len(all) != keepLog+1 || len(b.state.Log) != 20 || len(p.phone().Log) != 20 {
		t.Fatal(len(all), len(b.state.Log))
	}
}

func TestSetupHereHearsAboutMods(t *testing.T) {
	a, b, _, _ := d2(t)
	A := modDev(t, a)
	b.tick("")
	drain(b.Engine)
	putIn(A, "m/1", "one")
	a.mod("ok")
	a.tick("")
	b.tick("")
	if drain(b.Engine) != 1 {
		t.Fatal("doesn't notice that others share mods")
	}
	b.mod("setup")
}

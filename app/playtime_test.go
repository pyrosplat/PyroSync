package main

import (
	"testing"
	"time"
)

func TestClockStopsWhenNobodyPlays(t *testing.T) {
	a, _, _, hub := three(t)
	p := phoneOn(t, hub)
	g, w := builtins[0], &watch{}
	start := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	last, known := start, true
	a.input = func(bool) (time.Time, bool) { return last, known }
	run := func(from, to int, touched func(m int) bool) {
		for s := from * 60; s < to*60; s += 20 {
			now := start.Add(time.Duration(s) * time.Second)
			if touched(s / 60) {
				last = now
			}
			a.clock(g, w, now)
		}
	}
	always, never := func(int) bool { return true }, func(int) bool { return false }
	run(0, 30, always)
	run(30, 38, never) // a short break still counts
	run(38, 40, always)
	run(40, 100, never) // walked away for an hour
	if !w.idle {
		t.Fatal("not idle")
	}
	run(100, 120, always)
	s := a.stats.Sessions
	if len(s) != 2 || s[0].E-s[0].S < 39*60 || s[0].E-s[0].S > 40*60 || s[1].E-s[1].S < 19*60 {
		t.Fatalf("%+v", s)
	}
	// can't tell on this device: all open time counts
	known = false
	run(120, 160, never)
	if s = a.stats.Sessions; len(s) != 2 || s[1].E-s[1].S < 59*60 {
		t.Fatalf("%+v", s)
	}
	// switched off
	known = true
	a.ok(p.setShared(Shared{Keep: 20, Days: 30, Idle: -1}))
	a.tick("")
	run(160, 175, never)
	if w.idle {
		t.Fatal("setting ignored")
	}
}

func TestLauncherDoesNotCountOrBlock(t *testing.T) {
	a, b, _, _ := three(t)
	a.put(slot+"v1/0", "one")
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	b.run["pengvin (launcher)"] = true
	a.put(slot+"v1/0", "two")
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	b.has(slot+"v1/0", "two")
	if len(b.stats.Sessions) != 0 {
		t.Fatal("counted the launcher")
	}
	delete(b.run, "pengvin (launcher)")
	b.run["pengvin"], b.run["pengvin (starting)"] = true, true
	a.put(slot+"v1/0", "three")
	a.sync("gta6", "ok")
	b.sync("gta6", "behind") // it may be starting the game: leave the saves alone
	if len(b.stats.Sessions) != 0 {
		t.Fatal("counted before the game was up")
	}
	delete(b.run, "pengvin (starting)")
	b.sync("gta6", "behind")
	if len(b.stats.Sessions) != 1 {
		t.Fatal("didn't count the game")
	}
}

func TestFixASessionFromThePhone(t *testing.T) {
	a, b, _, hub := three(t)
	p := phoneOn(t, hub)
	now := time.Now().Unix()
	b.stats.Sessions = []Session{{G: "gta6", S: now - 20000, E: now - 9200}, {G: "gta6", S: now - 5000, E: now - 1400}, {G: "gta6", S: now - 100, E: now}}
	b.shareStats(true)
	id := b.cfg.DeviceID
	total := func() int64 { return p.phone().Games[0].Played.Total }
	if total() != 10800+3600+100 {
		t.Fatal(total())
	}
	a.ok(p.fixSession(id, "gta6", now-20000, 1800)) // left it open: half an hour was real
	a.ok(a.fixSession(id, "gta6", now-5000, 0))     // only the launcher
	if p.fixSession(id, "gta6", now-100, 0) == nil || p.fixSession(id, "gta6", 5, 0) == nil || p.fixSession("../x", "gta6", now-5000, 0) == nil {
		t.Fatal("accepted a fix it must refuse")
	}
	if total() != 1800+100 {
		t.Fatal(total())
	}
	b.shareStats(true) // the device itself never undoes it
	b.sync("gta6", "empty")
	if x := b.state.Games[0].Played.Total; x != 1900 {
		t.Fatal(x)
	}
	l, err := p.timeline("gta6")
	a.ok(err)
	if len(l.Sessions) != 3 || !l.Sessions[1].Fixed || l.Sessions[1].Was != 3600 {
		t.Fatalf("%+v", l.Sessions)
	}
	a.ok(p.fixSession(id, "gta6", now-5000, -1))
	if total() != 1800+3600+100 {
		t.Fatal(total())
	}
}

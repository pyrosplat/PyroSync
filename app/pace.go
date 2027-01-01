package main

import (
	"slices"
	"sync/atomic"
	"time"
)

// How often PyroSync looks around. Programs on this device are checked every few seconds, which costs next to
// nothing. The share is only asked that often while it matters: a game is open, a save is on its way, or
// somebody has the window open.
const (
	lookEvery = 4 * time.Second
	idleEvery = 15 * time.Second // under the 20 s after which a quiet connection to the share is closed
	modsEvery = 15 * time.Minute

	beatIdle    = 15 * time.Minute // "I'm on", with nothing going on
	beatPlaying = 5 * time.Minute
)

type pace struct {
	last    atomic.Int64 // when tick last ran
	window  atomic.Int64 // when the window last asked for news
	wake    chan bool
	playing atomic.Bool // a game was open at the last look
	soon    atomic.Bool // one was just closed and its save is on the way
}

func since(t *atomic.Int64) time.Duration { return time.Since(time.Unix(0, t.Load())) }

// seen notes that the window is open, and hurries things along when it just was opened.
func (e *Engine) seen() {
	fresh := since(&e.pace.window) > 10*time.Second
	e.pace.window.Store(time.Now().UnixNano())
	if fresh {
		select {
		case e.pace.wake <- true:
		default:
		}
		if since(&e.mods.at) > time.Minute {
			e.kickMods(false)
		}
	}
}

// due says whether it's time for a full look.
func (e *Engine) due() bool {
	if since(&e.pace.last) >= idleEvery || since(&e.pace.window) < 10*time.Second {
		return true
	}
	e.stateMu.Lock()
	busy := e.state.Games == nil || slices.ContainsFunc(e.state.Games, func(g GameState) bool {
		return g.Running || g.Status == "settling" || g.Status == "arriving"
	})
	e.stateMu.Unlock()
	return busy || e.pace.soon.Load() || e.anyOpen()
}

// anyOpen says whether any game in the list is open here right now.
func (e *Engine) anyOpen() bool {
	procs := e.running()
	e.mu.Lock()
	games := e.games()
	e.mu.Unlock()
	return slices.ContainsFunc(games, func(g Game) bool { return e.isRunning(g, procs) })
}

func (e *Engine) loop() {
	for i := 0; ; i++ {
		if e.due() {
			e.tick("")
		}
		if i%900 == 1 { // soon after starting, then about once an hour
			go e.firstArt()
		}
		select {
		case <-e.pace.wake:
		case <-time.After(lookEvery):
		}
	}
}

// modNews says whether another device has uploaded or taken other mods since the last look.
func (e *Engine) modNews(devs []DeviceInfo) (news bool) {
	for _, d := range devs {
		if d.ID == e.cfg.DeviceID {
			continue
		}
		for id, m := range d.Mods {
			k := d.ID + "/" + id
			was, known := e.modSeen[k]
			mine := e.cfg.Mods[id] // nil: mods aren't synced here, but Options says that others share them
			news = news || known && was != m.Base || !known && m.Base != "" && (mine == nil || mine.Base != m.Base)
			e.modSeen[k] = m.Base
		}
	}
	return
}

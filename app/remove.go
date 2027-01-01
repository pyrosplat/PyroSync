package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// Deleting a game leaves an empty folder games/<id>.<random>.removed behind. A device that was off sees it before
// it does anything else, and stops syncing the game instead of uploading it all over again.
const (
	goneSuffix  = ".removed"
	removeSince = "1.8.0" // older versions don't know about these markers
)

func goneID(name string) (id string, ok bool) {
	name, ok = strings.CutSuffix(name, goneSuffix)
	i := strings.LastIndexByte(name, '.')
	if !ok || i < 1 {
		return "", false
	}
	return name[:i], true
}

// forget drops games that were deleted on another device. It returns the ones that must not be listed any more.
func (e *Engine) forget(names []string) map[string]bool {
	gone, changed := map[string]bool{}, false
	e.leaving = map[string]bool{}
	for _, n := range names {
		id, ok := goneID(n)
		if !ok {
			continue
		}
		if _, seen := gone[id]; !seen {
			gone[id] = true
		}
		if e.quiet || slices.Contains(e.cfg.Gone, n) {
			continue
		}
		lg := e.cfg.Games[id]
		if lg != nil && lg.Applying != "" {
			gone[id], e.leaving[id] = false, true // first put back the saves of a download that was cut off
			continue
		}
		g, listed := e.listedGame(id)
		if lg != nil || e.cfg.Mods[id] != nil {
			delete(e.cfg.Games, id)
			delete(e.cfg.Mods, id)
			delete(e.watch, id)
			e.stateMu.Lock()
			delete(e.mods.state, id)
			delete(e.mods.ask, id)
			e.stateMu.Unlock()
			if listed {
				e.say(g, "was deleted from the server, so it no longer syncs here")
			}
		}
		e.cfg.Gone = append(e.cfg.Gone, n)
		changed = true
	}
	if changed {
		e.save()
	}
	return gone
}

func removeAll(st storage, dir string) error {
	list, err := st.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var first error
	for _, x := range list {
		full := dir + "/" + x.Name()
		if x.IsDir() {
			err = removeAll(st, full)
		} else {
			err = st.Remove(full)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) && first == nil {
			first = err
		}
	}
	if first != nil {
		return first
	}
	if err := st.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// deleteGame deletes everything the share holds about a game. Saves on the devices are not touched.
func (e *Engine) deleteGame(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	e.readGames()
	g, err := e.game(id)
	if err != nil {
		return err
	}
	if err := e.needsVersion(removeSince, "Older versions would upload the game again."); err != nil {
		return err
	}
	if e.cfg.Games[id] != nil && e.isRunning(g, e.running()) {
		return fmt.Errorf("Close %s first.", g.Name)
	}
	for _, d := range e.devices() {
		if d.ID != e.cfg.DeviceID && d.Games[id].Running && time.Since(time.Unix(d.Seen, 0)) < onFor {
			return fmt.Errorf("Close %s on %s first.", g.Name, d.Name)
		}
	}
	if lg := e.cfg.Games[id]; lg != nil && lg.Applying != "" {
		return errors.New("Still putting back your earlier saves. Try again in a moment.")
	}
	if err := e.hub.MkdirAll(gameDir(id + "." + newID(6) + goneSuffix)); err != nil {
		return err
	}
	e.say(g, "deleted from the server")
	err = errors.Join(removeAll(e.hub, gameDir(id)), removeAll(e.hub, gameDir(id+modSuffix)))
	if err != nil && !g.Builtin { // it is out of the list already, so finish by itself
		e.cfg.Sweep = append(e.cfg.Sweep, id)
		err = nil
	}
	delete(e.cfg.Games, id)
	delete(e.cfg.Mods, id)
	delete(e.watch, id)
	e.stateMu.Lock()
	delete(e.mods.state, id)
	delete(e.mods.ask, id)
	e.stateMu.Unlock()
	e.readGames()
	e.shareLog()
	if e2 := e.save(); err == nil {
		err = e2
	}
	if err != nil {
		return fmt.Errorf("Some of it couldn't be deleted. Try again: %w", err)
	}
	return nil
}

// sweep finishes deleting games that were partly in use.
func (e *Engine) sweep() {
	if len(e.cfg.Sweep) == 0 || e.quiet {
		return
	}
	left := slices.DeleteFunc(slices.Clone(e.cfg.Sweep), func(id string) bool {
		return removeAll(e.hub, gameDir(id)) == nil && removeAll(e.hub, gameDir(id+modSuffix)) == nil
	})
	if len(left) != len(e.cfg.Sweep) {
		e.cfg.Sweep = left
		e.save()
	}
}

// deleteDevice takes a device off the lists. Its saves in the history and its play time stay.
func (e *Engine) deleteDevice(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	if id == e.cfg.DeviceID {
		return errors.New("That's this device.")
	}
	for _, d := range e.devices() {
		if d.ID != id {
			continue
		}
		for _, f := range []string{logDir + "/" + id + ".json", "PyroSync/devices/" + id + ".json"} {
			if err := e.hub.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		e.say(Game{}, "removed the device %s", d.Name)
		e.shareLog()
		return nil
	}
	return errors.New("That device isn't in the list any more.")
}

// ---- after playing

const (
	onFor     = 17 * time.Minute // a device heard from this recently counts as on
	lateAfter = 45 * time.Second
)

// farewell says when it's safe to move to another device after closing a game, or that it isn't yet.
func (e *Engine) farewell(g Game, lg *LocalGame, gs *GameState, w *watch) (waiting bool) {
	if w == nil || w.left.IsZero() || gs.Running {
		return false
	}
	switch gs.Status {
	case "ok":
		if time.Since(w.changed) < e.settle { // it may still be writing
			return true
		}
		if w.fresh {
			what := "Your save is uploaded."
			if gs.Label != "" {
				what = gs.Label + " is uploaded."
			}
			e.tell(g.Name+": safe to switch", what+" You can turn this device off or play somewhere else.")
		}
		w.left, w.late = time.Time{}, false
	case "held", "conflict", "empty": // these ask on their own
		w.left, w.late = time.Time{}, false
	case "offline", "error", "up":
		if w.late {
			return false // said so already; keeps watching for the upload
		}
		if gs.Status != "up" && time.Since(w.left) < lateAfter {
			return true
		}
		w.late = true
		if w.hash == lg.BaseHash { // nothing new to upload
			w.left, w.late = time.Time{}, false
			return false
		}
		why := "PyroSync can't reach the server. Keep this device on, or it uploads the next time it's on."
		if gs.Status == "up" {
			why = "Automatic syncing is off here. Press Upload in PyroSync first."
		} else if gs.Status == "error" {
			why = "Something went wrong. Open PyroSync to see what."
		}
		e.tell(g.Name+": not uploaded yet", why)
	default:
		return true
	}
	return false
}

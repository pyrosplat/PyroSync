package main

import (
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// A game can have any number of save folders on one device, for example one for each launcher. Each folder follows the
// shared history by itself, the way another device would, so they all end up with the same saves.
// The first folder is the one in Config.Games; the others hang off it in More.

// at names a folder's own things on this device: its watch, converted copy and so on.
func (lg *LocalGame) at(id string) string {
	if lg.Key == "" {
		return id
	}
	return id + "." + lg.Key
}

// folders lists a game's save folders here, the first one first.
func (e *Engine) folders(id string) []*LocalGame {
	lg := e.cfg.Games[id]
	if lg == nil || lg.Folder == "" {
		return nil
	}
	return append([]*LocalGame{lg}, lg.More...)
}

func (e *Engine) leads(id string, lg *LocalGame) bool { return e.cfg.Games[id] == lg }

type placed struct {
	id string
	*LocalGame
}

// allFolders lists the save folders of every game.
func (e *Engine) allFolders() (out []placed) {
	for id := range e.cfg.Games {
		for _, lg := range e.folders(id) {
			out = append(out, placed{id, lg})
		}
	}
	return
}

func (e *Engine) applying(id string) bool {
	return slices.ContainsFunc(e.folders(id), func(lg *LocalGame) bool { return lg.Applying != "" })
}

// placeName tells folders apart: the launcher if it's known, else the end of the path.
func placeName(id string, lg *LocalGame) string {
	if c := lg.converter(); c != nil {
		return c.Name
	}
	if id == "gta6" {
		if n := runnerName(lg.Folder); n != unknownRunner {
			return n
		}
		return filepath.Base(filepath.Dir(filepath.Dir(lg.Folder))) // <here>/7952987A/saves
	}
	return filepath.Base(lg.Folder)
}

// via is the folder's name when there is more than one to tell apart.
func (e *Engine) via(id string, lg *LocalGame) string {
	if len(e.folders(id)) < 2 {
		return ""
	}
	return placeName(id, lg)
}

func (s *Snapshot) from() string {
	if s.Via == "" {
		return s.Device
	}
	return s.Device + " · " + s.Via
}

func samePlace(a, b string) bool {
	real := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = r
		} else if r, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil { // a folder the game hasn't made yet
			p = filepath.Join(r, filepath.Base(p))
		}
		if runtime.GOOS == "windows" {
			p = strings.ToLower(p)
		}
		return p
	}
	return overlaps(real(a), real(b))
}

// dropFolders forgets a game's folders. The saves in them stay.
func (e *Engine) dropFolders(id string) {
	for _, lg := range e.folders(id) {
		delete(e.watch, lg.at(id))
		e.forgetConverted(lg.at(id))
	}
	delete(e.cfg.Games, id)
	delete(e.watch, id)
}

// dropFolder stops syncing one folder.
func (e *Engine) dropFolder(id, key string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	all := e.folders(id)
	i := slices.IndexFunc(all, func(lg *LocalGame) bool { return lg.Key == key })
	if i < 0 {
		return errors.New("That folder isn't synced any more.")
	}
	if all[i].Applying != "" {
		return errors.New("Still putting back your earlier saves. Try again in a moment.")
	}
	delete(e.watch, all[i].at(id))
	e.forgetConverted(all[i].at(id))
	rest := slices.Delete(slices.Clone(all), i, i+1)
	all[i].More = nil
	if len(rest) == 0 {
		delete(e.cfg.Games, id)
	} else {
		art := all[0].Art
		for _, lg := range rest {
			lg.More = nil
		}
		rest[0].More, rest[0].Art = rest[1:], art
		e.cfg.Games[id] = rest[0]
	}
	return e.save()
}

// FolderState is one of several save folders of a game.
type FolderState struct {
	Key    string `json:"key"`
	Path   string `json:"path"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Saved  int64  `json:"saved"`
	Label  string `json:"label"`
}

// worst first. "after" is a folder that gets the newest save once the game is closed.
var byWeight = []string{"error", "conflict", "held", "arriving", "settling", "up", "behind", "down", "offline", "ok", "after", "empty"}

// stepAll syncs every folder of a game and sums it up in one state.
func (e *Engine) stepAll(g Game, gs *GameState, running, noHub, force bool) (waiting bool) {
	all := e.folders(g.ID)
	parts := make([]GameState, len(all))
	step := func(i int) {
		parts[i] = GameState{Game: g, Folder: all[i].Folder, Running: running}
		if c := all[i].converter(); c != nil {
			parts[i].Format = c.Name
		}
		e.step(g, all[i], &parts[i], noHub, force)
		parts[i].Base, parts[i].Warn = all[i].Base, all[i].Warn
	}
	for i := range all {
		step(i)
	}
	// One folder's new save goes to the others right away, also to those that were looked at before it.
	if n := len(all); n > 1 && !noHub {
		if s := e.newestSave(g.ID); s != nil {
			for i := range all {
				if p := parts[i]; (p.Status == "ok" || p.Status == "empty") && all[i].Base != s.ID {
					step(i)
				}
			}
		}
	}
	var heads []string
	most := 0
	for _, p := range parts {
		if p.Count >= most {
			most, heads = p.Count, p.Heads
		}
	}
	current := slices.ContainsFunc(parts, func(p GameState) bool {
		return slices.Contains([]string{"ok", "settling", "up", "held"}, p.Status) && slices.Contains(heads, p.Base)
	})
	worst, last := 0, 0
	weigh := func(p GameState) int { return slices.Index(byWeight, p.Status) }
	for i := range parts {
		if parts[i].Status == "behind" && current { // it's another folder that is being played
			parts[i].Status = "after"
		}
		if weigh(parts[i]) < weigh(parts[worst]) {
			worst = i
		}
	}
	for i, p := range parts { // the newest save, and never the one a folder is about to lose
		if old := parts[last].Status == "after"; p.Status != "after" && (old || p.Saved > parts[last].Saved) {
			last = i
		}
	}
	mods, art := gs.Mods, gs.Art
	*gs = parts[worst]
	gs.Mods, gs.Art, gs.Warn = mods, art, all[0].Warn
	gs.Heads, gs.Count = heads, most
	gs.Saved, gs.Label, gs.Files = parts[last].Saved, parts[last].Label, parts[last].Files
	if w := e.watch[all[last].at(g.ID)]; w != nil {
		gs.Size = total(w.files)
	}
	if w := e.watch[all[0].at(g.ID)]; w != nil {
		gs.Idle = w.idle && w.counted
	}
	gs.Folders = []FolderState{}
	for i, p := range parts {
		gs.Folders = append(gs.Folders, FolderState{all[i].Key, p.Folder, placeName(g.ID, all[i]), p.Status, p.Detail, p.Saved, p.Label})
	}
	if len(all) > 1 {
		switch gs.Status {
		case "error":
			gs.Detail = placeName(g.ID, all[worst]) + ": " + gs.Detail
		case "conflict":
			gs.Choices, gs.Detail = mergeChoices(parts)
		}
	}
	for i, lg := range all {
		if w := e.watch[lg.at(g.ID)]; w != nil {
			waiting = e.farewell(g, lg, &parts[i], w) || waiting
		}
	}
	return
}

// mergeChoices makes one question out of what several folders ask.
func mergeChoices(parts []GameState) (out []Choice, detail string) {
	detail = "gone"
	var there []Choice
	for _, p := range parts {
		if p.Status != "conflict" {
			continue
		}
		if p.Detail != "gone" {
			detail = p.Detail
		}
		for _, c := range p.Choices {
			if c.local() {
				if !slices.ContainsFunc(out, func(x Choice) bool { return x.hash == c.hash }) {
					out = append(out, c)
				}
			} else if !slices.ContainsFunc(there, func(x Choice) bool { return x.ID == c.ID }) {
				there = append(there, c)
			}
		}
	}
	return append(out, there...), detail
}

func (c Choice) local() bool { return c.ID == "local" || strings.HasPrefix(c.ID, "local:") }

// resolve settles a conflict for every folder that is asking. The saves not picked stay in the history.
func (e *Engine) resolve(id, choice string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	type side struct {
		lg *LocalGame
		w  *watch
	}
	var asking []side
	var mine *side
	var g Game
	var all, hs []*Snapshot
	folders := e.folders(id)
	if len(folders) == 0 {
		return errors.New("Choose this game's save folder first.")
	}
	for _, lg := range folders {
		var w *watch
		var err error
		if g, w, all, err = e.readyAt(id, lg); err != nil {
			return err
		}
		hs = heads(all)
		s := side{lg, w}
		if todo, _ := decide(g, lg, w, hs, all); todo == "ask" {
			asking = append(asking, s)
		}
		if choice == "local:"+lg.Key || choice == "local" && e.leads(id, lg) {
			mine = &s
		}
	}
	if strings.HasPrefix(choice, "local") && mine == nil {
		return errors.New("Things changed while you were choosing. Check the choices again.")
	}
	var take *Snapshot
	var from string
	if mine != nil {
		if len(mine.w.files) == 0 {
			return errors.New("There are no saves on this device to keep.")
		}
	} else {
		i := slices.IndexFunc(hs, func(s *Snapshot) bool { return s.ID == choice })
		if i < 0 {
			return errors.New("A newer version arrived. Check the choices again.")
		}
		if len(asking) == 0 {
			return errors.New("There's nothing to choose any more.")
		}
		take, from = hs[i], hs[i].from()
	}
	for _, s := range asking { // what isn't picked goes into the history first
		if (mine == nil || s.lg != mine.lg) && len(s.w.files) > 0 && !slices.ContainsFunc(all, func(x *Snapshot) bool { return g.here(s.w, x) }) {
			if _, err := e.push(g, s.lg, s.w, hs, "aside", true); err != nil {
				return err
			}
		}
	}
	var err error
	if mine != nil {
		if take, err = e.push(g, mine.lg, mine.w, hs, "kept", false); err != nil {
			return err
		}
		mine.w.conflict = false
	}
	for i, s := range asking {
		if mine != nil && s.lg == mine.lg {
			continue
		}
		if err := e.pull(g, s.lg, s.w, take); err != nil {
			return err
		}
		s.w.conflict = false
		if mine == nil && len(hs) > 1 && i == 0 {
			if take, err = e.push(g, s.lg, s.w, hs, "kept", false); err != nil {
				return err
			}
		}
	}
	if mine != nil {
		if v := e.via(id, mine.lg); v != "" {
			e.say(g, "kept this device's saves from %s", v)
		} else {
			e.say(g, "kept this device's saves")
		}
	} else {
		e.say(g, "kept the saves from %s", from)
	}
	return nil
}

// savedLast is when any of a game's folders here last got a save.
func (e *Engine) savedLast(id string) (last int64) {
	for _, lg := range e.folders(id) {
		if w := e.watch[lg.at(id)]; w != nil {
			last = max(last, newest(w.files))
		}
	}
	return
}

// heldPlace finds the folder with a save that is being held back.
func (e *Engine) heldPlace(id, hash string) (*LocalGame, *watch) {
	for _, lg := range e.folders(id) {
		if w := e.watch[lg.at(id)]; w != nil && w.held != "" && w.held == w.hash && lg.Allow != w.hash && (hash == "" || w.hash == hash) {
			return lg, w
		}
	}
	return nil, nil
}

// stillAsking: the folder that shared its side of a conflict hasn't got an answer yet.
func (e *Engine) stillAsking(id, key string) bool {
	return slices.ContainsFunc(e.folders(id), func(lg *LocalGame) bool {
		w := e.watch[lg.at(id)]
		return lg.Key == key && w != nil && w.conflict
	})
}

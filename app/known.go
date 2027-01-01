package main

import (
	"fmt"
	"slices"
	"strings"
)

// A few games have known programs and save folders. They only show up once somebody adds them, like any other game.
var alsoCalled = map[string][]string{
	"gta6": {"gtavi", "gta6", "grandtheftautovi", "grandtheftauto6"},
	"d2r":  {"d2r", "diabloiiresurrected", "diablo2resurrected"},
}

func knownGame(name string) (Game, bool) {
	plain := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToLower(name))
	for _, g := range builtins {
		if slices.Contains(alsoCalled[g.ID], plain) {
			return g, true
		}
	}
	return Game{}, false
}

// added reports that a known game is in use, here or on the server.
func (e *Engine) added(id string) bool {
	return e.everyKnown || slices.Contains(e.cfg.Known, id) || e.cfg.Games[id] != nil || e.cfg.Mods[id] != nil
}

// knownOn lists the known games that have a folder on the server.
func knownOn(names []string) (out []string) {
	for _, g := range builtins {
		if slices.Contains(names, g.ID) || slices.Contains(names, g.ID+modSuffix) {
			out = append(out, g.ID)
		}
	}
	return
}

// addKnown puts a known game in the shared list. Its folder on the server is what makes it show on every device.
func (e *Engine) addKnown(g Game, leave []string) (string, error) {
	if err := e.hub.MkdirAll(gameDir(g.ID) + "/snapshots"); err != nil {
		return "", err
	}
	all := slices.Clone(g.Exclude)
	for _, p := range leave {
		if !slices.ContainsFunc(all, func(q string) bool { return strings.EqualFold(strings.TrimPrefix(p, "/"), q) }) {
			all = append(all, p)
		}
	}
	if len(all) > len(g.Exclude) {
		if err := writeJSON(e.hub, gameDir(g.ID)+"/options.json", Options{Exclude: all}); err != nil {
			return "", err
		}
	}
	e.readGames()
	return g.ID, nil
}

// findKnown looks for the games the public list doesn't have.
func (e *Engine) findKnown() (out []FoundGame) {
	e.mu.Lock()
	hub := e.cfg.Hub
	e.mu.Unlock()
	g := builtins[0]
	for _, f := range e.detect(g, hub) {
		if files, err := listFiles(f.Path, g.Exclude); err == nil && len(files) > 0 {
			out = append(out, FoundGame{Name: g.Name, Path: f.Path, Saved: f.Saved, Files: len(files), Size: total(files), Procs: g.Procs, Leave: []string{}, From: f.Name})
		}
	}
	return
}

// inList says whether a game of that name is in the shared list already.
func (e *Engine) inList(name string) error {
	k, known := knownGame(name)
	for _, g := range e.games() {
		if strings.EqualFold(g.Name, name) || known && g.ID == k.ID {
			return fmt.Errorf("%s is already in the list.", g.Name)
		}
	}
	return nil
}

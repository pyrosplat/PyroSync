package main

import "strings"

// FoundGame is a row in the finder.
type FoundGame struct {
	Name  string   `json:"name"`
	Path  string   `json:"path"`
	Saved int64    `json:"saved"`
	Files int      `json:"files"`
	Size  int64    `json:"size"`
	Procs []string `json:"procs"`
	Leave []string `json:"leave"`
	Cloud bool     `json:"cloud"` // Steam already syncs it
	From  string   `json:"from"`  // which launcher, if a game has several
	Game  string   `json:"game"`  // already in the shared list, but not set up here
}

// notAdded drops folders that already sync here and points out games other devices share.
func (e *Engine) notAdded(found []FoundGame) []FoundGame {
	out := []FoundGame{}
next:
	for _, f := range found {
		for _, lg := range e.cfg.Games {
			if lg.Folder != "" && (inside(f.Path, lg.Folder) || inside(lg.Folder, f.Path)) {
				continue next
			}
		}
		if e.cfg.Hub != "" && !strings.HasPrefix(e.cfg.Hub, "smb://") && inside(f.Path, e.cfg.Hub) {
			continue
		}
		for _, g := range e.games() {
			if strings.EqualFold(g.Name, f.Name) {
				if lg := e.cfg.Games[g.ID]; lg != nil && lg.Folder != "" {
					continue next
				}
				f.Game = g.ID
			}
		}
		out = append(out, f)
	}
	return out
}

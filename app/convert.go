package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
)

// A converter lets a launcher with its own save format sync with devices that use the usual one. PyroSync keeps a
// copy in the usual format in its own folder and syncs that: history, conflicts and backups never see the other format.
// It is picked by the folder somebody chooses, so there is nothing to set up.
type converter struct {
	ID, Name, Game string
	// folder turns a chosen folder into the one to watch, if it belongs to this launcher.
	folder func(dir string) (string, bool)
	// files lists what the launcher has now, to notice changes without reading everything.
	files func(dir string) ([]FileInfo, error)
	// in brings what was played in the launcher into the usual format, out does the opposite. Both change only what differs.
	in, out func(dir, usual string) error
}

var converters = []converter{cnfConverter}

// converterFor finds the converter for a folder chosen for a game.
func converterFor(game, dir string) (*converter, string) {
	for i, c := range converters {
		if c.Game == game {
			if d, ok := c.folder(dir); ok {
				return &converters[i], d
			}
		}
	}
	return nil, dir
}

func (lg *LocalGame) converter() *converter {
	if i := slices.IndexFunc(converters, func(c converter) bool { return lg.Format != "" && c.ID == lg.Format }); i >= 0 {
		return &converters[i]
	}
	return nil
}

func (e *Engine) converted(id string) string { return filepath.Join(e.dir, "converted", id) }

// unwritten marks a download that reached the converted copy but not yet the launcher's own folder.
func (e *Engine) unwritten(id string) string { return e.converted(id) + ".unwritten" }

// root is the folder that holds a game's saves in the format that syncs.
func (e *Engine) root(g Game, lg *LocalGame) string {
	if lg.Format != "" {
		return e.converted(lg.at(g.ID))
	}
	return lg.Folder
}

// forgetConverted drops the converted copy. The launcher's own saves are not touched.
func (e *Engine) forgetConverted(id string) {
	os.RemoveAll(e.converted(id))
	os.Remove(e.unwritten(id))
	delete(e.convSig, id)
}

// convertIn brings the converted copy up to date with what the launcher saved.
func (e *Engine) convertIn(g Game, lg *LocalGame, isRunning bool) error {
	if lg.Format == "" || e.quiet {
		return nil
	}
	c := lg.converter()
	if c == nil {
		return errors.New("This device's saves need a newer PyroSync.")
	}
	if _, err := os.Stat(e.unwritten(lg.at(g.ID))); err == nil { // a download was cut off: finish it, or the old saves would look new
		if isRunning {
			return errors.New("A download was cut off. Close the game so it can finish.")
		}
		if err := e.convertOut(g, lg); err != nil {
			return err
		}
	}
	files, err := c.files(lg.Folder)
	if err != nil {
		return err
	}
	sig := signature(files)
	if was, ok := e.convSig[lg.at(g.ID)]; ok && was == sig && isDir(e.converted(lg.at(g.ID))) {
		return nil
	}
	if err := os.MkdirAll(e.converted(lg.at(g.ID)), 0o755); err != nil {
		return err
	}
	if err := c.in(lg.Folder, e.converted(lg.at(g.ID))); err != nil {
		return err
	}
	e.convSig[lg.at(g.ID)] = sig
	return nil
}

func (e *Engine) convertOut(g Game, lg *LocalGame) error {
	c := lg.converter()
	if c == nil {
		return errors.New("This device's saves need a newer PyroSync.")
	}
	delete(e.convSig, lg.at(g.ID))
	if err := c.out(lg.Folder, e.converted(lg.at(g.ID))); err != nil {
		return err
	}
	if err := os.Remove(e.unwritten(lg.at(g.ID))); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// write makes this device's saves match a version, in the launcher's format too.
func (e *Engine) write(g Game, lg *LocalGame, s *Snapshot) error {
	if err := mirror(s, e.root(g, lg), g); err != nil || lg.Format == "" {
		return err
	}
	if err := os.WriteFile(e.unwritten(lg.at(g.ID)), nil, 0o644); err != nil {
		return err
	}
	return e.convertOut(g, lg)
}

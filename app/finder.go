//go:build !android

package main

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// The list of save locations comes from the Ludusavi manifest (MIT), which is compiled from PCGamingWiki.
// tools/games.py trims it. It is only ever read here; nothing about this device is sent anywhere.
//
//go:embed data/games.json.gz
var gameList []byte

type listed struct {
	Name  string   `json:"n"`
	Steam []int64  `json:"i"`
	Cloud bool     `json:"c"`
	Dirs  []string `json:"d"`
	Exes  []string `json:"x"`
	Saves []string `json:"s"` // first letter: w Windows, l Linux, a any
	Conf  []string `json:"o"`
}

// place is one set of user folders: this device's own, or the ones inside a Windows prefix on Linux.
type place struct {
	os    byte
	roots map[string][]string
}

type steamInfo struct {
	installed map[int64]bool
	dirs      map[string][]string // install folder name, lower case
	cloud     map[int64]bool      // apps with Steam Cloud data here
}

type finder struct {
	lists map[string][]os.DirEntry
	steam steamInfo
	where []place
}

func (f *finder) dir(p string) []os.DirEntry {
	l, ok := f.lists[p]
	if !ok {
		l, _ = os.ReadDir(p)
		f.lists[p] = l
	}
	return l
}

var holder = regexp.MustCompile(`<\w+>`)

// expand follows a pattern below a folder, ignoring case, and returns what exists.
func (f *finder) expand(root, rest string) []string {
	at := []string{root}
	for _, part := range strings.Split(strings.ToLower(holder.ReplaceAllString(rest, "*")), "/") {
		var next []string
		for _, d := range at {
			for _, x := range f.dir(d) {
				if ok, _ := path.Match(part, strings.ToLower(x.Name())); ok && len(next) < 200 {
					next = append(next, filepath.Join(d, x.Name()))
				}
			}
		}
		if at = next; len(at) == 0 {
			break
		}
	}
	return at
}

// saveDir is the folder to sync for a pattern: everything before the first part that varies.
func saveDir(rest string) string {
	parts := strings.Split(rest, "/")
	for i, p := range parts {
		if strings.ContainsAny(p, "*?[<") {
			return strings.Join(parts[:i], "/")
		}
	}
	return rest
}

var tooWide = map[string]bool{"": true, ".": true, "my games": true, "saved games": true, "packages": true, ".config": true, ".local": true, ".local/share": true, "documents": true, "appdata": true, "library": true}

type hit struct{ root, dir string } // dir is below root, with slashes

func (f *finder) look(g listed, patterns []string) (out []hit) {
	for _, p := range patterns {
		end := strings.IndexByte(p, '>')
		kind, rest := p[2:end], p[end+2:]
		var roots []string
		if kind == "base" {
			for _, d := range g.Dirs {
				roots = append(roots, f.steam.dirs[strings.ToLower(d)]...)
			}
		} else {
			for _, w := range f.where {
				if p[0] == 'a' || p[0] == w.os {
					roots = append(roots, w.roots[kind]...)
				}
			}
		}
		for _, r := range roots {
			for _, full := range f.expand(r, rest) {
				rel, err := filepath.Rel(r, full)
				if err != nil {
					continue
				}
				// Cut the found path where the pattern starts to vary; a plain file gives its folder.
				dir := filepath.ToSlash(rel)
				if n := strings.Count(saveDir(rest), "/") + 1; saveDir(rest) == "" {
					dir = ""
				} else if saveDir(rest) != rest {
					dir = strings.Join(strings.Split(dir, "/")[:n], "/")
				} else if !isDir(full) {
					dir = path.Dir(dir)
				}
				if h := (hit{r, dir}); !tooWide[strings.ToLower(dir)] && !slices.Contains(out, h) {
					out = append(out, h)
				}
			}
		}
	}
	return
}

// join drops folders inside others and swaps neighbours for the folder that holds them both.
func join(hits []hit) (out []hit) {
	for _, h := range hits {
		merged := false
		for i, o := range out {
			if o.root != h.root {
				continue
			}
			a, b, n := strings.Split(o.dir, "/"), strings.Split(h.dir, "/"), 0
			for n < len(a) && n < len(b) && strings.EqualFold(a[n], b[n]) {
				n++
			}
			if c := strings.Join(a[:n], "/"); !tooWide[strings.ToLower(c)] {
				out[i].dir, merged = c, true
				break
			}
		}
		if !merged {
			out = append(out, h)
		}
	}
	return
}

func (f *finder) search(games []listed) []FoundGame {
	out := []FoundGame{}
	seen := map[string]bool{}
	for _, g := range games {
		hits := join(f.look(g, g.Saves))
		if len(hits) == 0 {
			continue
		}
		cloud := false
		for _, id := range g.Steam {
			cloud = cloud || f.steam.cloud[id] || g.Cloud && f.steam.installed[id]
		}
		for _, h := range hits {
			dir := filepath.Join(h.root, filepath.FromSlash(h.dir))
			key := dir
			if r, err := filepath.EvalSymlinks(dir); err == nil {
				key = r
			}
			files, err := listFiles(dir, nil)
			if err != nil || len(files) == 0 || seen[key+"\x00"+g.Name] {
				continue
			}
			seen[key+"\x00"+g.Name] = true
			x := FoundGame{Name: g.Name, Path: dir, Files: len(files), Size: total(files), Procs: g.Exes, Cloud: cloud, Leave: []string{}}
			for _, p := range f.settings(g, dir) {
				if !slices.Contains(x.Leave, p) && len(without(files, append(slices.Clone(x.Leave), p))) > 0 {
					x.Leave = append(x.Leave, p)
				}
			}
			x.Saved = newest(without(files, x.Leave))
			out = append(out, x)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Cloud != out[j].Cloud {
			return out[j].Cloud
		}
		return out[i].Saved > out[j].Saved
	})
	return out
}

// settings names the files in a save folder that the list calls settings, not saves.
func (f *finder) settings(g listed, dir string) (out []string) {
	for _, p := range g.Conf {
		end := strings.IndexByte(p, '>')
		kind, rest := p[2:end], p[end+2:]
		var roots []string
		if kind == "base" {
			for _, d := range g.Dirs {
				roots = append(roots, f.steam.dirs[strings.ToLower(d)]...)
			}
		}
		for _, w := range f.where {
			roots = append(roots, w.roots[kind]...)
		}
		for _, r := range roots {
			if !inside(dir, r) {
				continue
			}
			for _, full := range f.expand(r, rest) {
				rel, err := filepath.Rel(dir, full)
				if err != nil || rel == "." || !filepath.IsLocal(rel) || slices.ContainsFunc(g.Saves, func(s string) bool {
					return strings.HasPrefix(strings.ToLower(s[1:]), strings.ToLower("<"+kind+">/"+rest))
				}) {
					continue
				}
				if rel = regexp.MustCompile(`[*?\[\]\\,]`).ReplaceAllString(filepath.ToSlash(rel), "?"); !strings.Contains(rel, "/") {
					rel = "/" + rel
				}
				out = append(out, rel)
			}
		}
	}
	return
}

func userFolders(home string, os_ byte) place {
	j := func(p string) string { return filepath.Join(home, filepath.FromSlash(p)) }
	return place{os_, map[string][]string{"home": {home}, "winAppData": {j("AppData/Roaming")}, "winLocalAppData": {j("AppData/Local")},
		"winLocalAppDataLow": {j("AppData/LocalLow")}, "winDocuments": {j("Documents")}}}
}

func newFinder(home string) *finder {
	f := &finder{lists: map[string][]os.DirEntry{}, steam: steamInfo{map[int64]bool{}, map[string][]string{}, map[int64]bool{}}}
	env := func(k, other string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return other
	}
	if runtime.GOOS == "windows" {
		p := userFolders(home, 'w')
		p.roots["winAppData"] = []string{env("APPDATA", p.roots["winAppData"][0])}
		p.roots["winLocalAppData"] = []string{env("LOCALAPPDATA", p.roots["winLocalAppData"][0])}
		p.roots["winPublic"] = []string{env("PUBLIC", `C:\Users\Public`)}
		p.roots["winProgramData"] = []string{env("ProgramData", `C:\ProgramData`)}
		for _, d := range []string{documents(), filepath.Join(env("OneDrive", filepath.Join(home, "OneDrive")), "Documents")} {
			if d != "" && !slices.ContainsFunc(p.roots["winDocuments"], func(x string) bool { return strings.EqualFold(x, d) }) {
				p.roots["winDocuments"] = append(p.roots["winDocuments"], d)
			}
		}
		f.where = []place{p}
	} else {
		f.where = []place{{'l', map[string][]string{"home": {home}, "xdgData": {env("XDG_DATA_HOME", home+"/.local/share")}, "xdgConfig": {env("XDG_CONFIG_HOME", home+"/.config")}}}}
		seen := map[string]bool{}
		for _, prefix := range winePrefixes(home) {
			for _, c := range []string{prefix + "/pfx/drive_c", prefix + "/drive_c"} {
				real, err := filepath.EvalSymlinks(c)
				if err != nil || seen[real] {
					continue
				}
				seen[real] = true
				for _, u := range f.dir(c + "/users") {
					if u.IsDir() && u.Name() != "Public" {
						p := userFolders(c+"/users/"+u.Name(), 'w')
						p.roots["winPublic"], p.roots["winProgramData"] = []string{c + "/users/Public"}, []string{c + "/ProgramData"}
						f.where = append(f.where, p)
					}
				}
			}
		}
	}
	f.readSteam(steamFolders(home))
	for _, d := range startPlaces() {
		for _, sub := range []string{"Games", "GOG Games", "Epic Games", "Program Files/Epic Games", "Program Files (x86)/GOG Galaxy/Games", "Games/Heroic"} {
			f.addInstalls(filepath.Join(d, filepath.FromSlash(sub)))
		}
	}
	return f
}

func (f *finder) addInstalls(dir string) {
	for _, x := range f.dir(dir) {
		if x.IsDir() {
			k, p := strings.ToLower(x.Name()), filepath.Join(dir, x.Name())
			if !slices.Contains(f.steam.dirs[k], p) {
				f.steam.dirs[k] = append(f.steam.dirs[k], p)
			}
		}
	}
}

var libraryPath = regexp.MustCompile(`"path"\s+"((?:[^"\\]|\\.)*)"`)

func (f *finder) readSteam(steams []string) {
	libs := []string{}
	add := func(p string) {
		if r, err := filepath.EvalSymlinks(p); err == nil && !slices.Contains(libs, r) {
			libs = append(libs, r)
		}
	}
	for _, s := range steams {
		add(s)
		b, _ := os.ReadFile(filepath.Join(s, "steamapps", "libraryfolders.vdf"))
		for _, m := range libraryPath.FindAllStringSubmatch(string(b), -1) {
			add(strings.ReplaceAll(m[1], `\\`, `\`))
		}
		for _, u := range f.dir(filepath.Join(s, "userdata")) {
			for _, a := range f.dir(filepath.Join(s, "userdata", u.Name())) {
				if id, err := strconv.ParseInt(a.Name(), 10, 64); err == nil {
					if _, err := os.Stat(filepath.Join(s, "userdata", u.Name(), a.Name(), "remotecache.vdf")); err == nil {
						f.steam.cloud[id] = true
					}
				}
			}
		}
	}
	for _, l := range libs {
		for _, x := range f.dir(filepath.Join(l, "steamapps")) {
			if n, ok := strings.CutPrefix(x.Name(), "appmanifest_"); ok {
				if id, err := strconv.ParseInt(strings.TrimSuffix(n, ".acf"), 10, 64); err == nil {
					f.steam.installed[id] = true
				}
			}
		}
		f.addInstalls(filepath.Join(l, "steamapps", "common"))
	}
}

func readGameList() (out []listed, err error) {
	z, err := gzip.NewReader(bytes.NewReader(gameList))
	if err != nil {
		return nil, err
	}
	return out, json.NewDecoder(z).Decode(&out)
}

// findGames lists games with saves on this device. It adds nothing.
func (e *Engine) findGames() ([]FoundGame, error) {
	list, err := readGameList()
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	known := make(chan []FoundGame, 1)
	go func() { known <- e.findKnown() }()
	found := newFinder(home).search(list)
	found = append(<-known, found...)
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.notAdded(found), nil
}

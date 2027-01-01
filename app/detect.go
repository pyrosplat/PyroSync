package main

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const gtaTitle = "7952987A"

type Found struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Saved int64  `json:"saved"`
	Files int    `json:"files"`
}

// gtaSaves accepts a runner's data folder, its 7952987A folder or the saves folder inside.
func gtaSaves(p string) (string, bool) {
	for d := p; ; d = filepath.Dir(d) { // the saves folder, or something inside it
		if strings.EqualFold(filepath.Base(d), "saves") && strings.EqualFold(filepath.Base(filepath.Dir(d)), gtaTitle) {
			return d, isDir(filepath.Dir(d))
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	for _, t := range []string{p, filepath.Join(p, gtaTitle), filepath.Join(p, "data", gtaTitle), filepath.Join(p, "saves", gtaTitle)} {
		if strings.EqualFold(filepath.Base(t), gtaTitle) && isDir(t) {
			return filepath.Join(t, "saves"), true
		}
	}
	return "", false
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

const unknownRunner = "GTA VI runner"

func runnerName(p string) string {
	if strings.EqualFold(filepath.Base(p), "GameSave") {
		return cnfConverter.Name
	}
	l := strings.ToLower(p)
	for _, r := range [][2]string{{"larp-more-better", "Larp More Better"}, {"larpmorebetter", "Larp More Better"}, {"pengvin", "PengVIn"}, {"wingvin", "WingVIn"},
		{"arcg3", "VODKA-ARCG3"}, {"vodka-rdna", "vodka-rdna"}, {"vodka-continued", "Vodka Continued"}, {"vodka", "VODKA"}, {"revictory", "ReVIctory"},
		{"suspect", "Suspect"}, {"victory", "VIctory"}, {"darner", "Darner"}, {"tequila", "TEQUILA"}, {"coroq", "coroq"}, {"kelvaroq", "Kelvaroq"}, {"clancy", "Clancy"},
		{"palmline", "Palmline"}, {"leila", "Leila"}, {"justcity", "JustCity"}, {"larp", "LARP / VODKA"}} {
		if strings.Contains(l, r[0]) {
			return r[1]
		}
	}
	return unknownRunner
}

var noScan = map[string]bool{"windows": true, "$recycle.bin": true, "system volume information": true, "recovery": true, "winsxs": true,
	"node_modules": true, ".git": true, "proc": true, "sys": true, "dev": true, "temp": true, "cache": true, ".cache": true, "steamapps": true, "microsoft": true, "packages": true}

// findDirs looks for folders with one of these names, breadth first, within a depth and a deadline.
func findDirs(root string, depth int, end time.Time, name string) (out []string) {
	level := []string{root}
	for ; depth >= 0 && len(level) > 0; depth-- {
		var next []string
		for _, d := range level {
			if time.Now().After(end) {
				return
			}
			list, _ := os.ReadDir(d)
			for _, x := range list {
				if !x.IsDir() || noScan[strings.ToLower(x.Name())] {
					continue
				}
				full := filepath.Join(d, x.Name())
				if strings.EqualFold(x.Name(), name) {
					out = append(out, full)
					continue
				}
				next = append(next, full)
			}
		}
		level = next
	}
	return
}

// detect lists likely save folders for a built-in game, the one saved in last first.
func detect(g Game, hub string) []Found {
	home, _ := os.UserHomeDir()
	var paths []string
	switch g.ID {
	case "gta6":
		paths = detectGTA(home)
	case "d2r":
		paths = detectD2R(home)
	}
	out, seen := []Found{}, map[string]bool{}
	for _, p := range paths {
		key := p
		if r, err := filepath.EvalSymlinks(p); err == nil {
			key = r
		} else if g.ID == "gta6" {
			if r, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
				key = filepath.Join(r, "saves")
			}
		}
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if seen[key] || hub != "" && inside(p, hub) {
			continue
		}
		seen[key] = true
		files, _ := listFiles(p, g.Exclude)
		if c, d := converterFor(g.ID, p); c != nil {
			files, _ = c.files(d)
		}
		name := g.Name
		if g.ID == "gta6" {
			name = runnerName(p)
		}
		out = append(out, Found{p, name, newest(files), len(files)})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Saved > out[j].Saved })
	return out
}

func detectGTA(home string) (out []string) {
	add := func(data string) {
		if s, ok := gtaSaves(data); ok {
			out = append(out, s)
		}
	}
	if d := os.Getenv("LARP_DATA_DIR"); d != "" {
		add(d)
	}
	if d := cnfPlace(home); isDir(d) {
		out = append(out, d)
	}
	end := time.Now().Add(8 * time.Second)
	scan := func(root string, depth int) {
		for _, t := range findDirs(root, depth, end, gtaTitle) {
			out = append(out, filepath.Join(t, "saves"))
		}
	}
	if runtime.GOOS == "windows" {
		local, roaming := os.Getenv("LOCALAPPDATA"), os.Getenv("APPDATA")
		add(filepath.Join(local, "larp-more-better", "data")) // Americas Launcher
		add(filepath.Join(roaming, "app.skuza.vodka", "data"))
		add(filepath.Join(local, "larp", "data"))
		scan(local, 4)
		scan(roaming, 4)
		for _, d := range []string{"Downloads", "Desktop", "Documents", "Games"} {
			scan(filepath.Join(home, d), 5)
		}
		for _, d := range startPlaces() {
			scan(d, 4)
		}
		return
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(home, ".local", "share")
	}
	conf, _ := os.UserConfigDir()
	for _, p := range pengvinFolders(filepath.Join(conf, "PengVIn", "config.toml"), home) {
		add(p)
	}
	add(filepath.Join(data, "PengVIn", "saves"))
	add(filepath.Join(data, "vodka", "data"))
	add(filepath.Join(data, "larp", "data"))
	scan(data, 4)
	scan(home, 5)
	for _, d := range startPlaces()[1:] {
		if d != "/" {
			scan(d, 5)
		}
	}
	return
}

// pengvinFolders reads every "saves = ..." path in PengVIn's config (main and per profile).
func pengvinFolders(file, home string) (out []string) {
	b, _ := os.ReadFile(file)
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if k = strings.TrimSpace(k); !ok || k != "saves" && k != "paths.saves" {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) < 2 || v[0] != '"' && v[0] != '\'' {
			continue
		}
		q := strings.IndexByte(v[1:], v[0])
		if q < 1 {
			continue
		}
		v = v[1 : q+1]
		if r, ok := strings.CutPrefix(v, "~/"); ok {
			v = filepath.Join(home, r)
		}
		out = append(out, v)
	}
	return
}

func detectD2R(home string) (out []string) {
	const tail = "Saved Games/Diablo II Resurrected"
	if runtime.GOOS == "windows" {
		if p := filepath.Join(home, filepath.FromSlash(tail)); isDir(p) {
			out = append(out, p)
		}
		return
	}
	for _, p := range winePrefixes(home) {
		for _, mid := range []string{"/pfx/drive_c/users/*/", "/drive_c/users/*/"} {
			m, _ := filepath.Glob(p + mid + tail)
			out = append(out, m...)
		}
	}
	return
}

// winePrefixes lists the folders where Proton, Wine and launchers built on it keep Windows games' files.
func winePrefixes(home string) (prefixes []string) {
	flat := home + "/.var/app"
	for _, p := range []string{
		home + "/.local/share/Steam/steamapps/compatdata/*", home + "/.steam/steam/steamapps/compatdata/*",
		flat + "/com.valvesoftware.Steam/.local/share/Steam/steamapps/compatdata/*",
		"/run/media/*/*/steamapps/compatdata/*", "/run/media/*/*/SteamLibrary/steamapps/compatdata/*", "/var/mnt/*/SteamLibrary/steamapps/compatdata/*",
		home + "/.wine", home + "/Games/*", home + "/Games/*/*", home + "/Games/Heroic/Prefixes/*/*", home + "/.local/share/wineprefixes/*",
		home + "/.local/share/bottles/bottles/*", flat + "/com.usebottles.bottles/data/bottles/bottles/*",
		home + "/.local/share/lutris/prefixes/*",
	} {
		m, _ := filepath.Glob(p)
		prefixes = append(prefixes, m...)
	}
	return
}

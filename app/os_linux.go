package main

import (
	_ "embed"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// processes returns the lower-case names of everything running, including Windows games under Proton.
func processes() map[string]bool { return linuxProcs.list("/proc") }

var linuxProcs procWatch

// procWatch tells PengVIn's launcher from the game, which share one program name.
type procWatch struct {
	mu    sync.Mutex
	pids  string
	rss   int64
	since time.Time
}

const (
	gameMemory   = 5 << 29 // 2.5 GB: the game always needs more, a launcher window never does
	launcherRest = 30 * time.Second
)

// list adds "pengvin" while the game may be running, "pengvin (starting)" as well while that isn't certain yet,
// and only "pengvin (launcher)" once a launcher has been sitting there unchanged.
func (w *procWatch) list(root string) map[string]bool {
	out := map[string]bool{}
	list, _ := filepath.Glob(root + "/[0-9]*")
	home, _ := os.Readlink(root + "/self/ns/net")
	game, pids, rss := false, "", int64(0)
	for _, p := range list {
		names := map[string]bool{}
		if b, err := os.ReadFile(p + "/comm"); err == nil {
			names[strings.ToLower(strings.TrimSpace(string(b)))] = true
		}
		b, _ := os.ReadFile(p + "/cmdline")
		args := strings.Split(string(b), "\x00")
		for i, a := range args {
			a = strings.ToLower(a[strings.LastIndexAny(a, `/\`)+1:])
			if a != "" && (i == 0 || strings.HasSuffix(a, ".exe")) {
				names[a] = true
			}
		}
		if names["pengvin"] {
			delete(names, "pengvin")
			mem := memory(p)
			pids += filepath.Base(p) + " "
			rss += mem
			net, err := os.Readlink(p + "/ns/net")
			game = game || len(args) > 1 && args[1] == "run" || mem > gameMemory || err == nil && home != "" && net != home
		}
		for n := range names {
			out[n] = true
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if pids == "" {
		w.pids = ""
		return out
	}
	if diff := rss - w.rss; pids != w.pids || diff > 200<<20 || diff < -200<<20 {
		w.pids, w.rss, w.since = pids, rss, time.Now()
	}
	switch {
	case game:
		out["pengvin"] = true
		w.since = time.Now()
	case time.Since(w.since) < launcherRest:
		out["pengvin"], out["pengvin (starting)"] = true, true
	default:
		out["pengvin (launcher)"] = true
	}
	return out
}

func memory(proc string) int64 {
	b, _ := os.ReadFile(proc + "/statm")
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return 0
	}
	n, _ := strconv.ParseInt(f[1], 10, 64)
	return n * int64(os.Getpagesize())
}

func openWindow(url string) { exec.Command("xdg-open", url).Start() }

func unitFile() string {
	c, _ := os.UserConfigDir()
	return filepath.Join(c, "systemd", "user", "pyrosync.service")
}

func autorunOn() bool {
	c, _ := os.UserConfigDir()
	_, err := os.Lstat(filepath.Join(c, "systemd", "user", "default.target.wants", "pyrosync.service"))
	return err == nil
}

// setAutorun installs a user service, which also runs in Steam's Game Mode, and an app menu entry.
func setAutorun(on bool) error {
	if !on {
		return run("systemctl", "--user", "disable", "pyrosync.service")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	bin := filepath.Join(home, ".local", "bin", "pyrosync")
	if err := installTo(bin); err != nil {
		return err
	}
	unit := fmt.Sprintf("[Unit]\nDescription=PyroSync save sync\n\n[Service]\nExecStart=\"%s\" --background\nRestart=on-failure\n\n[Install]\nWantedBy=default.target\n", bin)
	os.MkdirAll(filepath.Dir(unitFile()), 0o755)
	if err := os.WriteFile(unitFile(), []byte(unit), 0o644); err != nil {
		return err
	}
	icon := iconFile(home)
	os.MkdirAll(filepath.Dir(icon), 0o755)
	os.WriteFile(icon, logo, 0o644)
	apps := filepath.Join(home, ".local", "share", "applications")
	os.MkdirAll(apps, 0o755)
	os.WriteFile(filepath.Join(apps, "pyrosync.desktop"), []byte(fmt.Sprintf(
		"[Desktop Entry]\nType=Application\nName=PyroSync\nComment=Sync game saves between devices\nExec=\"%s\"\nIcon=%s\nCategories=Game;Utility;\n", bin, icon)), 0o644)
	run("systemctl", "--user", "daemon-reload")
	return run("systemctl", "--user", "enable", "pyrosync.service")
}

//go:embed icons/logo.svg
var logo []byte

func iconFile(home string) string {
	return filepath.Join(home, ".local", "share", "icons", "hicolor", "scalable", "apps", "pyrosync.svg")
}

func run(name string, args ...string) error {
	if b, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %s", err, strings.TrimSpace(string(b)))
	}
	return nil
}

func installTo(dst string) error {
	src, err := os.Executable()
	if err != nil {
		return err
	}
	if src, err = filepath.EvalSymlinks(src); err != nil || src == dst {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(dst+".new", dst)
}

func startPlaces() []string {
	home, _ := os.UserHomeDir()
	out := []string{home}
	for _, p := range []string{"/run/media/*/*", "/var/mnt/*", "/mnt/*", "/media/*"} {
		m, _ := filepath.Glob(p)
		out = append(out, m...)
	}
	return append(out, "/")
}

// lookupLocal asks the system for names the plain DNS lookup misses, such as server.local.
func lookupLocal(host string) string {
	for _, n := range []string{host, host + ".local"} {
		b, _ := exec.Command("getent", "ahostsv4", n).Output()
		if f := strings.Fields(string(b)); len(f) > 0 {
			return f[0]
		}
	}
	return ""
}

func quietly(c *exec.Cmd) {}

// swap puts the new program in place and becomes it. The process number stays, so systemd doesn't notice.
func swap(fresh string) error {
	if err := os.Rename(fresh, thisProgram); err != nil {
		return err
	}
	args := []string{thisProgram}
	for _, a := range os.Args[1:] {
		if a != "--background" && a != "-background" && a != "-after-update" {
			args = append(args, a)
		}
	}
	return syscall.Exec(thisProgram, append(args, "-background", "-after-update"), os.Environ())
}

// hasService: the background service runs its own copy, so a newer download hands over to it.
func hasService() bool {
	home, err := os.UserHomeDir()
	return err == nil && thisProgram != filepath.Join(home, ".local", "bin", "pyrosync")
}

func startService() error { return run("systemctl", "--user", "restart", "pyrosync.service") }

// desktop connects notifications. Linux has no tray icon here; the app menu entry opens the window.
func desktop(e *Engine, url string) {
	if p, err := exec.LookPath("notify-send"); err == nil {
		icon := "folder-sync"
		if home, err := os.UserHomeDir(); err == nil && autorunOn() {
			icon = iconFile(home)
		}
		e.notify = func(title, text string) { exec.Command(p, "-a", "PyroSync", "-i", icon, title, text).Run() }
	}
}

func documents() string { return "" }

func steamFolders(home string) []string {
	return []string{home + "/.local/share/Steam", home + "/.steam/steam", home + "/.var/app/com.valvesoftware.Steam/.local/share/Steam"}
}

// lowPriority makes this thread give way to everything else, on the processor and the disk.
func lowPriority() {
	const ioprioSet, thread, bestEffortLast = 251, 1, 2<<13 | 7
	tid := syscall.Gettid()
	syscall.Setpriority(syscall.PRIO_PROCESS, tid, 15)
	if runtime.GOARCH == "amd64" {
		syscall.Syscall(ioprioSet, thread, uintptr(tid), bestEffortLast)
	}
}

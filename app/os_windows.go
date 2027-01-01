package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

// processes returns the lower-case names of everything running.
func processes() map[string]bool {
	out := map[string]bool{}
	h, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return out
	}
	defer syscall.CloseHandle(h)
	var p syscall.ProcessEntry32
	p.Size = uint32(unsafe.Sizeof(p))
	for err = syscall.Process32First(h, &p); err == nil; err = syscall.Process32Next(h, &p) {
		out[strings.ToLower(syscall.UTF16ToString(p.ExeFile[:]))] = true
	}
	return out
}

func hidden(name string, args ...string) *exec.Cmd {
	c := exec.Command(name, args...)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return c
}

// openWindow uses Edge's app mode, which looks like a normal window, or else the default browser.
func openWindow(url string) {
	for _, base := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles")} {
		edge := filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe")
		if _, err := os.Stat(edge); base != "" && err == nil {
			if exec.Command(edge, "--app="+url, "--window-size=1040,860").Start() == nil {
				return
			}
		}
	}
	hidden("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

const runKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`

func autorunOn() bool { return hidden("reg", "query", runKey, "/v", "PyroSync").Run() == nil }

func setAutorun(on bool) error {
	if !on {
		return hidden("reg", "delete", runKey, "/v", "PyroSync", "/f").Run()
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return hidden("reg", "add", runKey, "/v", "PyroSync", "/t", "REG_SZ", "/d", `"`+exe+`" --background`, "/f").Run()
}

func startPlaces() []string {
	out := []string{}
	for c := 'A'; c <= 'Z'; c++ {
		d := string(c) + `:\`
		if _, err := os.Stat(d); err == nil {
			out = append(out, d)
		}
	}
	return out
}

func lookupLocal(host string) string { return "" } // Windows already tries local names itself

func quietly(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}

// swap puts the new program in place and starts it. Windows lets a running program be renamed, not overwritten.
func swap(fresh string) error {
	old := thisProgram + ".old"
	os.Remove(old)
	if err := os.Rename(thisProgram, old); err != nil {
		return err
	}
	err := os.Rename(fresh, thisProgram)
	if err == nil {
		args := []string{}
		for _, a := range os.Args[1:] {
			if a != "--background" && a != "-background" && a != "-after-update" {
				args = append(args, a)
			}
		}
		if err = exec.Command(thisProgram, append(args, "-background", "-after-update")...).Start(); err == nil {
			removeTray()
			os.Exit(0)
		}
		os.Rename(thisProgram, fresh)
	}
	os.Rename(old, thisProgram)
	return err
}

func hasService() bool    { return false }
func startService() error { return nil }

func regValue(key, name string) string {
	b, _ := hidden("reg", "query", key, "/v", name).Output()
	for _, l := range strings.Split(string(b), "\n") {
		if _, v, ok := strings.Cut(l, "REG_SZ"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// documents is where Windows really keeps Documents, which may be OneDrive.
func documents() string {
	return regValue(`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Shell Folders`, "Personal")
}

func steamFolders(home string) (out []string) {
	if p := regValue(`HKCU\Software\Valve\Steam`, "SteamPath"); p != "" {
		out = append(out, filepath.FromSlash(p))
	}
	return append(out, filepath.Join(os.Getenv("ProgramFiles(x86)"), "Steam"))
}

// lowPriority makes this thread give way to everything else.
func lowPriority() {
	k := syscall.NewLazyDLL("kernel32.dll")
	const lowest = -2
	n := lowest
	t, _, _ := k.NewProc("GetCurrentThread").Call()
	k.NewProc("SetThreadPriority").Call(t, uintptr(n))
}

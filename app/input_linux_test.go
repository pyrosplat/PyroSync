package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPengvinLauncherIsNotTheGame(t *testing.T) {
	root := t.TempDir()
	proc := func(pid int, mb int, net string, args ...string) {
		d := filepath.Join(root, fmt.Sprint(pid))
		os.RemoveAll(d)
		os.MkdirAll(d+"/ns", 0o755)
		cmd := ""
		for _, a := range args {
			cmd += a + "\x00"
		}
		os.WriteFile(d+"/comm", []byte("pengvin\n"), 0o644)
		os.WriteFile(d+"/cmdline", []byte(cmd), 0o644)
		os.WriteFile(d+"/statm", []byte(fmt.Sprintf("9 %d 0", mb<<20/os.Getpagesize())), 0o644)
		os.Symlink(net, d+"/ns/net")
	}
	os.MkdirAll(root+"/self/ns", 0o755)
	os.Symlink("net:[1]", root+"/self/ns/net")
	var w procWatch
	want := func(what string, game, starting, launcher bool) {
		t.Helper()
		o := w.list(root)
		if o["pengvin"] != game || o["pengvin (starting)"] != starting || o["pengvin (launcher)"] != launcher {
			t.Fatal(what, o)
		}
	}
	want("nothing", false, false, false)
	proc(10, 300, "net:[1]", "/home/me/.local/share/PengVIn/current/pengvin")
	want("just opened", true, true, false)
	w.since = time.Now().Add(-time.Minute)
	want("resting launcher", false, false, true)
	proc(11, 200, "net:[1]", "/x/pengvin", "run", "--game", "/games/gta")
	want("game by command", true, false, false)
	os.RemoveAll(root + "/11")
	want("game closed, launcher stays", true, true, false)
	w.since = time.Now().Add(-time.Minute)
	want("resting again", false, false, true)
	proc(12, 200, "net:[2]", "/x/pengvin", "host")
	want("game by its own network", true, false, false)
	os.RemoveAll(root + "/12")
	proc(10, 6000, "net:[1]", "/x/pengvin")
	want("game inside the launcher, by memory", true, false, false)
}

func TestInputDevices(t *testing.T) {
	got := inputDevices(`I: Bus=0003
N: Name="Microsoft X-Box 360 pad 0"
H: Handlers=event5 js0

N: Name="Sony DualSense Motion Sensors"
H: Handlers=event6 js1

N: Name="Logitech Mouse"
H: Handlers=mouse0 event3

N: Name="Power Button"
H: Handlers=kbd event0
`)
	if len(got) != 2 || !got["event5"] || got["event3"] {
		t.Fatal(got)
	}
	xbox, sony, trigger := absRange{Min: -32768, Max: 32767}, absRange{Min: 0, Max: 255}, absRange{Min: 0, Max: 1023}
	for i, c := range []struct {
		kind, code uint16
		value      int32
		r          absRange
		want       bool
	}{{1, 0x130, 1, xbox, true}, {1, 0x130, 0, xbox, false}, {3, 0, 900, xbox, false}, {3, 1, -20000, xbox, true}, {3, 0, 131, sony, false},
		{3, 0, 20, sony, true}, {3, 2, 0, trigger, false}, {3, 5, 700, trigger, true}, {3, 0x10, -1, absRange{}, true}, {0, 0, 0, xbox, false}, {2, 0, 3, xbox, true}} {
		if moved(c.kind, c.code, c.value, c.r) != c.want {
			t.Fatal(i, c)
		}
	}
}

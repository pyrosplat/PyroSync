package main

import (
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Needs Samba, bound to loopback, with public shares: SMB_CONF=/path/smb.conf go test -run TestShare
func TestShare(t *testing.T) {
	conf := os.Getenv("SMB_CONF")
	if conf == "" {
		t.Skip("no SMB_CONF")
	}
	start := func() *exec.Cmd {
		c := exec.Command("smbd", "-F", "-s", conf)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1500 * time.Millisecond)
		return c
	}
	stop := func(c *exec.Cmd) { c.Process.Signal(os.Interrupt); c.Wait() }
	srv := start()
	defer func() { stop(srv) }()

	probe := device(t, "Probe", "", "d2r")
	for in, want := range map[string]string{"smb://127.0.0.1/nope": "no share called", `\\127.0.0.1\secure`: "Set the share's Security to Public",
		"smb://127.0.0.1/private": "Public", "smb://127.0.0.1:1/x": "Can't reach"} {
		err := probe.setHub(in)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", in, err)
		}
	}
	a, b := device(t, "A", "127.0.0.1", "gta6"), device(t, "B", `\\127.0.0.1\pyrosync`, "gta6")
	if a.cfg.Hub != "smb://127.0.0.1/pyrosync" || b.cfg.Hub != a.cfg.Hub {
		t.Fatal(a.cfg.Hub, b.cfg.Hub)
	}
	big := strings.Repeat("0123456789abcdef", 1<<19) // 8 MB
	a.put(slot+"v1/0", big)
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	b.has(slot+"v1/0", big)
	b.put(slot+"v2/0", "two")
	b.del(slot + "v1")

	stop(srv)
	b.sync("gta6", "offline")
	if !strings.Contains(b.state.HubError, "Can't reach 127.0.0.1") {
		t.Fatal(b.state.HubError)
	}
	srv = start()
	time.Sleep(3 * time.Second)
	b.sync("gta6", "held")
	b.ok(b.answerHeld("gta6", true))
	b.sync("gta6", "ok")
	a.sync("gta6", "ok") // its old connection is dead: must reconnect by itself
	a.has(slot+"v2/0", "two")

	a.put(slot+"v3/0", "a")
	b.put(slot+"v3/0", "b")
	a.sync("gta6", "ok")
	b.sync("gta6", "conflict")
	b.ok(b.resolve("gta6", "local"))
	a.sync("gta6", "ok")
	a.has(slot+"v3/0", "b")
	if len(a.state.Devices) != 2 {
		t.Fatal(a.state.Devices)
	}
	id, err := a.addGame("Other", "x.exe", "")
	a.ok(err)
	b.sync(id, "setup")
	a.dropGame(id)
	b.tick("")
	if len(b.games()) != 2 {
		t.Fatal(b.games())
	}
	for i := range 25 {
		a.put(slot+"v3/0", strings.Repeat("z", i+1))
		a.sync("gta6", "ok")
	}
	if all, _, _ := a.snapshots("gta6"); len(all) != keepNewest || len(heads(all)) != 1 {
		t.Fatal(len(all))
	}
	// the pause between looks must not cost a new connection each time
	conn := a.hub.(*share).conn
	time.Sleep(idleEvery + time.Second)
	a.tick("")
	if a.hub.(*share).conn != conn {
		t.Fatal("the connection was closed between two idle looks")
	}
	A, B := modDev(t, a), modDev(t, b)
	blob := make([]byte, 80<<20)
	rand.Read(blob)
	putIn(A, "D2RMM/hd.texture", string(blob))
	for i := range 300 {
		putIn(A, fmt.Sprintf("D2RMM/data/%d.txt", i), fmt.Sprint(i))
	}
	at := time.Now()
	a.mod("ok")
	up := time.Since(at)
	at = time.Now()
	b.mod("ok")
	t.Logf("80 MB and 300 files: %v up, %v down", up, time.Since(at))
	if tree(A) != tree(B) {
		t.Fatal("mods differ")
	}
	putIn(A, "D2RMM/hd.texture", string(blob[1:]))
	stop(srv)
	a.mod("offline")
	srv = start()
	time.Sleep(3 * time.Second)
	a.mod("ok")
	h, _ := b.modHistory("d2r")
	down := make(chan bool)
	go func(c *exec.Cmd) { time.Sleep(150 * time.Millisecond); stop(c); close(down) }(srv) // during the download
	b.modRun(false)
	if m := b.modState("d2r"); m.Status == "ok" {
		t.Log("the download was quicker than the cut")
	} else if x, _ := os.ReadFile(B + "/D2RMM/hd.texture"); len(x) != len(blob) {
		t.Fatal("a cut-off download changed the mods")
	}
	<-down
	srv = start()
	time.Sleep(3 * time.Second)
	b.mod("ok")
	if tree(A) != tree(B) || len(h) != 2 {
		t.Fatal("mods differ after reconnecting")
	}
	a.ok(a.deleteGame("gta6")) // deleting whole folders over the network
	b.tick("")
	if _, err := a.hub.Stat(gameDir("gta6")); err == nil || b.cfg.Games["gta6"] != nil {
		t.Fatal("not deleted", err)
	}
	if f := findShares("127.0.0.1", false); len(f) != 1 || f[0] != a.cfg.Hub { // named server: no scan
		t.Fatal(f)
	}
}

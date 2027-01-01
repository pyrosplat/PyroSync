package main

import (
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// farAway forwards to the share with a delay in each direction, like a VPN.
func farAway(t testing.TB, to string, each time.Duration) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	pipe := func(dst, src net.Conn) {
		type part struct {
			b  []byte
			at time.Time
		}
		c := make(chan part, 10000)
		go func() {
			for p := range c {
				time.Sleep(time.Until(p.at))
				dst.Write(p.b)
			}
			dst.Close()
		}()
		for {
			b := make([]byte, 64<<10)
			n, err := src.Read(b)
			if n > 0 {
				c <- part{b[:n], time.Now().Add(each)}
			}
			if err != nil {
				close(c)
				return
			}
		}
	}
	go func() {
		for {
			a, err := l.Accept()
			if err != nil {
				return
			}
			b, err := net.Dial("tcp", to)
			if err != nil {
				a.Close()
				continue
			}
			go pipe(a, b)
			go pipe(b, a)
		}
	}()
	return l.Addr().String()
}

// Away from home every request takes a round trip through a VPN. Needs SMB_CONF like TestShare.
func TestFarAway(t *testing.T) {
	conf := os.Getenv("SMB_CONF")
	if conf == "" {
		t.Skip("no SMB_CONF")
	}
	time.Sleep(2 * time.Second) // the server of another test may still be closing
	c := exec.Command("smbd", "-F", "-s", conf)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { c.Process.Signal(os.Interrupt); c.Wait() }()
	time.Sleep(1500 * time.Millisecond)
	a := device(t, "A", "127.0.0.1", "d2r")
	id, err := a.addGame("Other far", "o.exe", "")
	a.ok(err)
	a.ok(a.setFolder(id, t.TempDir()))
	for i := range 20 {
		a.put("Ham.d2s", strings.Repeat("x", 9000+i))
		a.sync("d2r", "ok")
		os.WriteFile(a.cfg.Games[id].Folder+"/s", []byte(strings.Repeat("s", 5000+i)), 0o644)
		a.sync(id, "ok")
	}
	dir := t.TempDir()
	first, err := newEngine(dir)
	a.ok(err)
	at := time.Now()
	a.ok(first.setHub("smb://" + farAway(t, "127.0.0.1:445", 40*time.Millisecond) + "/pyrosync"))
	if st := first.phone(); st.HubError != "" || len(st.Games) != 2 || st.Games[0].Count != 20 {
		t.Fatalf("%+v", st)
	}
	t.Log("very first look", time.Since(at).Round(10*time.Millisecond))
	at = time.Now()
	first.phone()
	if d := time.Since(at); d > 1500*time.Millisecond {
		t.Fatal("a refresh takes", d)
	} else {
		t.Log("refresh", d.Round(10*time.Millisecond))
	}
	a.put("Ham.d2s", "something new")
	a.watch["d2r"].files, a.watch["d2r"].sig = nil, ""
	a.ok(a.setCheck("d2r", false))
	a.sync("d2r", "ok")
	again, err := newEngine(dir)
	a.ok(err)
	at = time.Now()
	old := again.lastTime()
	if old == nil || !old.Old || len(old.Games) != 2 || time.Since(at) > 500*time.Millisecond {
		t.Fatal("shows nothing at once", old, time.Since(at))
	}
	st := again.phone()
	t.Log("launch: something after", 0, "s, up to date after", time.Since(at).Round(10*time.Millisecond))
	if st.Old || st.Games[0].Latest.ID == old.Games[0].Latest.ID || again.lastTime() != nil {
		t.Fatal("stuck on the old state")
	}
	if len(again.shown.Games) != 2 {
		t.Fatal("the widget has nothing to show")
	}
	at = time.Now()
	a.ok(removeAll(a.hub, "PyroSync")) // for the next test
	t.Log("removed in", time.Since(at).Round(10*time.Millisecond))
}

// A phone reading a file over a slow link must not stop a PC from replacing or removing it.
func TestReplaceWhileRead(t *testing.T) {
	conf := os.Getenv("SMB_CONF")
	if conf == "" {
		t.Skip("no SMB_CONF")
	}
	time.Sleep(2 * time.Second)
	c := exec.Command("smbd", "-F", "-s", conf)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { c.Process.Signal(os.Interrupt); c.Wait() }()
	time.Sleep(1500 * time.Millisecond)
	a, b := device(t, "A", "127.0.0.1", "d2r"), device(t, "B", "127.0.0.1", "d2r")
	write := func(name, text string) {
		f, err := a.hub.Create(name)
		a.ok(err)
		f.Write([]byte(text))
		a.ok(f.Close())
	}
	read := func(name string) string {
		f, err := b.hub.(*share).open(name)
		b.ok(err)
		defer f.Close()
		data, err := io.ReadAll(f)
		b.ok(err)
		return string(data)
	}
	a.ok(a.hub.MkdirAll("PyroSync/busy"))
	write("PyroSync/busy/x.txt", "old")
	held, err := b.hub.(*share).open("PyroSync/busy/x.txt") // never closed, like a phone that lost its connection
	b.ok(err)
	write("PyroSync/busy/x.tmp", "new")
	a.ok(a.hub.Rename("PyroSync/busy/x.tmp", "PyroSync/busy/x.txt"))
	if got := read("PyroSync/busy/x.txt"); got != "new" {
		t.Fatal(got)
	}
	if data, err := io.ReadAll(held); err != nil || string(data) != "old" {
		t.Fatal("the reader lost its file", string(data), err)
	}
	again, err := b.hub.(*share).open("PyroSync/busy/x.txt")
	b.ok(err)
	a.ok(a.hub.Remove("PyroSync/busy/x.txt"))
	held.Close()
	again.Close()
	a.ok(removeAll(a.hub, "PyroSync"))
}

// Answers fetched ahead of time must never hide a change made in between.
func TestForesight(t *testing.T) {
	s := &share{}
	f := &s.ahead
	f.on, f.began, f.seen, f.got = true, time.Now(), map[string]bool{}, map[string]*answer{}
	put := func(k string) {
		a := &answer{done: make(chan bool)}
		close(a.done)
		f.got[k] = a
	}
	put("dx")
	put("dy")
	if s.known("dx") == nil || s.known("dx") != nil {
		t.Fatal("an answer is good for one use")
	}
	s.changed()
	if s.known("dy") != nil {
		t.Fatal("used an answer from before a write")
	}
	put2 := map[string]*answer{"dz": {done: make(chan bool)}}
	f.got, f.began = put2, time.Now().Add(-time.Minute)
	if s.known("dz") != nil {
		t.Fatal("used an answer that is a minute old")
	}
	s.end()
	if len(f.next) != 3 || s.known("dx") != nil {
		t.Fatal(f.next)
	}
}

func TestWorkIsShown(t *testing.T) {
	a, _, _, _ := d2(t)
	a.put("Ham.d2s", "1")
	a.sync("d2r", "ok")
	if w := a.nowState().Work; len(w) != 1 || w[0].What != "up" || w[0].Game != "Diablo II: Resurrected" {
		t.Fatal(w)
	}
	a.work.ended = time.Now().Add(-time.Minute)
	a.setModState("d2r", func(m *ModState) { m.Folder, m.Status, m.Percent = "x", "getting", 40 })
	if w := a.nowState().Work; len(w) != 1 || w[0].What != "mods-down" || w[0].Percent != 40 {
		t.Fatal(w)
	}
}

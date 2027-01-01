package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func phoneOn(t *testing.T, hub string) *Engine {
	p, err := newEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p.cfg.Device = "Phone"
	if err := p.setHub(hub); err != nil {
		t.Fatal(err)
	}
	return p
}

func gta(t *testing.T, p *Engine, want string) PhoneGame {
	t.Helper()
	st := p.phone()
	if st.HubError != "" || st.Games[0].Status != want {
		t.Fatalf("phone: %s %q (%s), want %q", st.HubError, st.Games[0].Status, st.Games[0].Detail, want)
	}
	return st.Games[0]
}

func TestPhoneSettlesConflict(t *testing.T) {
	for _, pick := range []string{"Desktop", "Laptop"} {
		a, b, c, hub := three(t)
		p := phoneOn(t, hub)
		gta(t, p, "empty")
		a.put(slot+"v1/0", "one")
		for _, d := range []*dev{a, b, c} {
			d.sync("gta6", "ok")
		}
		gta(t, p, "ok")
		a.put(slot+"v1/0", "desktop")
		b.put(slot+"v1/0", "laptop")
		a.sync("gta6", "ok")
		b.sync("gta6", "conflict")
		b.sync("gta6", "conflict")
		all, _, _ := a.snapshots("gta6")
		if len(all) != 3 || len(heads(all)) != 1 || len(waiting(all)) != 1 {
			t.Fatal("the other side should be shared once", len(all))
		}
		a.sync("gta6", "ok") // others carry on as before
		c.sync("gta6", "ok")
		g := gta(t, p, "conflict")
		if len(g.Choices) != 2 {
			t.Fatalf("%+v", g.Choices)
		}
		al, err := p.alerts()
		if err != nil || al[0].Kind != "conflict" {
			t.Fatal(al, err)
		}
		if p.promote("gta6", "nope", "kept") == nil {
			t.Fatal("accepted a version that isn't there")
		}
		for _, x := range g.Choices {
			if x.Device == pick {
				b.ok(p.promote("gta6", x.ID, "kept"))
			}
		}
		for _, d := range []*dev{b, a, c} {
			d.sync("gta6", "ok")
			d.has(slot+"v1/0", strings.ToLower(pick))
		}
		gta(t, p, "ok")
		// carrying on afterwards needs no more questions
		b.put(slot+"v1/0", "next")
		b.sync("gta6", "ok")
		a.sync("gta6", "ok")
		a.has(slot+"v1/0", "next")
	}
}

func TestPhoneNeverOverwritesUnsharedProgress(t *testing.T) {
	a, b, _, hub := three(t)
	p := phoneOn(t, hub)
	a.put(slot+"v1/0", "one")
	a.sync("gta6", "ok")
	first := a.cfg.Games["gta6"].Base
	b.sync("gta6", "ok")
	a.put(slot+"v1/0", "two")
	a.sync("gta6", "ok")
	b.sync("gta6", "ok")
	b.put(slot+"v1/0", "new on laptop") // not uploaded yet when the phone goes back
	b.ok(p.promote("gta6", first, "restored"))
	a.sync("gta6", "ok")
	a.has(slot+"v1/0", "one")
	b.sync("gta6", "conflict")
	b.has(slot+"v1/0", "new on laptop")
	// playing: the choice waits until the game closes
	a.run["vodka.exe"] = true
	b.ok(b.resolve("gta6", "local"))
	if g := a.sync("gta6", "behind"); !g.Running {
		t.Fatal("not running")
	}
	a.has(slot+"v1/0", "one")
	if d := gta(t, p, "ok"); !d.Devices[1].Running && !d.Devices[0].Running && !d.Devices[len(d.Devices)-1].Running {
		t.Fatalf("%+v", d.Devices)
	}
	a.run["vodka.exe"] = false
	a.sync("gta6", "ok")
	a.has(slot+"v1/0", "new on laptop")
}

func TestTwoWaitingDevices(t *testing.T) {
	a, b, c, hub := three(t)
	p := phoneOn(t, hub)
	a.put(slot+"v1/0", "one")
	for _, d := range []*dev{a, b, c} {
		d.sync("gta6", "ok")
	}
	a.put(slot+"v1/0", "A")
	b.put(slot+"v1/0", "B")
	c.put(slot+"v1/0", "C")
	a.sync("gta6", "ok")
	b.sync("gta6", "conflict")
	c.sync("gta6", "conflict")
	g := gta(t, p, "conflict")
	if len(g.Choices) != 3 {
		t.Fatalf("%+v", g.Choices)
	}
	for _, x := range g.Choices {
		if x.Device == "Handheld" {
			a.ok(p.promote("gta6", x.ID, "kept"))
		}
	}
	for _, d := range []*dev{a, b, c} {
		d.sync("gta6", "ok")
		d.has(slot+"v1/0", "C")
	}
}

func TestPinsAndLog(t *testing.T) {
	a, b, _, hub := three(t)
	p := phoneOn(t, hub)
	a.put(slot+"v1/0", "keep me")
	a.sync("gta6", "ok")
	first := a.cfg.Games["gta6"].Base
	a.ok(p.pin("gta6", first, true))
	if p.pin("gta6", "../../x", true) == nil {
		t.Fatal("pinned a path")
	}
	for i := range 30 {
		a.put(slot+"v1/0", string(rune('A'+i)))
		a.sync("gta6", "ok")
	}
	all, _, _ := a.snapshots("gta6")
	if len(all) != keepNewest+1 || all[0].ID != first {
		t.Fatal(len(all))
	}
	a.ok(p.promote("gta6", first, "restored"))
	b.sync("gta6", "ok")
	b.has(slot+"v1/0", "keep me")
	a.ok(p.pin("gta6", first, false))
	text := ""
	for _, l := range p.allLogs() {
		text += l.Device + ": " + l.Text + "\n"
	}
	for _, want := range []string{"Desktop: uploaded", "Laptop: downloaded newer saves from Desktop", "Phone: went back to"} {
		if !strings.Contains(text, want) {
			t.Fatal(want, "missing in\n", text)
		}
	}
}

func TestPhoneKey(t *testing.T) {
	h := phoneOn(t, t.TempDir()).viewerHandler("127.0.0.1:9", "0123456789abcdef")
	for key, want := range map[string]int{"": 403, "1": 403, "0123456789abcdef": 200} {
		r := httptest.NewRequest("POST", "/api/state", strings.NewReader("{}"))
		r.Host = "127.0.0.1:9"
		r.Header.Set("X-PyroSync", key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(key, w.Code)
		}
	}
}

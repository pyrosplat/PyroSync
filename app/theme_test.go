package main

import "testing"

func TestThemeIsShared(t *testing.T) {
	a, b, _, hub := d2(t)
	p := phoneOn(t, hub)
	a.ok(p.setTheme("vice"))
	for _, d := range []*dev{a, b} {
		d.tick("")
		if d.state.Theme != "vice" || d.theme() != "vice" {
			t.Fatal(d.state.Theme)
		}
	}
	a.ok(a.setTheme("frost"))
	b.tick("")
	if b.state.Theme != "frost" || p.phone().Theme != "frost" {
		t.Fatal(b.state.Theme)
	}
	// chosen while the share is out of reach: used here at once, shared later, not lost
	was := b.hub
	b.hub = folder{t.TempDir()}
	b.ok(b.setTheme("terminal"))
	b.tick("")
	if b.state.Theme != "terminal" {
		t.Fatal(b.state.Theme)
	}
	b.hub = was
	b.tick("")
	a.tick("")
	if a.state.Theme != "terminal" || b.cfg.ThemeNew {
		t.Fatal(a.state.Theme)
	}
	// changing other settings leaves it alone, and so does a name this version doesn't know
	a.ok(a.setShared(Shared{Keep: 20, Days: 30}))
	a.ok(writeJSON(a.hub, themeOnShare, sharedTheme{"from the future"}))
	b.tick("")
	if b.state.Theme != "terminal" || a.setTheme("nope") == nil {
		t.Fatal(b.state.Theme)
	}
}

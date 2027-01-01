package main

import (
	"bytes"
	"io"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"
)

// Away from home every question to the share takes a round trip through a VPN. So the questions one look asks are
// remembered, and the next look asks them all at once before it starts.

const atOnce = 16

type answer struct {
	done chan bool
	fi   fs.FileInfo
	list []fs.FileInfo
	data []byte
	err  error
}

type foresight struct {
	mu    sync.Mutex
	on    bool
	began time.Time
	asked []string // this look, in order
	seen  map[string]bool
	next  []string // what the last look asked
	got   map[string]*answer
}

// begin starts a look. The first question goes alone, so a server that is away is noticed once, not sixteen times.
func (s *share) begin() {
	f := &s.ahead
	f.mu.Lock()
	f.on, f.began, f.asked, f.seen, f.got = true, time.Now(), nil, map[string]bool{}, map[string]*answer{}
	keys := f.next
	answers := make([]*answer, len(keys))
	for i, k := range keys {
		answers[i] = &answer{done: make(chan bool)}
		f.got[k] = answers[i]
	}
	f.mu.Unlock()
	if len(keys) == 0 {
		return
	}
	go func() {
		run := func(i int) {
			k, a := keys[i], answers[i]
			defer close(a.done)
			switch name := k[1:]; k[0] {
			case 's':
				a.fi, a.err = s.stat(name)
			case 'd':
				a.list, a.err = s.readDir(name)
			case 'o':
				a.data, a.fi, a.err = s.readAll(name)
			}
		}
		run(0)
		inParallel(len(keys)-1, func(i int) { run(i + 1) })
	}()
}

func (s *share) end() {
	f := &s.ahead
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.on && len(f.asked) > 1 { // a look that ended at the first question teaches nothing
		f.next = f.asked
	}
	f.on, f.got = false, nil
}

// known gives the answer to a question that was asked ahead of time.
func (s *share) known(k string) *answer {
	f := &s.ahead
	f.mu.Lock()
	if !f.on {
		f.mu.Unlock()
		return nil
	}
	if !f.seen[k] {
		f.seen[k] = true
		f.asked = append(f.asked, k)
	}
	a := f.got[k]
	delete(f.got, k) // good for one use
	late := time.Since(f.began) > 10*time.Second
	f.mu.Unlock()
	if a == nil || late {
		return nil
	}
	<-a.done
	return a
}

// changed forgets the rest: after a write, everything is asked afresh.
func (s *share) changed() {
	s.ahead.mu.Lock()
	s.ahead.got = nil
	s.ahead.mu.Unlock()
}

func (s *share) readAll(name string) ([]byte, fs.FileInfo, error) {
	f, err := s.open(name)
	if err != nil {
		return nil, nil, err
	}
	defer func() { go f.Close() }() // nobody has to wait for that
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	b := make([]byte, fi.Size())
	n, err := f.ReadAt(b, 0)
	if err == io.EOF && n == len(b) || len(b) == 0 {
		err = nil
	}
	return b[:n], fi, err
}

type memFile struct {
	*bytes.Reader
	fi fs.FileInfo
}

func (m memFile) Close() error               { return nil }
func (m memFile) Stat() (fs.FileInfo, error) { return m.fi, nil }

func small(name string) bool { return strings.HasSuffix(name, ".json") }

// inParallel runs fn for 0..n-1, a few at a time.
func inParallel(n int, fn func(i int)) {
	var wg sync.WaitGroup
	slots := make(chan bool, atOnce)
	for i := range n {
		wg.Add(1)
		slots <- true
		go func() {
			defer func() { <-slots; wg.Done() }()
			fn(i)
		}()
	}
	wg.Wait()
}

// oneLook brackets the reading of the share for one look around.
func (e *Engine) oneLook() func() {
	s, ok := e.hub.(*share)
	if !ok {
		return func() {}
	}
	s.begin()
	return s.end
}

// quickOpen opens a zip on a server and reads its end and its start in one go each: that's where the list of files is.
func quickOpen(f readFile, size int64) io.ReaderAt {
	const piece = 64 << 10
	a := &ahead{r: f, buf: make([]byte, piece)}
	if size <= piece {
		a.buf = make([]byte, size)
		n, _ := f.ReadAt(a.buf, 0)
		a.n = n
		return &whole{a.buf[:n], a}
	}
	tail := make([]byte, piece)
	n, _ := f.ReadAt(tail, size-piece)
	return &ends{a, tail[:n], size - piece}
}

type whole struct {
	b    []byte
	rest io.ReaderAt
}

func (w *whole) ReadAt(p []byte, off int64) (int, error) {
	return bytes.NewReader(w.b).ReadAt(p, off)
}

type ends struct {
	*ahead
	tail []byte
	at   int64
}

func (e *ends) ReadAt(p []byte, off int64) (int, error) {
	if off >= e.at {
		return bytes.NewReader(e.tail).ReadAt(p, off-e.at)
	}
	if off+int64(len(p)) > e.at { // across the border: ask for exactly this
		return e.r.ReadAt(p, off)
	}
	return e.ahead.ReadAt(p, off)
}

// ---- what the phone remembers between launches

type phoneMemory struct {
	Hub      string                    `json:"hub"`
	Asked    []string                  `json:"asked"`
	Versions []remembered              `json:"versions"`
	Files    map[string]rememberedFile `json:"files"`
	State    *PhoneState               `json:"state"`
}

type remembered struct {
	File string    `json:"file"`
	Size int64     `json:"size"`
	Mod  int64     `json:"mod"`
	Snap *Snapshot `json:"snap"`
}

type rememberedFile struct {
	Size int64  `json:"size"`
	Mod  int64  `json:"mod"`
	Data string `json:"data"`
}

func (e *Engine) memoryFile() string { return filepath.Join(e.dir, "memory.json") }

// remember loads what the last run knew. Versions never change once written, so they need not be read again.
func (e *Engine) remember() {
	if e.recalled {
		return
	}
	e.recalled = true
	var m phoneMemory
	if readJSON(folder{}, e.memoryFile(), &m) != nil || m.Hub != e.cfg.Hub || m.Hub == "" {
		return
	}
	if s, ok := e.hub.(*share); ok {
		s.ahead.next = m.Asked
	}
	for _, v := range m.Versions {
		if v.Snap != nil {
			v.Snap.st, v.Snap.file, v.Snap.stored = e.hub, v.File, v.Size
			e.cache[v.File] = cached{v.Size, v.Mod, v.Snap}
		}
	}
	for n, f := range m.Files {
		e.files[n] = cachedJSON{f.Size, f.Mod, []byte(f.Data)}
	}
	e.before = m.State
}

// memorize saves it again when something changed.
func (e *Engine) memorize(st PhoneState) {
	if st.HubError != "" {
		return
	}
	cmp := st
	cmp.At = 0
	if e.stored != nil && reflect.DeepEqual(*e.stored, cmp) {
		return
	}
	e.stored = &cmp
	m := phoneMemory{Hub: e.cfg.Hub, State: &st, Files: map[string]rememberedFile{}}
	if s, ok := e.hub.(*share); ok {
		s.ahead.mu.Lock()
		m.Asked = s.ahead.next
		s.ahead.mu.Unlock()
	}
	for f, c := range e.cache {
		m.Versions = append(m.Versions, remembered{f, c.size, c.mod, c.snap})
	}
	for n, c := range e.files {
		m.Files[n] = rememberedFile{c.size, c.mod, string(c.data)}
	}
	writeJSON(folder{}, e.memoryFile(), m)
}

// ---- what is being copied right now

type Work struct {
	Game    string `json:"game"`
	What    string `json:"what"` // up, down, mods-up, mods-down, mods-check
	Percent int    `json:"percent"`
}

type working struct {
	Work
	on    bool
	ended time.Time
}

func (e *Engine) startWork(g Game, what string) func() {
	e.stateMu.Lock()
	e.work = working{Work: Work{Game: g.Name, What: what}, on: true}
	e.stateMu.Unlock()
	return func() {
		e.stateMu.Lock()
		e.work.on, e.work.ended = false, time.Now()
		e.stateMu.Unlock()
	}
}

// nowState is the state as of the last look, with the copying that goes on this moment.
func (e *Engine) nowState() State {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	st := e.state
	st.Work = []Work{}
	if e.work.Game != "" && (e.work.on || time.Since(e.work.ended) < 3*time.Second) { // small saves are gone in a blink
		st.Work = append(st.Work, e.work.Work)
	}
	st.Games = append([]GameState{}, st.Games...) // never null on the page
	for i := range st.Games {
		m, ok := e.mods.state[st.Games[i].ID]
		if !ok {
			continue
		}
		st.Games[i].Mods = &m
		if what := map[string]string{"sending": "mods-up", "getting": "mods-down", "checking": "mods-check"}[m.Status]; what != "" {
			st.Work = append(st.Work, Work{st.Games[i].Name, what, m.Percent})
		}
	}
	return st
}

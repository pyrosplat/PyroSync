// PyroSync keeps game saves the same on several devices. Created by PyroSplat.
package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

var version = "1.10.0"

//go:embed web/ui.html
var uiFile []byte

//go:embed web/play.html
var playFile []byte // the timeline and play time, shared with the phone

//go:embed web/themes.css
var themeFile []byte

func withPlay(b []byte) []byte {
	b = bytes.Replace(b, []byte("<!--play-->"), playFile, 1)
	return bytes.Replace(b, []byte("/*themes*/"), themeFile, 1)
}

var page = withPlay(uiFile)

func main() {
	background := flag.Bool("background", false, "start without opening the window")
	port := flag.Int("port", 47615, "local port for the window")
	dir := flag.String("viewer", "", "run as the phone app, keeping settings in this folder")
	check := flag.Bool("check", false, "with -viewer: print what needs attention and stop")
	showVersion := flag.Bool("version", false, "print the version and stop")
	after := flag.Bool("after-update", false, "wait for the old version to close")
	flag.Parse()
	if *dir != "" {
		if err := runViewer(*dir, *check); err != nil {
			fmt.Fprintln(os.Stderr, "PyroSync:", err)
			os.Exit(1)
		}
		return
	}
	if *showVersion {
		fmt.Println(version)
		return
	}
	addr := fmt.Sprintf("127.0.0.1:%d", *port)
	url := "http://" + addr
	l, err := net.Listen("tcp", addr)
	if err != nil {
		l = takeOver(addr, *after)
	}
	if l == nil { // the same or a newer version is already running: just show it
		if !*background {
			openWindow(url)
			time.Sleep(time.Second)
		}
		return
	}
	conf, err := os.UserConfigDir()
	if err == nil {
		var e *Engine
		if e, err = newEngine(filepath.Join(conf, "PyroSync")); err == nil {
			os.Remove(thisProgram + ".old")
			if autorunOn() {
				// Point start-up at this copy, and let the background service run it if there is one.
				if setAutorun(true) == nil && !*background && hasService() {
					l.Close()
					if startService() == nil {
						time.Sleep(2 * time.Second)
						openWindow(url)
						time.Sleep(time.Second)
						return
					}
					if l, err = net.Listen("tcp", addr); err != nil {
						fmt.Fprintln(os.Stderr, "PyroSync:", err)
						os.Exit(1)
					}
				}
			}
			e.state.Autorun = autorunOn()
			desktop(e, url)
			go e.modLoop()
			go e.watchPublished()
			go e.loop()
			if !*background {
				go openWindow(url)
			}
			err = http.Serve(l, e.handler(addr))
		}
	}
	fmt.Fprintln(os.Stderr, "PyroSync:", err)
	os.Exit(1)
}

// takeOver replaces an older PyroSync that is already running, or waits for one that is closing (after an update).
func takeOver(addr string, after bool) net.Listener {
	call := func(name string) (State, error) {
		var s State
		r, _ := http.NewRequest("POST", "http://"+addr+"/api/"+name, strings.NewReader("{}"))
		r.Header.Set("X-PyroSync", "1")
		res, err := (&http.Client{Timeout: 20 * time.Second}).Do(r)
		if err != nil {
			return s, err
		}
		defer res.Body.Close()
		return s, json.NewDecoder(res.Body).Decode(&s)
	}
	if !after {
		s, err := call("state")
		if err != nil || s.Version == "" || !newer(version, s.Version) {
			return nil
		}
		call("quit")
	}
	for range 60 {
		if l, err := net.Listen("tcp", addr); err == nil {
			return l
		}
		time.Sleep(500 * time.Millisecond)
	}
	return nil
}

func (e *Engine) servePage(b []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b := bytes.Replace(b, []byte(`data-theme="auto"`), []byte(`data-theme="`+e.theme()+`"`), 1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; img-src data:; frame-ancestors 'none'")
		w.Write(b)
	}
}

func apiOn(mux *http.ServeMux) func(string, func(map[string]string) (any, error)) {
	return func(name string, fn func(q map[string]string) (any, error)) {
		mux.HandleFunc("POST /api/"+name, func(w http.ResponseWriter, r *http.Request) {
			q := map[string]string{}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 10<<20)).Decode(&q); err != nil {
				http.Error(w, "bad request", 400)
				return
			}
			v, err := fn(q)
			w.Header().Set("Content-Type", "application/json")
			if err != nil {
				w.WriteHeader(422)
				v = map[string]string{"error": err.Error()}
			}
			json.NewEncoder(w).Encode(v)
		})
	}
}

func (e *Engine) handler(addr string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", e.servePage(page))
	mux.HandleFunc("POST /api/upload", e.upload)
	api := apiOn(mux)
	now := e.nowState
	then := func(err error, force string) (any, error) {
		e.tick(force)
		return now(), err
	}
	api("state", func(q map[string]string) (any, error) { e.seen(); return now(), nil })
	api("setup", func(q map[string]string) (any, error) {
		if n := strings.TrimSpace(q["device"]); n != "" {
			e.mu.Lock()
			e.cfg.Device = n[:min(len(n), 40)]
			err := e.save()
			e.mu.Unlock()
			if err != nil {
				return nil, err
			}
		}
		return then(e.setHubAs(q["hub"], q["user"], e.passFrom(q)), "")
	})
	api("find", func(q map[string]string) (any, error) { return findShares(namedServer(), q["search"] == "true"), nil })
	api("options", func(q map[string]string) (any, error) {
		if v, ok := q["manual"]; ok {
			e.mu.Lock()
			e.cfg.Manual = v == "true"
			err := e.save()
			e.mu.Unlock()
			if err != nil {
				return nil, err
			}
		}
		if v, ok := q["silent"]; ok {
			e.mu.Lock()
			e.cfg.Silent = v == "true"
			err := e.save()
			e.mu.Unlock()
			if err != nil {
				return nil, err
			}
		}
		if v, ok := q["autorun"]; ok {
			err := setAutorun(v == "true")
			e.stateMu.Lock()
			e.state.Autorun = autorunOn()
			e.stateMu.Unlock()
			if err != nil {
				return nil, fmt.Errorf("Couldn't change the start-up setting: %w", err)
			}
		}
		return then(nil, "")
	})
	api("copy", func(q map[string]string) (any, error) { return then(e.setCopy(q["path"]), "") })
	api("update", func(q map[string]string) (any, error) {
		e.mu.Lock()
		e.wantUpdate = true
		e.mu.Unlock()
		return then(nil, "")
	})
	api("setart", func(q map[string]string) (any, error) { return then(e.setArt(q["game"], q["from"]), "") })
	api("games", func(q map[string]string) (any, error) { return e.findGames() })
	api("held", func(q map[string]string) (any, error) {
		return then(e.answerHeld(q["game"], q["keep"] == "true"), q["game"])
	})
	api("mods", func(q map[string]string) (any, error) { return then(e.setMods(q["game"], q["path"]), "") })
	api("modpick", func(q map[string]string) (any, error) {
		return then(e.chooseMods(q["game"], q["what"], q["version"]), "")
	})
	api("modlist", func(q map[string]string) (any, error) { return e.modHistory(q["game"]) })
	api("detect", func(q map[string]string) (any, error) {
		e.mu.Lock()
		g, err := e.game(q["game"])
		hub := e.cfg.Hub
		e.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return detect(g, hub), nil
	})
	api("folder", func(q map[string]string) (any, error) {
		switch q["mode"] {
		case "add":
			return then(e.placeFolder(q["game"], "", q["path"], true), "")
		case "change":
			return then(e.placeFolder(q["game"], q["key"], q["path"], false), "")
		case "remove":
			return then(e.dropFolder(q["game"], q["key"]), "")
		}
		return then(e.setFolder(q["game"], q["path"]), "")
	})
	api("sync", func(q map[string]string) (any, error) { return then(nil, q["game"]) })
	api("resolve", func(q map[string]string) (any, error) { return then(e.resolve(q["game"], q["choice"]), "") })
	api("restore", func(q map[string]string) (any, error) { return then(e.restore(q["game"], q["version"]), "") })
	api("add", func(q map[string]string) (any, error) {
		id, err := e.addGame(q["name"], q["procs"], q["exclude"])
		if err != nil {
			return nil, err
		}
		if err := e.setFolder(id, q["path"]); err != nil {
			e.dropGame(id)
			return nil, err
		}
		return then(nil, "")
	})
	common(e, api)
	api("published", func(q map[string]string) (any, error) {
		v, err := e.checkPublished()
		if err != nil {
			return nil, err
		}
		return map[string]string{"version": v}, nil
	})
	api("browse", func(q map[string]string) (any, error) { return browse(q["path"]) })
	api("quit", func(q map[string]string) (any, error) {
		e.mu.Lock() // let any copying finish
		time.AfterFunc(300*time.Millisecond, func() { os.Exit(0) })
		return map[string]bool{"ok": true}, nil
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Other websites must not be able to press these buttons.
		_, port, _ := net.SplitHostPort(addr)
		if r.Host != addr && r.Host != "localhost:"+port || r.Method == "POST" && r.Header.Get("X-PyroSync") != "1" {
			http.Error(w, "forbidden", 403)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

type HistoryItem struct {
	ID      string `json:"id"`
	Device  string `json:"device"`
	Time    int64  `json:"time"`
	Saved   int64  `json:"saved"`
	Size    int64  `json:"size"`
	Label   string `json:"label"`
	Reason  string `json:"reason"`
	Current bool   `json:"current"`
	Backup  bool   `json:"backup"`
	Pinned  bool   `json:"pinned"`
	Name    string `json:"name"`
}

func (e *Engine) history(id string) (any, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.game(id); err != nil {
		return nil, err
	}
	out := []HistoryItem{}
	all, _, err := e.snapshots(id)
	if err != nil {
		return nil, err
	}
	pins, err := e.pinNames(id)
	if err != nil {
		return nil, err
	}
	hs := heads(all)
	slices.Reverse(all)
	for _, s := range all {
		if s.Reason == "waiting" && slices.ContainsFunc(all, func(x *Snapshot) bool { return !x.Aside && x.Hash == s.Hash }) {
			continue // it was picked, so it is already listed
		}
		name, pinned := pins[s.ID]
		out = append(out, HistoryItem{s.ID, s.from(), s.Time, s.Saved, s.Size, s.Label, s.Reason, slices.Contains(hs, s), false, pinned, name})
	}
	for _, s := range e.backups(id) {
		out = append(out, HistoryItem{s.ID, s.from(), s.Time, s.Saved, s.Size, s.Label, "", false, true, false, ""})
	}
	return out, nil
}

func browse(p string) (any, error) {
	type item struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	out := struct {
		Path   string `json:"path"`
		Parent string `json:"parent"`
		Items  []item `json:"items"`
	}{Items: []item{}}
	if p == "" {
		if home, err := os.UserHomeDir(); err == nil {
			out.Items = append(out.Items, item{"Home folder", home})
		}
		for _, d := range startPlaces() {
			if len(out.Items) == 0 || out.Items[0].Path != d {
				out.Items = append(out.Items, item{d, d})
			}
		}
		return out, nil
	}
	p = filepath.Clean(p)
	list, err := os.ReadDir(p)
	if err != nil {
		return nil, errors.New("Can't open that folder.")
	}
	out.Path = p
	if d := filepath.Dir(p); d != p {
		out.Parent = d
	}
	for _, d := range list {
		full := filepath.Join(p, d.Name())
		if d.IsDir() || d.Type()&os.ModeSymlink != 0 && isDir(full) {
			out.Items = append(out.Items, item{d.Name(), full})
		}
	}
	sort.Slice(out.Items, func(i, j int) bool { return strings.ToLower(out.Items[i].Name) < strings.ToLower(out.Items[j].Name) })
	return out, nil
}

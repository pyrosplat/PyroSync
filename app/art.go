package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

// Cover art. PCs look it up on Steam (or SteamGridDB with the person's own key) and keep the chosen picture
// on the share, so every device and the phone show the same one.

const maxArt = 6 << 20

var (
	steamStore = "https://store.steampowered.com"
	steamCDN   = "https://shared.akamai.steamstatic.com/store_item_assets/steam/apps"
	gridDB     = "https://www.steamgriddb.com/api/v2"
	web        = &http.Client{Timeout: 15 * time.Second}
)

type ArtHit struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Data string `json:"data"` // the picture itself, for showing in the window
	From string `json:"from"`
}

// useDNS is for the phone: Android gives programs like this one no list of name servers, so the app passes them in.
func useDNS(servers []string) {
	var ok []string
	for _, s := range servers {
		if ip := net.ParseIP(s); ip != nil {
			ok = append(ok, net.JoinHostPort(s, "53"))
		}
	}
	if len(ok) == 0 {
		return
	}
	next := new(atomic.Uint32)
	r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, network, ok[int(next.Add(1)-1)%len(ok)])
	}}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 10 * time.Second, Resolver: r}).DialContext
	web = &http.Client{Timeout: 15 * time.Second, Transport: t}
}

func artFile(id string) string { return gameDir(id) + "/art.img" }

func get(u, key string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	r.Header.Set("User-Agent", "PyroSync/"+version)
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := web.Do(r)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("the site answered %d", res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxArt+1))
	if err == nil && len(b) > maxArt {
		err = errors.New("That picture is over 6 MB.")
	}
	return b, err
}

// picture returns the image type, or "" if it isn't a picture we show.
func picture(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0xFF, 0xD8, 0xFF}):
		return "image/jpeg"
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case len(b) > 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp"
	}
	return ""
}

func dataURL(b []byte) string {
	if t := picture(b); t != "" {
		return "data:" + t + ";base64," + base64.StdEncoding.EncodeToString(b)
	}
	return ""
}

func plainName(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

func searchArt(term, key string) ([]ArtHit, error) {
	var hits []ArtHit
	var problem error
	if key != "" {
		var games struct {
			Data []struct {
				ID   int    `json:"id"`
				Name string `json:"name"`
			} `json:"data"`
		}
		b, err := get(gridDB+"/search/autocomplete/"+url.PathEscape(term), key)
		if err == nil {
			err = json.Unmarshal(b, &games)
		}
		problem = err
		for i, g := range games.Data {
			if i == 2 {
				break
			}
			var grids struct {
				Data []struct {
					URL   string `json:"url"`
					Thumb string `json:"thumb"`
				} `json:"data"`
			}
			if b, err := get(fmt.Sprintf("%s/grids/game/%d?dimensions=600x900&types=static&nsfw=false", gridDB, g.ID), key); err == nil && json.Unmarshal(b, &grids) == nil {
				for j, x := range grids.Data {
					if j == 6 {
						break
					}
					hits = append(hits, ArtHit{Name: g.Name, URL: x.URL, Data: x.Thumb, From: "SteamGridDB"})
				}
			}
		}
	}
	var found struct {
		Items []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
			Tiny string `json:"tiny_image"`
		} `json:"items"`
	}
	b, err := get(steamStore+"/api/storesearch/?l=english&cc=US&term="+url.QueryEscape(term), "")
	if err == nil {
		err = json.Unmarshal(b, &found)
	}
	if err != nil {
		problem = err
	}
	for i, x := range found.Items {
		if i == 6 {
			break
		}
		hits = append(hits, ArtHit{Name: x.Name, URL: fmt.Sprintf("%s/%d/library_600x900.jpg", steamCDN, x.ID), Data: x.Tiny, From: "Steam"})
	}
	// Fetch the previews. Newer Steam games may not have a cover at the usual address; the small store picture is used then.
	var wg sync.WaitGroup
	for i := range hits {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h := &hits[i]
			small := h.Data
			h.Data = ""
			first, second := small, ""
			if h.From == "Steam" {
				first, second = h.URL, small
			}
			if b, err := get(first, ""); err == nil {
				h.Data = dataURL(b)
			}
			if h.Data == "" && second != "" {
				if b, err := get(second, ""); err == nil {
					h.Data, h.URL = dataURL(b), second
				}
			}
		}()
	}
	wg.Wait()
	out := []ArtHit{}
	for _, h := range hits {
		if h.Data != "" {
			out = append(out, h)
		}
	}
	if len(out) == 0 && problem != nil {
		return nil, fmt.Errorf("Couldn't search for covers: %w", problem)
	}
	return out, nil
}

// setArt stores a cover from a web address or from a picture on this device ("data:..."). Empty removes it.
func (e *Engine) setArt(id, from string) error {
	var b []byte
	var err error
	switch {
	case from == "":
	case strings.HasPrefix(from, "data:"):
		_, enc, _ := strings.Cut(from, "base64,")
		b, err = base64.StdEncoding.DecodeString(enc)
	case strings.HasPrefix(from, "https://") || strings.HasPrefix(from, steamCDN):
		b, err = get(from, "")
	default:
		err = errors.New("Use a web address that starts with https://")
	}
	if err != nil {
		return err
	}
	if from != "" && picture(b) == "" {
		return errors.New("That isn't a JPG, PNG or WebP picture.")
	}
	if len(b) > maxArt {
		return errors.New("That picture is over 6 MB.")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if msg := e.hubErr(); msg != "" {
		return errors.New(msg)
	}
	if _, err := e.game(id); err != nil {
		return err
	}
	if from == "" {
		return e.hub.Remove(artFile(id))
	}
	if err := e.hub.MkdirAll(gameDir(id)); err != nil {
		return err
	}
	tmp := artFile(id) + ".pyrosync-tmp"
	f, err := e.hub.Create(tmp)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return e.hub.Rename(tmp, artFile(id))
}

func (e *Engine) art(id string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.game(id); err != nil {
		return "", err
	}
	v := e.artVersion(id)
	kept := filepath.Join(e.dir, "art", fmt.Sprintf("%s-%d", id, v))
	if _, far := e.hub.(*share); far && v != 0 {
		if b, err := os.ReadFile(kept); err == nil && len(b) > 0 {
			return dataURL(b), nil
		}
	}
	f, err := e.hub.Open(artFile(id))
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxArt+1))
	if err != nil {
		return "", err
	}
	if _, far := e.hub.(*share); far && v != 0 {
		old, _ := filepath.Glob(filepath.Join(e.dir, "art", id+"-*"))
		for _, o := range old {
			os.Remove(o)
		}
		os.MkdirAll(filepath.Dir(kept), 0o755)
		os.WriteFile(kept, b, 0o644)
	}
	return dataURL(b), nil
}

// artVersion changes when the cover does. 0 means there is none.
func (e *Engine) artVersion(id string) int64 {
	fi, err := e.hub.Stat(artFile(id))
	if err != nil {
		return 0
	}
	return fi.ModTime().Unix()
}

// firstArt looks once for the cover of each game this device syncs, and only takes an exact name match.
func (e *Engine) firstArt() {
	e.mu.Lock()
	var todo []Game
	if e.hubErr() == "" {
		for _, g := range e.games() {
			if lg := e.cfg.Games[g.ID]; lg != nil && !lg.Art {
				lg.Art = true
				if e.artVersion(g.ID) == 0 {
					todo = append(todo, g)
				}
			}
		}
		if len(todo) > 0 {
			e.save()
		}
	}
	e.mu.Unlock()
	for _, g := range todo {
		hits, _ := searchArt(g.Name, "")
		for _, h := range hits {
			if plainName(h.Name) == plainName(g.Name) && strings.Contains(h.URL, "600x900") {
				e.setArt(g.ID, h.URL)
				break
			}
		}
	}
}

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// New releases on GitHub: one PC fetches the zip and puts it in the updates folder on the share, and every device,
// phones included, updates from there. The zip has to pass the same signature check as one added by hand.

var (
	repo      = "pyrosplat/PyroSync"
	githubAPI = "https://api.github.com"
	gitClient = &http.Client{Timeout: 10 * time.Minute}
)

const publishedEvery = 6 * time.Hour

type asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

func githubGet(url string) (*http.Response, error) {
	r, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	r.Header.Set("User-Agent", "PyroSync/"+version)
	res, err := gitClient.Do(r)
	if err != nil {
		return nil, errors.New("Can't reach GitHub right now.")
	}
	if res.StatusCode != 200 {
		res.Body.Close()
		if res.StatusCode == 404 {
			return nil, errors.New("Nothing is published yet.")
		}
		return nil, fmt.Errorf("GitHub didn't answer as expected (%d). Try again later.", res.StatusCode)
	}
	return res, nil
}

// checkPublished fetches the latest release if it is newer than this program and than what the share has.
// It returns the version it added, or "" if there is nothing newer.
func (e *Engine) checkPublished() (string, error) {
	e.fetching.Lock()
	defer e.fetching.Unlock()
	res, err := githubGet(githubAPI + "/repos/" + repo + "/releases/latest") // leaves out drafts and pre-releases
	if err != nil {
		return "", err
	}
	var rel struct {
		Tag    string  `json:"tag_name"`
		Assets []asset `json:"assets"`
	}
	err = json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&rel)
	res.Body.Close()
	if err != nil {
		return "", errors.New("GitHub didn't answer as expected. Try again later.")
	}
	tag := strings.TrimPrefix(strings.ToLower(rel.Tag), "v")
	e.mu.Lock()
	msg := e.hubErr()
	best := version
	if msg == "" {
		if m, _ := e.newestUpdate(); m != nil && newer(m.Version, best) {
			best = m.Version
		}
	}
	e.mu.Unlock()
	if msg != "" {
		return "", errors.New(msg)
	}
	if !newer(tag, best) {
		return "", nil
	}
	for _, a := range rel.Assets {
		if !strings.EqualFold(a.Name, "PyroSync.zip") {
			continue
		}
		res, err := githubGet(a.URL)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		f, err := os.CreateTemp(e.dir, "upload-*.zip")
		if err != nil {
			return "", err
		}
		defer os.Remove(f.Name())
		n, err := io.Copy(f, io.LimitReader(res.Body, 300<<20))
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil || a.Size > 0 && n != a.Size {
			return "", errors.New("The download from GitHub was cut off. Try again later.")
		}
		return e.addUpdate(f.Name())
	}
	return "", fmt.Errorf("PyroSync %s is published, but its PyroSync.zip isn't there yet.", tag)
}

// watchPublished looks now and then, never while a game is open, and not at all when automatic updates are off.
func (e *Engine) watchPublished() {
	old, _ := filepath.Glob(filepath.Join(e.dir, "upload-*.zip")) // cut off by a shutdown
	for _, f := range old {
		os.Remove(f)
	}
	time.Sleep(time.Minute + rand.N(2*time.Minute)) // so PCs that start together don't all fetch it
	for {
		e.mu.Lock()
		skip := e.cfg.Hub == "" || e.cfg.Shared.NoAuto
		e.mu.Unlock()
		wait := 10 * time.Minute
		if !skip && !e.anyOpen() {
			wait = publishedEvery + rand.N(time.Hour)
			if _, err := e.checkPublished(); err != nil {
				wait = time.Hour
			}
		}
		time.Sleep(wait)
	}
}

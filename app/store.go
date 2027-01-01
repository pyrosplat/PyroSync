package main

import (
	"archive/zip"
	"bufio"
	"compress/flate"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
)

// A snapshot is one zip: snapshot.json plus files/<path>. It is written once and never edited, so
// several devices can add snapshots to the same shared folder without stepping on each other.

const (
	maxFiles = 20000
	maxBytes = 2 << 30
	maxChain = 3000
)

type FileInfo struct {
	Path string `json:"p"`
	Size int64  `json:"s"`
	Mod  int64  `json:"m"` // unix nanoseconds
	Hash string `json:"h"`
	In   string `json:"z,omitempty"` // mods only: the earlier zip that holds this file
}

type Snapshot struct {
	ID        string     `json:"id"`
	Game      string     `json:"game"`
	DeviceID  string     `json:"deviceId"`
	Device    string     `json:"device"`
	Time      int64      `json:"time"`  // unix seconds, when it was made
	Saved     int64      `json:"saved"` // unix seconds, newest file in it
	Seq       int        `json:"seq"`
	Hash      string     `json:"hash"`
	Size      int64      `json:"size"`
	Label     string     `json:"label"`
	Reason    string     `json:"reason"`
	Aside     bool       `json:"aside,omitempty"` // the side not chosen; kept for history only
	Ancestors []string   `json:"ancestors"`
	Files     []FileInfo `json:"files"`
	Place     string     `json:"place,omitempty"` // which of the device's folders it came from
	Via       string     `json:"via,omitempty"`   // and what that is called
	Exclude   []string   `json:"exclude"`         // what was left out when it was made

	st     storage
	file   string
	stored int64 // size of the zip
}

var snapName = regexp.MustCompile(`^\d{6}-\d{8}T\d{6}-[0-9a-f]{8}-[0-9a-f]{16}\.zip$`)

func newID(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

var alwaysSkip = []string{"desktop.ini", "thumbs.db", ".ds_store", "*.pyrosync-tmp", ".stfolder", ".stversions", "*.sync-conflict-*", "~syncthing~*", ".syncthing.*"}

func skipped(rel string, exclude []string) bool {
	for _, list := range [][]string{alwaysSkip, exclude} {
		for _, pat := range list {
			if matches(rel, pat) {
				return true
			}
		}
	}
	return false
}

// matches: a plain name or pattern counts anywhere in the save folder; one with a slash is a path from its top.
func matches(rel, pat string) bool {
	rel, pat = strings.ToLower(rel), strings.ToLower(strings.TrimSpace(pat))
	parts := strings.Split(rel, "/")
	if strings.Contains(pat, "/") {
		pat = strings.Trim(pat, "/")
		n := strings.Count(pat, "/") + 1
		if n > len(parts) {
			return false
		}
		ok, _ := path.Match(pat, strings.Join(parts[:n], "/"))
		return ok
	}
	for _, part := range parts {
		if ok, _ := path.Match(pat, part); ok {
			return true
		}
	}
	return false
}

// listFiles walks a save folder without reading file contents. A missing folder is an empty one.
func listFiles(root string, exclude []string) ([]FileInfo, error) {
	return listUpTo(root, exclude, maxFiles, maxBytes, "This folder is too big to be just saves (over 2 GB or 20,000 files). Choose the save folder itself.")
}

func listUpTo(root string, exclude []string, most int, bytes int64, tooBig string) ([]FileInfo, error) {
	var out []FileInfo
	var total int64
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if skipped(rel, exclude) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		total += fi.Size()
		if len(out) >= most || total > bytes {
			return errors.New(tooBig)
		}
		out = append(out, FileInfo{Path: rel, Size: fi.Size(), Mod: fi.ModTime().UnixNano()})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

func signature(files []FileInfo) string {
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s|%d|%d\n", f.Path, f.Size, f.Mod)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hashAll(root string, files []FileInfo) (string, error) {
	for i := range files {
		h, err := hashFile(filepath.Join(root, filepath.FromSlash(files[i].Path)))
		if err != nil {
			return "", err
		}
		files[i].Hash = h
	}
	return contentHash(files), nil
}

// contentHash ignores dates: the same saves copied by hand on two devices count as the same.
func contentHash(files []FileInfo) string {
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s\x00%s\n", f.Path, f.Hash)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func newest(files []FileInfo) int64 {
	var m int64
	for _, f := range files {
		m = max(m, f.Mod)
	}
	return m / 1e9
}

func total(files []FileInfo) int64 {
	var t int64
	for _, f := range files {
		t += f.Size
	}
	return t
}

// label names the newest save so two versions can be told apart: the character (D2R) or the title
// GTA VI writes in the plain header file ("1") of a story slot. Empty when there is nothing to show.
func label(root, game string, files []FileInfo) string {
	var best *FileInfo
	for i, f := range files {
		base := path.Base(f.Path)
		ok := game == "d2r" && strings.HasSuffix(strings.ToLower(base), ".d2s") ||
			game == "gta6" && base == "1" && f.Size == 0x128 && strings.Contains(f.Path, "/SARC")
		if ok && (best == nil || f.Mod > best.Mod) {
			best = &files[i]
		}
	}
	if best == nil {
		return ""
	}
	if game == "d2r" {
		b := path.Base(best.Path)
		return b[:len(b)-4]
	}
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(best.Path)))
	if err != nil || len(raw) < 0x124 {
		return ""
	}
	var u []uint16
	for i := 0x24; i < 0x124; i += 2 {
		c := binary.LittleEndian.Uint16(raw[i:])
		if c == 0 {
			break
		}
		if c < 32 {
			return ""
		}
		u = append(u, c)
	}
	return strings.TrimSpace(string(utf16.Decode(u)))
}

// writeSnapshot writes the zip under a temporary name, checks nothing changed meanwhile, then renames it.
func writeSnapshot(st storage, dst, root string, s *Snapshot) (err error) {
	if err = st.MkdirAll(path.Dir(dst)); err != nil {
		return err
	}
	tmp := dst + ".pyrosync-tmp"
	out, err := st.Create(tmp)
	if err != nil {
		return err
	}
	defer func() {
		out.Close()
		if err != nil {
			st.Remove(tmp)
		}
	}()
	buf := bufio.NewWriterSize(out, 1<<20)
	z := zip.NewWriter(buf)
	w, err := z.Create("snapshot.json")
	if err != nil {
		return err
	}
	if err = json.NewEncoder(w).Encode(s); err != nil {
		return err
	}
	for _, f := range s.Files {
		in, e := os.Open(filepath.Join(root, filepath.FromSlash(f.Path)))
		if e != nil {
			return errChanged
		}
		w, e = z.Create("files/" + f.Path)
		if e != nil {
			in.Close()
			return e
		}
		h := sha256.New()
		_, e = io.Copy(io.MultiWriter(w, h), in)
		in.Close()
		if e != nil {
			return e
		}
		if hex.EncodeToString(h.Sum(nil)) != f.Hash {
			return errChanged
		}
	}
	if err = z.Close(); err != nil {
		return err
	}
	if err = buf.Flush(); err != nil {
		return err
	}
	if err = out.Sync(); err != nil {
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	return st.Rename(tmp, dst)
}

var errChanged = errors.New("The saves changed while they were being copied. Trying again shortly.")

var errBad = errors.New("not a usable version")

func openZip(st storage, file string) (readFile, *zip.Reader, error) {
	f, err := st.Open(file)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err == nil {
		var z *zip.Reader
		var r io.ReaderAt = f
		if _, far := st.(*share); far {
			r = quickOpen(f, fi.Size())
		}
		if z, err = zip.NewReader(r, fi.Size()); err == nil {
			return f, z, nil
		}
	}
	f.Close()
	return nil, nil, err
}

func readSnapshot(st storage, file string) (*Snapshot, error) {
	c, z, err := openZip(st, file)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	f, err := z.Open("snapshot.json")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errBad, err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	var s Snapshot
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("%w: %w", errBad, err)
	}
	for _, x := range s.Files {
		if !safePath(x.Path) {
			return nil, fmt.Errorf("%w: unsafe path in %s", errBad, path.Base(file))
		}
	}
	s.st, s.file = st, file
	return &s, nil
}

// damaged: the file itself is no good, as opposed to the shared folder not answering.
func damaged(err error) bool {
	var c flate.CorruptInputError
	return errors.Is(err, errBad) || errors.Is(err, zip.ErrFormat) || errors.Is(err, zip.ErrChecksum) || errors.Is(err, zip.ErrAlgorithm) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &c)
}

// fetch copies a version from a server to this device first, so a dropped connection can't interrupt a restore.
func fetch(s *Snapshot, dst string) (*Snapshot, error) {
	if _, ok := s.st.(folder); ok {
		return s, nil
	}
	in, err := s.st.Open(s.file)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return nil, err
	}
	_, err = io.Copy(out, in)
	if e := out.Close(); err == nil {
		err = e
	}
	c := *s
	c.st, c.file = folder{}, dst
	return &c, err
}

func safePath(p string) bool {
	return p != "" && !strings.ContainsAny(p, "\\:\x00") && path.Clean(p) == p && filepath.IsLocal(filepath.FromSlash(p))
}

// verifySnapshot reads every file in the zip and compares it with its recorded hash.
func verifySnapshot(s *Snapshot) error {
	return eachFile(s, func(f FileInfo, r io.Reader) error {
		h := sha256.New()
		if _, err := io.Copy(h, r); err != nil {
			return err
		}
		if hex.EncodeToString(h.Sum(nil)) != f.Hash {
			return fmt.Errorf("%s is damaged in this version. Nothing was changed.", f.Path)
		}
		return nil
	})
}

func eachFile(s *Snapshot, fn func(FileInfo, io.Reader) error) error {
	c, z, err := openZip(s.st, s.file)
	if err != nil {
		return err
	}
	defer c.Close()
	in := map[string]*zip.File{}
	for _, f := range z.File {
		in[f.Name] = f
	}
	for _, f := range s.Files {
		zf := in["files/"+f.Path]
		if zf == nil {
			return fmt.Errorf("%s is missing from this version. Nothing was changed.", f.Path)
		}
		r, err := zf.Open()
		if err != nil {
			return err
		}
		err = fn(f, r)
		r.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// mirror makes root hold exactly the snapshot's files. Files that are left out, now or when the snapshot
// was made, are not touched.
func mirror(s *Snapshot, root string, g Game) error {
	exclude, unknown := g.Exclude, g.covers(s)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	have, err := listFiles(root, exclude)
	if err != nil {
		return err
	}
	if _, err := hashAll(root, have); err != nil {
		return err
	}
	old := map[string]string{}
	for _, f := range have {
		old[f.Path] = f.Hash
	}
	err = eachFile(s, func(f FileInfo, r io.Reader) error {
		if skipped(f.Path, exclude) {
			return nil
		}
		dst := filepath.Join(root, filepath.FromSlash(f.Path))
		same := old[f.Path] == f.Hash
		delete(old, f.Path)
		if !same {
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			tmp := dst + ".pyrosync-tmp"
			w, err := os.Create(tmp)
			if err != nil {
				return err
			}
			_, err = io.Copy(w, r)
			if err == nil {
				err = w.Sync()
			}
			if e := w.Close(); err == nil {
				err = e
			}
			if err == nil {
				err = os.Rename(tmp, dst)
			}
			if err != nil {
				os.Remove(tmp)
				return err
			}
		}
		t := time.Unix(0, f.Mod)
		os.Chtimes(dst, t, t)
		return nil
	})
	if err != nil {
		return err
	}
	for p := range old {
		if skipped(p, unknown) {
			continue
		}
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.Remove(full); err != nil {
			return err
		}
		// Remove folders this emptied; os.Remove refuses a folder that still holds something.
		for d := filepath.Dir(full); d != root && len(d) > len(root); d = filepath.Dir(d) {
			if os.Remove(d) != nil {
				break
			}
		}
	}
	return nil
}

func writeJSON(st storage, file string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := st.MkdirAll(path.Dir(filepath.ToSlash(file))); err != nil {
		return err
	}
	tmp := file + ".pyrosync-tmp"
	f, err := st.Create(tmp)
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
	return st.Rename(tmp, file)
}

func readJSON(st storage, file string, v any) error {
	f, err := st.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

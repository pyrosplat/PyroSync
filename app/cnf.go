package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CNF 2.0 keeps the same save data as the other GTA VI launchers, packed differently:
//
//	usual  saves/0009000000000001/<scid>/SARC0015~<hash>/v<N>/  0 = data, 1 = header, manifest
//	CNF    GameSave/<user>/scid-<scid>/<hash>/v<N>/             0 = header, 1 = data, manifest with a count
//
// <hash> is the FNV-1a 64 of the slot's name. In both, the highest complete v<N> counts.
// Only story saves go into CNF, like its own import. Its settings and player file stay its own.

const (
	gtaScid  = "00000000-0000-0000-0000-00007952987a"
	cnfScid  = "scid-" + gtaScid
	usualSub = "0009000000000001/" + gtaScid
	saveData = "Save Game Data"
	saveHead = "Save Game Header"
	headSize = 0x128
)

var (
	cnfUser = regexp.MustCompile(`^[0-9A-Fa-f]{16}$`)
	verName = regexp.MustCompile(`^v([0-9]{1,9})$`)
	cnfWait = time.Minute // a save that doesn't add up and is newer than this is still being written
)

var cnfConverter = converter{ID: "cnf", Name: "CNF 2.0", Game: "gta6", folder: cnfFolder, files: cnfFiles, in: cnfIn, out: cnfOut}

// cnfFolder accepts CNF's own folder, its GameSave folder, anything inside that, or the folder CNF was unpacked to.
func cnfFolder(p string) (string, bool) {
	for d := p; d != filepath.Dir(d); d = filepath.Dir(d) {
		if strings.EqualFold(filepath.Base(d), "GameSave") && isDir(d) {
			return d, true
		}
	}
	if d := filepath.Join(p, "GameSave"); isDir(d) {
		return d, true
	}
	for _, exe := range []string{filepath.Join(p, "cnf.exe"), filepath.Join(p, "bin", "cnf.exe")} {
		if fi, err := os.Stat(exe); err == nil && fi.Mode().IsRegular() {
			home, _ := os.UserHomeDir()
			d := cnfPlace(home)
			return d, isDir(d)
		}
	}
	return "", false
}

// cnfPlace is where CNF keeps its saves. On Linux that is inside the Wine prefix it makes.
func cnfPlace(home string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("LOCALAPPDATA"), "cnf", "GameSave")
	}
	return filepath.Join(home, ".local/share/cnf/prefix/pfx/drive_c/users/steamuser/AppData/Local/cnf/GameSave")
}

// cnfSaves finds the saves of the player used last.
func cnfSaves(dir string) (string, error) {
	list, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	best, at := "", int64(-1)
	for _, d := range list {
		p := filepath.Join(dir, d.Name(), cnfScid)
		if !cnfUser.MatchString(d.Name()) || !isDir(p) {
			continue
		}
		files, err := listFiles(p, nil)
		if err != nil {
			return "", err
		}
		if t := newest(files); t > at {
			best, at = p, t
		}
	}
	if best == "" {
		return "", errors.New("CNF hasn't saved anything here yet. Start the game in CNF once, then try again.")
	}
	return best, nil
}

func cnfFiles(dir string) ([]FileInfo, error) {
	p, err := cnfSaves(dir)
	if err != nil {
		return nil, err
	}
	files, err := listFiles(p, nil)
	for i := range files {
		files[i].Path = filepath.Base(filepath.Dir(p)) + "/" + files[i].Path
	}
	return files, err
}

func slotHash(name string) string {
	h := uint64(0xCBF29CE484222325)
	for _, c := range []byte(name) {
		h = (h ^ uint64(c)) * 0x100000001B3
	}
	return fmt.Sprintf("%016x", h)
}

func isStory(name string) bool { return strings.HasPrefix(name, "SARC") }

// saveSlot is the newest complete version of one slot.
type saveSlot struct {
	dir        string // the slot's folder
	name       string
	version    int
	head, data []byte
	mod        time.Time
}

func (a *saveSlot) same(b *saveSlot) bool {
	return bytes.Equal(a.head, b.head) && bytes.Equal(a.data, b.data)
}

// sumsUp checks the size and checksum that the header holds for the data.
func (a *saveSlot) sumsUp() bool {
	if len(a.head) != headSize || binary.LittleEndian.Uint32(a.head[4:]) != uint32(len(a.data)) {
		return false
	}
	var x uint32
	for _, c := range a.data {
		x += uint32(int32(int8(c)))
		x += x << 10
		x ^= x >> 6
	}
	x += x << 3
	x ^= x >> 11
	x += x << 15
	return x == binary.LittleEndian.Uint32(a.head[8:])
}

func packNames(names ...string) (out []byte) {
	for _, n := range names {
		out = binary.LittleEndian.AppendUint32(out, uint32(len(n)))
		out = append(out, n...)
	}
	return
}

// slotManifest lists the slot's name twice, then its files in order. CNF also writes how many there are.
func slotManifest(name string, cnf bool) []byte {
	if !cnf {
		return packNames(name, name, saveData, saveHead)
	}
	out := binary.LittleEndian.AppendUint32(packNames(name, name), 2)
	return append(out, packNames(saveHead, saveData)...)
}

// readManifest gives the slot's name and the names of its files in order.
func readManifest(b []byte, cnf bool) (name string, files []string, ok bool) {
	next := func() (string, bool) {
		if len(b) < 4 {
			return "", false
		}
		n := binary.LittleEndian.Uint32(b)
		if uint64(n) > uint64(len(b)-4) || n > 256 {
			return "", false
		}
		s := string(b[4 : 4+n])
		b = b[4+n:]
		return s, true
	}
	if name, ok = next(); !ok {
		return
	}
	if _, ok = next(); !ok {
		return
	}
	count := -1
	if cnf {
		if len(b) < 4 {
			return name, nil, false
		}
		count = int(binary.LittleEndian.Uint32(b))
		b = b[4:]
	}
	for len(b) > 0 {
		s, good := next()
		if !good {
			return name, nil, false
		}
		files = append(files, s)
	}
	return name, files, count < 0 || count == len(files)
}

// versions lists a slot's v<N> folders, newest first.
func versions(dir string) (out []int, err error) {
	list, err := os.ReadDir(dir)
	for _, d := range list {
		if m := verName.FindStringSubmatch(d.Name()); m != nil && d.IsDir() {
			n, _ := strconv.Atoi(m[1])
			out = append(out, n)
		}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(out)))
	return
}

func vDir(slot string, n int) string { return filepath.Join(slot, "v"+strconv.Itoa(n)) }

// readVersion returns nil for a version that isn't complete.
func readVersion(slot string, n int, cnf bool) (*saveSlot, error) {
	d := vDir(slot, n)
	m, err := os.ReadFile(filepath.Join(d, "manifest"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // the manifest is written last
	}
	if err != nil {
		return nil, err
	}
	name, files, ok := readManifest(m, cnf)
	h, b := slices.Index(files, saveHead), slices.Index(files, saveData)
	if !ok || h < 0 || b < 0 || len(files) != 2 {
		return nil, nil
	}
	s := &saveSlot{dir: slot, name: name, version: n}
	for i, to := range map[int]*[]byte{h: &s.head, b: &s.data} {
		p := filepath.Join(d, strconv.Itoa(i))
		fi, err := os.Stat(p)
		if err == nil {
			*to, err = os.ReadFile(p)
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if fi.ModTime().After(s.mod) {
			s.mod = fi.ModTime()
		}
	}
	return s, nil
}

// readSlots reads the newest usable version of every slot, by name.
// strict: a damaged newest version is an error, so that an older one never passes for the latest.
func readSlots(root string, cnf, strict bool) (map[string]*saveSlot, error) {
	list, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	out := map[string]*saveSlot{}
	for _, d := range list {
		if !d.IsDir() {
			continue
		}
		slot := filepath.Join(root, d.Name())
		ns, err := versions(slot)
		if err != nil {
			return nil, err
		}
		for _, n := range ns {
			s, err := readVersion(slot, n, cnf)
			if err != nil {
				return nil, err
			}
			if s == nil {
				continue
			}
			want := slotHash(s.name)
			if !cnf {
				want = s.name + "~" + want
			}
			if !strings.EqualFold(d.Name(), want) {
				break // not a slot we understand: leave it alone
			}
			if isStory(s.name) && !s.sumsUp() {
				if !strict {
					continue
				}
				if time.Since(s.mod) < cnfWait {
					return nil, errChanged
				}
				return nil, fmt.Errorf("CNF's newest save in slot %s looks damaged, so nothing was synced. Save again in the game.", strings.TrimPrefix(s.name, "SARC"))
			}
			out[s.name] = s
			break
		}
	}
	return out, nil
}

// putVersion adds s as the newest version of a slot and keeps the one before it. The manifest comes last, as
// a version without one doesn't count.
func putVersion(slot string, s, was *saveSlot, cnf bool) error {
	ns, err := versions(slot)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	n := 1
	if len(ns) > 0 {
		n = ns[0] + 1
	}
	d := vDir(slot, n)
	if err := os.MkdirAll(d, 0o755); err != nil {
		return err
	}
	first, second := s.data, s.head
	if cnf {
		first, second = second, first
	}
	for _, f := range []struct {
		name string
		b    []byte
	}{{"0", first}, {"1", second}, {"manifest", slotManifest(s.name, cnf)}} {
		if err := writeSynced(filepath.Join(d, f.name), f.b, s.mod); err != nil {
			os.RemoveAll(d)
			return err
		}
	}
	for _, old := range ns {
		if was == nil || old != was.version {
			if err := os.RemoveAll(vDir(slot, old)); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeSynced(p string, b []byte, mod time.Time) error {
	f, err := os.Create(p)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Chtimes(p, mod, mod)
}

func cnfIn(dir, usual string) error {
	from, err := cnfSaves(dir)
	if err != nil {
		return err
	}
	usual = filepath.Join(usual, filepath.FromSlash(usualSub))
	theirs, err := readSlots(from, true, true)
	if err != nil {
		return err
	}
	ours, err := readSlots(usual, false, false)
	if err != nil {
		return err
	}
	for name, s := range theirs {
		was := ours[name]
		if !isStory(name) && (name != "Player" || was != nil) { // the other launchers need one, but theirs comes first
			continue
		}
		if was != nil && was.same(s) {
			continue
		}
		if err := putVersion(filepath.Join(usual, name+"~"+slotHash(name)), s, was, false); err != nil {
			return err
		}
	}
	for name, was := range ours {
		if isStory(name) && theirs[name] == nil { // deleted in the game
			if err := os.RemoveAll(was.dir); err != nil {
				return err
			}
		}
	}
	return nil
}

func cnfOut(dir, usual string) error {
	to, err := cnfSaves(dir)
	if err != nil {
		return err
	}
	ours, err := readSlots(filepath.Join(usual, filepath.FromSlash(usualSub)), false, false)
	if err != nil {
		return err
	}
	theirs, err := readSlots(to, true, false)
	if err != nil {
		return err
	}
	for name, s := range ours {
		if was := theirs[name]; isStory(name) && (was == nil || !was.same(s)) {
			if err := putVersion(filepath.Join(to, slotHash(name)), s, was, true); err != nil {
				return err
			}
		}
	}
	for name, was := range theirs {
		if isStory(name) && ours[name] == nil {
			if err := os.RemoveAll(was.dir); err != nil {
				return err
			}
		}
	}
	return nil
}

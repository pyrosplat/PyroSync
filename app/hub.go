package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hirochachacha/go-smb2"
)

// storage is where shared saves live: a normal folder, or a server share PyroSync opens by itself.
// Names use forward slashes.
type storage interface {
	Stat(name string) (fs.FileInfo, error)
	ReadDir(name string) ([]fs.FileInfo, error)
	Open(name string) (readFile, error)
	Create(name string) (writeFile, error)
	Rename(from, to string) error
	Remove(name string) error
	MkdirAll(name string) error
}

type readFile interface {
	io.ReadCloser
	io.ReaderAt
	Stat() (fs.FileInfo, error)
}

type writeFile interface {
	io.WriteCloser
	Sync() error
}

type folder struct{ root string }

func (d folder) p(n string) string                  { return filepath.Join(d.root, filepath.FromSlash(n)) }
func (d folder) Stat(n string) (fs.FileInfo, error) { return os.Stat(d.p(n)) }
func (d folder) Open(n string) (readFile, error)    { return os.Open(d.p(n)) }
func (d folder) Create(n string) (writeFile, error) { return os.Create(d.p(n)) }
func (d folder) Rename(a, b string) error           { return os.Rename(d.p(a), d.p(b)) }
func (d folder) Remove(n string) error              { return os.Remove(d.p(n)) }
func (d folder) MkdirAll(n string) error            { return os.MkdirAll(d.p(n), 0o755) }
func (d folder) ReadDir(n string) ([]fs.FileInfo, error) {
	list, err := os.ReadDir(d.p(n))
	if err != nil {
		return nil, err
	}
	var out []fs.FileInfo
	for _, e := range list {
		fi, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, fi)
	}
	return out, nil
}

// share is an SMB share opened as a guest. Windows itself refuses guest shares by default and Linux would
// need a mount, so PyroSync speaks SMB on its own and neither system has to be changed.
type share struct {
	host, name, sub string
	user, pass      string

	mu    sync.Mutex
	conn  net.Conn
	fs    *smb2.Share
	err   error
	retry time.Time
	ahead foresight
}

const shareName = "pyrosync"

var hostOnly = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// parseHub turns what was typed into smb://server/share or a folder. A bare server name means its pyrosync share.
func parseHub(s string) string {
	s = strings.Trim(strings.TrimSpace(s), `"`)
	if hostOnly.MatchString(s) {
		return "smb://" + s + "/" + shareName
	}
	l := strings.ToLower(s)
	if !strings.HasPrefix(l, "smb:") && !strings.HasPrefix(s, `\\`) && !strings.HasPrefix(s, "//") {
		return filepath.Clean(s)
	}
	if strings.HasPrefix(l, "smb:") {
		s = s[4:]
	}
	var parts []string
	for _, p := range strings.Split(strings.ReplaceAll(s, `\`, "/"), "/") {
		if p != "" && p != "." && p != ".." {
			parts = append(parts, p)
		}
	}
	if len(parts) == 1 {
		parts = append(parts, shareName)
	}
	return "smb://" + strings.Join(parts, "/")
}

func openHub(hub string) storage {
	r, ok := strings.CutPrefix(hub, "smb://")
	if !ok {
		return folder{hub}
	}
	p := strings.SplitN(r, "/", 3)
	s := &share{host: p[0]}
	if len(p) > 1 {
		s.name = p[1]
	}
	if len(p) > 2 {
		s.sub = p[2]
	}
	return s
}

// timedConn gives up on a server that went quiet, for example after a handheld slept.
type timedConn struct{ net.Conn }

func (c timedConn) Read(b []byte) (int, error) {
	c.SetReadDeadline(time.Now().Add(20 * time.Second))
	return c.Conn.Read(b)
}
func (c timedConn) Write(b []byte) (int, error) {
	c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return c.Conn.Write(b)
}

func dialShare(host, name, user, pass string, wait time.Duration) (net.Conn, *smb2.Share, error) {
	addr := host
	if _, _, err := net.SplitHostPort(host); err != nil {
		addr = net.JoinHostPort(host, "445")
	}
	c, err := net.DialTimeout("tcp", addr, wait)
	var dns *net.DNSError
	if errors.As(err, &dns) {
		if ip := lookupLocal(host); ip != "" {
			c, err = net.DialTimeout("tcp", net.JoinHostPort(ip, "445"), wait)
		}
	}
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	// A user name the server doesn't know is let in as a guest.
	who := &smb2.NTLMInitiator{User: "pyrosync-guest"}
	if user != "" {
		who = &smb2.NTLMInitiator{User: user, Password: pass}
	}
	d := &smb2.Dialer{Initiator: who}
	s, err := d.DialContext(ctx, timedConn{c})
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	sh, err := s.WithContext(ctx).Mount(name)
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	return c, sh.WithContext(context.Background()), nil
}

func answered(err error) bool { // the server replied, even if the reply was no
	var r *smb2.ResponseError
	return err == nil || errors.As(err, &r) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrPermission)
}

// do runs one request. Several may be under way at once; they share the connection.
func (s *share) do(fn func(*smb2.Share) error) error {
	for try := 0; ; try++ {
		s.mu.Lock()
		fresh := false
		if s.fs == nil {
			if time.Now().Before(s.retry) {
				defer s.mu.Unlock()
				return s.err
			}
			s.conn, s.fs, s.err = dialShare(s.host, s.name, s.user, s.pass, 3*time.Second)
			if s.err != nil {
				s.retry = time.Now().Add(3 * time.Second)
				defer s.mu.Unlock()
				return s.err
			}
			fresh = true
		}
		f, conn := s.fs, s.conn
		s.mu.Unlock()
		err := fn(f)
		if answered(err) {
			return err
		}
		s.mu.Lock()
		if s.fs == f { // nobody else has replaced it yet
			conn.Close()
			s.fs = nil
		}
		s.mu.Unlock()
		if fresh || try > 0 {
			return err
		}
	}
}

func (s *share) p(n string) string { return strings.ReplaceAll(path.Join(s.sub, n), "/", `\`) }

func (s *share) Stat(n string) (fs.FileInfo, error) {
	if a := s.known("s" + n); a != nil {
		return a.fi, a.err
	}
	return s.stat(n)
}
func (s *share) ReadDir(n string) ([]fs.FileInfo, error) {
	if a := s.known("d" + n); a != nil {
		return a.list, a.err
	}
	return s.readDir(n)
}
func (s *share) Open(n string) (readFile, error) {
	if small(n) {
		a := s.known("o" + n)
		if a == nil {
			a = &answer{}
			a.data, a.fi, a.err = s.readAll(n)
		}
		if a.err != nil {
			return nil, a.err
		}
		return memFile{bytes.NewReader(a.data), a.fi}, nil
	}
	return s.open(n)
}
func (s *share) stat(n string) (fi fs.FileInfo, err error) {
	err = s.do(func(f *smb2.Share) (e error) { fi, e = f.Stat(s.p(n)); return })
	return
}
func (s *share) readDir(n string) (out []fs.FileInfo, err error) {
	err = s.do(func(f *smb2.Share) (e error) { out, e = f.ReadDir(s.p(n)); return })
	return
}
func (s *share) open(n string) (out readFile, err error) {
	err = s.do(func(f *smb2.Share) error {
		x, e := f.Open(s.p(n))
		if e == nil {
			out = x
		}
		return e
	})
	return
}
func (s *share) Create(n string) (out writeFile, err error) {
	s.changed()
	err = s.do(func(f *smb2.Share) error {
		x, e := f.Create(s.p(n))
		if e == nil {
			out = x
		}
		return e
	})
	return
}
func (s *share) Rename(a, b string) error {
	defer s.changed()
	return s.do(func(f *smb2.Share) error {
		return patiently(func() error {
			err := f.Rename(s.p(a), s.p(b))
			if err == nil || !inTheWay(err) {
				return err
			}
			// SMB won't rename over an existing file. Moving it aside works even while another device still reads it.
			aside := s.p(b) + "." + newID(6) + ".old"
			if err := f.Rename(s.p(b), aside); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err := f.Rename(s.p(a), s.p(b)); err != nil {
				f.Rename(aside, s.p(b))
				return err
			}
			f.Remove(aside)
			return nil
		})
	})
}

// inTheWay reports that another device has the file open, that a file of that name exists or is about to go,
// or that a folder still holds a file like that.
func inTheWay(err error) bool {
	var r *smb2.ResponseError
	return errors.Is(err, os.ErrExist) || errors.As(err, &r) && slices.Contains([]uint32{0xC0000043, 0xC0000056, 0xC0000035, 0xC0000101}, r.Code)
}

// patiently gives another device a moment to finish reading.
func patiently(do func() error) (err error) {
	for wait := 50 * time.Millisecond; ; wait *= 2 {
		if err = do(); err == nil || !inTheWay(err) || wait > time.Second {
			return err
		}
		time.Sleep(wait)
	}
}
func (s *share) Remove(n string) error {
	defer s.changed()
	return s.do(func(f *smb2.Share) error { return patiently(func() error { return f.Remove(s.p(n)) }) })
}
func (s *share) MkdirAll(n string) error {
	defer s.changed()
	return s.do(func(f *smb2.Share) error { return f.MkdirAll(s.p(n), 0o755) })
}

func (s *share) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fs != nil {
		s.conn.Close()
		s.fs = nil
	}
}

// plain explains a share problem in terms of the setting that fixes it.
func (s *share) plain(err error) string {
	var r *smb2.ResponseError
	if s.user != "" && errors.As(err, &r) && (r.Code == 0xC000006D || r.Code == 0xC000006A || r.Code == 0xC0000022) {
		return fmt.Sprintf("%s didn't accept that user name and password for %q, or that user can't save there.", s.host, s.name)
	}
	if errors.As(err, &r) {
		switch r.Code {
		case 0xC00000CC:
			return fmt.Sprintf("%s has no share called %q. Check the name, and that Export is set to Yes.", s.host, s.name)
		case 0xC000006D, 0xC0000064, 0xC000006E, 0xC0000072, 0xC000015B:
			return s.host + " doesn't let guests in. Check that the share's Security is set to Public."
		}
	}
	switch {
	case errors.Is(err, fs.ErrPermission):
		return fmt.Sprintf("Guests can't save to %q on %s. Set the share's Security to Public.", s.name, s.host)
	case r != nil:
		return fmt.Sprintf("%s refused: %v", s.host, err)
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return "Can't find " + s.host + " on this network. Try its IP address instead."
	}
	return "Can't reach " + s.host + ". Check that it's on and that this device is on the same network."
}

// findShares looks for the pyrosync share: first the server named in pyrosync-server.txt beside the
// program, then, only when asked with search, every file server on this device's own networks.
func findShares(named string, search bool) []string {
	if named != "" {
		if s, ok := openHub(parseHub(named)).(*share); ok {
			if c, _, err := dialShare(s.host, s.name, "", "", 3*time.Second); err == nil {
				c.Close()
				return []string{parseHub(named)}
			}
		}
	}
	if !search {
		return []string{}
	}
	nets := map[[3]byte]bool{}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.IsPrivate() && n.IP.To4() != nil && len(nets) < 6 {
			nets[[3]byte(n.IP.To4()[:3])] = true
		}
	}
	return scan(nets)
}

// scan tries every address in these networks for a pyrosync share. Only ever run when someone presses the button.
func scan(nets map[[3]byte]bool) []string {
	var mu sync.Mutex
	var wg sync.WaitGroup
	out := []string{}
	slots := make(chan bool, 128)
	for n := range nets {
		for i := 1; i < 255; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				slots <- true
				defer func() { <-slots }()
				host := net.IPv4(n[0], n[1], n[2], byte(i)).String()
				if c, _, err := dialShare(host, shareName, "", "", 700*time.Millisecond); err == nil {
					c.Close()
					mu.Lock()
					out = append(out, "smb://"+host+"/"+shareName)
					mu.Unlock()
				}
			}()
		}
	}
	wg.Wait()
	return out
}

func namedServer() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	b, _ := os.ReadFile(filepath.Join(filepath.Dir(exe), "pyrosync-server.txt"))
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(strings.TrimPrefix(l, "\ufeff")); l != "" && l[0] != '#' {
			return l
		}
	}
	return ""
}

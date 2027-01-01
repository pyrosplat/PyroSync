package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// Noticing whether somebody is playing. Only the time of the last input is kept, never what was pressed, and
// the devices are only open while a game is. Linux lets a normal program read controllers; keyboards and mice
// are usually off limits, so idle time is only judged once a controller was used in this session.

const inputList = "/proc/bus/input/devices"

type inputWatch struct {
	mu      sync.Mutex
	open    map[string]*os.File
	scanned time.Time
	last    time.Time
	pad     bool // a controller was used in this session
	keys    bool // a mouse or keyboard can be read as well
}

var inputs inputWatch

func lastInput(on bool) (time.Time, bool) {
	w := &inputs
	w.mu.Lock()
	defer w.mu.Unlock()
	if !on {
		for n, f := range w.open {
			f.Close()
			delete(w.open, n)
		}
		w.last, w.pad, w.keys, w.scanned = time.Time{}, false, false, time.Time{}
		return time.Time{}, false
	}
	if w.last.IsZero() {
		w.last = time.Now()
	}
	if time.Since(w.scanned) > 10*time.Second {
		w.scanned = time.Now()
		b, _ := os.ReadFile(inputList)
		w.keys = false
		for name, pad := range inputDevices(string(b)) {
			if w.open[name] == nil {
				fd, err := syscall.Open(filepath.Join("/dev/input", name), syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
				if err != nil {
					continue
				}
				if w.open == nil {
					w.open = map[string]*os.File{}
				}
				f := os.NewFile(uintptr(fd), name)
				w.open[name] = f
				go w.read(name, f, pad, uintptr(fd))
			}
			w.keys = w.keys || !pad
		}
	}
	return w.last, w.pad || w.keys
}

func idleNote() string {
	return "On this device it works with a controller. Linux doesn't let PyroSync notice the keyboard or mouse, so without a controller all open time counts."
}

// inputDevices picks controllers (true) and mice (false) out of the system's list.
func inputDevices(list string) map[string]bool {
	out := map[string]bool{}
	for _, block := range strings.Split(list, "\n\n") {
		name, event, js, mouse := "", "", false, false
		for _, l := range strings.Split(block, "\n") {
			if n, ok := strings.CutPrefix(l, "N: Name="); ok {
				name = strings.ToLower(n)
			}
			if h, ok := strings.CutPrefix(l, "H: Handlers="); ok {
				for _, x := range strings.Fields(h) {
					js = js || strings.HasPrefix(x, "js")
					mouse = mouse || strings.HasPrefix(x, "mouse")
					if strings.HasPrefix(x, "event") {
						event = x
					}
				}
			}
		}
		// Motion sensors never sit still, so they say nothing about a person.
		if event == "" || strings.Contains(name, "motion") || strings.Contains(name, "accelerometer") || strings.Contains(name, "gyro") {
			continue
		}
		if js || mouse {
			out[event] = js
		}
	}
	return out
}

type absRange struct{ Value, Min, Max, Fuzz, Flat, Resolution int32 }

// moved tells a real press or push from the small drift of a stick lying still.
func moved(kind, code uint16, value int32, r absRange) bool {
	switch kind {
	case 1, 2: // a button, or a mouse
		return value != 0
	case 3: // a stick, trigger or direction pad
		if code >= 0x10 && code <= 0x17 {
			return value != 0
		}
		span := int64(r.Max) - int64(r.Min)
		if span <= 0 {
			return false
		}
		rest := int64(r.Min) // triggers rest at one end
		if r.Min < 0 || code == 0 || code == 1 || code == 3 || code == 4 {
			rest = (int64(r.Min) + int64(r.Max)) / 2 // sticks rest in the middle
		}
		d := int64(value) - rest
		return max(d, -d)*100 > span*15
	}
	return false
}

func (w *inputWatch) read(name string, f *os.File, pad bool, fd uintptr) {
	const size = 24
	ranges := map[uint16]absRange{}
	b := make([]byte, size*64)
	for {
		n, err := f.Read(b)
		if err != nil {
			break
		}
		for i := 0; i+size <= n; i += size {
			kind, code := binary.NativeEndian.Uint16(b[i+16:]), binary.NativeEndian.Uint16(b[i+18:])
			value := int32(binary.NativeEndian.Uint32(b[i+20:]))
			r, ok := ranges[code]
			if kind == 3 && !ok && code < 0x40 {
				// EVIOCGABS(code)
				syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(0x80184540+uint32(code)), uintptr(unsafe.Pointer(&r)))
				ranges[code] = r
			}
			if moved(kind, code, value, r) {
				w.mu.Lock()
				if w.open[name] == f {
					w.last = time.Now()
					w.pad = w.pad || pad
				}
				w.mu.Unlock()
				break
			}
		}
	}
	w.mu.Lock()
	if w.open[name] == f { // unplugged
		f.Close()
		delete(w.open, name)
	}
	w.mu.Unlock()
}

package main

import (
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// Noticing whether somebody is playing. Windows says when the keyboard, mouse or touchscreen was last used, and
// Xbox-style controllers can be asked for their sticks and buttons. Only the time of the last input is kept.

var (
	pLastInput  = user32.NewProc("GetLastInputInfo")
	pRawDevices = user32.NewProc("GetRawInputDeviceList")
	pRawInfo    = user32.NewProc("GetRawInputDeviceInfoW")
	pTicks      = kernel.NewProc("GetTickCount")
	xinput      = syscall.NewLazyDLL("xinput1_4.dll")
	pPadState   = xinput.NewProc("XInputGetState")
)

type padState struct {
	Packet      uint32
	Buttons     uint16
	Left, Right uint8
	LX, LY      int16
	RX, RY      int16
}

type rawDevice struct {
	Handle uintptr
	Type   uint32
}

type rawInfo struct {
	Size, Type              uint32
	Vendor, Product, Number uint32
	UsagePage, Usage        uint16
	_                       [8]byte
}

var _ [16]byte = [unsafe.Sizeof(padState{})]byte{}
var _ [16]byte = [unsafe.Sizeof(rawDevice{})]byte{}
var _ [32]byte = [unsafe.Sizeof(rawInfo{})]byte{}

var inputs struct {
	sync.Mutex
	on      bool
	last    time.Time
	other   bool // a controller we can't ask, so idle time can't be judged
	checked time.Time
}

func lastInput(on bool) (time.Time, bool) {
	w := &inputs
	w.Lock()
	defer w.Unlock()
	if !on {
		w.on, w.last = false, time.Time{}
		return time.Time{}, false
	}
	if !w.on {
		w.on, w.last = true, time.Now()
		go watchPads()
	}
	if time.Since(w.checked) > 30*time.Second {
		w.checked, w.other = time.Now(), otherPad()
	}
	info := struct{ Size, Tick uint32 }{Size: 8}
	if r, _, _ := pLastInput.Call(uintptr(unsafe.Pointer(&info))); r == 0 {
		return w.last, false
	}
	now, _, _ := pTicks.Call()
	if t := time.Now().Add(-time.Duration(uint32(now)-info.Tick) * time.Millisecond); t.After(w.last) {
		w.last = t
	}
	return w.last, !w.other
}

func watchPads() {
	defer func() { recover() }()
	if pPadState.Find() != nil {
		return
	}
	var skip [4]time.Time // empty slots are slow to ask, so they are asked less often
	for {
		inputs.Lock()
		on := inputs.on
		inputs.Unlock()
		if !on {
			return
		}
		for i := range skip {
			if time.Now().Before(skip[i]) {
				continue
			}
			var s padState
			if r, _, _ := pPadState.Call(uintptr(i), uintptr(unsafe.Pointer(&s))); r != 0 {
				skip[i] = time.Now().Add(10 * time.Second)
				continue
			}
			if padUsed(s) {
				inputs.Lock()
				if inputs.on {
					inputs.last = time.Now()
				}
				inputs.Unlock()
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// padUsed ignores the small drift of a stick lying still.
func padUsed(s padState) bool {
	far := func(v int16) bool { return v > 9800 || v < -9800 }
	return s.Buttons != 0 || s.Left > 38 || s.Right > 38 || far(s.LX) || far(s.LY) || far(s.RX) || far(s.RY)
}

// otherPad looks for controllers that aren't Xbox-style, such as a PlayStation one plugged in directly.
func otherPad() (found bool) {
	defer func() { recover() }()
	var n uint32
	pRawDevices.Call(0, uintptr(unsafe.Pointer(&n)), unsafe.Sizeof(rawDevice{}))
	if n == 0 || n > 4096 {
		return false
	}
	list := make([]rawDevice, n)
	got, _, _ := pRawDevices.Call(uintptr(unsafe.Pointer(&list[0])), uintptr(unsafe.Pointer(&n)), unsafe.Sizeof(rawDevice{}))
	if uint32(got) == 0xFFFFFFFF || int(uint32(got)) > len(list) {
		return false
	}
	for _, d := range list[:uint32(got)] {
		if d.Type != 2 { // not a general input device
			continue
		}
		info := rawInfo{Size: 32}
		size := uint32(32)
		if r, _, _ := pRawInfo.Call(d.Handle, 0x2000000b, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&size))); int32(r) <= 0 {
			continue
		}
		if info.UsagePage != 1 || info.Usage != 4 && info.Usage != 5 {
			continue
		}
		name := make([]uint16, 512)
		size = uint32(len(name))
		if r, _, _ := pRawInfo.Call(d.Handle, 0x20000007, uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Pointer(&size))); int32(r) <= 0 {
			continue
		}
		if !strings.Contains(strings.ToUpper(syscall.UTF16ToString(name)), "IG_") {
			return true
		}
	}
	return false
}

func idleNote() string {
	inputs.Lock()
	defer inputs.Unlock()
	if inputs.on && inputs.other {
		return "A controller here isn't Xbox-style, so PyroSync can't tell when it's idle and all open time counts."
	}
	return ""
}

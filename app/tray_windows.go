package main

import (
	_ "embed"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// The tray icon. If any of this fails, PyroSync simply carries on without one.

//go:embed icons/idle.png
var iconIdle []byte

//go:embed icons/playing.png
var iconPlaying []byte

//go:embed icons/attention.png
var iconAttention []byte

var (
	user32  = syscall.NewLazyDLL("user32.dll")
	shell32 = syscall.NewLazyDLL("shell32.dll")
	kernel  = syscall.NewLazyDLL("kernel32.dll")

	pRegisterClass   = user32.NewProc("RegisterClassExW")
	pCreateWindow    = user32.NewProc("CreateWindowExW")
	pDefWindowProc   = user32.NewProc("DefWindowProcW")
	pGetMessage      = user32.NewProc("GetMessageW")
	pTranslate       = user32.NewProc("TranslateMessage")
	pDispatch        = user32.NewProc("DispatchMessageW")
	pRegisterMessage = user32.NewProc("RegisterWindowMessageW")
	pCreateIcon      = user32.NewProc("CreateIconFromResourceEx")
	pCreateMenu      = user32.NewProc("CreatePopupMenu")
	pAppendMenu      = user32.NewProc("AppendMenuW")
	pDestroyMenu     = user32.NewProc("DestroyMenu")
	pTrackMenu       = user32.NewProc("TrackPopupMenu")
	pForeground      = user32.NewProc("SetForegroundWindow")
	pCursor          = user32.NewProc("GetCursorPos")
	pPost            = user32.NewProc("PostMessageW")
	pNotify          = shell32.NewProc("Shell_NotifyIconW")
	pModule          = kernel.NewProc("GetModuleHandleW")
)

type notifyIcon struct {
	Size            uint32
	Wnd             uintptr
	ID              uint32
	Flags           uint32
	CallbackMessage uint32
	Icon            uintptr
	Tip             [128]uint16
	State           uint32
	StateMask       uint32
	Info            [256]uint16
	Version         uint32
	InfoTitle       [64]uint16
	InfoFlags       uint32
	GUID            [16]byte
	BalloonIcon     uintptr
}

type wndClass struct {
	Size, Style                        uint32
	WndProc                            uintptr
	ClsExtra, WndExtra                 int32
	Instance, Icon, Cursor, Background uintptr
	MenuName, ClassName                *uint16
	IconSm                             uintptr
}

type winMessage struct {
	Wnd            uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	X, Y           int32
	Private        uint32
}

// These sizes are fixed by Windows; a mismatch stops the build.
var _ [976]byte = [unsafe.Sizeof(notifyIcon{})]byte{}
var _ [80]byte = [unsafe.Sizeof(wndClass{})]byte{}
var _ [48]byte = [unsafe.Sizeof(winMessage{})]byte{}

const (
	trayMessage = 0x8000 + 1 // WM_APP + 1
	nimAdd      = 0
	nimModify   = 1
	nimDelete   = 2
	nifMessage  = 1
	nifIcon     = 2
	nifTip      = 4
	nifInfo     = 16
)

var tray struct {
	sync.Mutex
	wnd   uintptr
	added bool
	icon  uintptr
	tip   string
}

func fill(dst []uint16, s string) {
	u, err := syscall.UTF16FromString(s)
	if err != nil {
		return
	}
	if len(u) > len(dst) {
		u = u[:len(dst)]
		u[len(u)-1] = 0
	}
	copy(dst, u)
}

func notifyTray(what uintptr, flags uint32, title, text string) bool {
	tray.Lock()
	defer tray.Unlock()
	if tray.wnd == 0 {
		return false
	}
	n := notifyIcon{Wnd: tray.wnd, ID: 1, Flags: flags, CallbackMessage: trayMessage, Icon: tray.icon, InfoFlags: 1}
	n.Size = uint32(unsafe.Sizeof(n))
	fill(n.Tip[:], tray.tip)
	fill(n.InfoTitle[:], title)
	fill(n.Info[:], text)
	r, _, _ := pNotify.Call(what, uintptr(unsafe.Pointer(&n)))
	if what == nimAdd {
		tray.added = r != 0
	}
	return r != 0
}

func removeTray() { notifyTray(nimDelete, 0, "", "") }

func loadIcon(png []byte) uintptr {
	h, _, _ := pCreateIcon.Call(uintptr(unsafe.Pointer(&png[0])), uintptr(len(png)), 1, 0x00030000, 0, 0, 0)
	return h
}

func desktop(e *Engine, url string) {
	e.notify = func(title, text string) { notifyTray(nimModify, nifInfo, title, text) }
	go func() {
		defer func() { recover() }()
		runtime.LockOSThread()
		runTray(e, url)
	}()
}

func runTray(e *Engine, url string) {
	for _, p := range []*syscall.LazyProc{pRegisterClass, pCreateWindow, pNotify, pCreateIcon, pTrackMenu, pModule} {
		if p.Find() != nil {
			return
		}
	}
	idle, playing, attention := loadIcon(iconIdle), loadIcon(iconPlaying), loadIcon(iconAttention)
	created, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	restarted, _, _ := pRegisterMessage.Call(uintptr(unsafe.Pointer(created)))
	class, _ := syscall.UTF16PtrFromString("PyroSyncTray")
	inst, _, _ := pModule.Call(0)

	proc := syscall.NewCallback(func(wnd, msg, w, l uintptr) uintptr {
		switch msg {
		case trayMessage:
			switch l & 0xFFFF {
			case 0x202, 0x405: // left click, or a click on the notification
				go openWindow(url)
			case 0x205: // right click
				trayMenu(e, url, wnd)
			}
			return 0
		case restarted: // Explorer restarted, so the icon has to be added again
			notifyTray(nimAdd, nifMessage|nifIcon|nifTip, "", "")
			return 0
		}
		r, _, _ := pDefWindowProc.Call(wnd, msg, w, l)
		return r
	})
	c := wndClass{WndProc: proc, Instance: inst, ClassName: class}
	c.Size = uint32(unsafe.Sizeof(c))
	if r, _, _ := pRegisterClass.Call(uintptr(unsafe.Pointer(&c))); r == 0 {
		return
	}
	wnd, _, _ := pCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(class)), 0, 0, 0, 0, 0, 0, 0, inst, 0)
	if wnd == 0 {
		return
	}
	tray.Lock()
	tray.wnd, tray.icon, tray.tip = wnd, idle, "PyroSync"
	tray.Unlock()

	go func() {
		defer func() { recover() }()
		for {
			e.stateMu.Lock()
			icon, tip := idle, "PyroSync: all saves are synced"
			switch {
			case e.state.Hub == "":
				tip = "PyroSync: click to set up"
			case e.state.HubError != "":
				icon, tip = attention, "PyroSync: can't reach the share"
			}
			for _, g := range e.state.Games {
				if g.Running && icon == idle {
					icon, tip = playing, "PyroSync: playing "+g.Name
				}
			}
			for _, g := range e.state.Games {
				if g.Status == "conflict" || g.Status == "error" || g.Warn != nil {
					icon, tip = attention, "PyroSync: "+g.Name+" needs a look"
				}
			}
			e.stateMu.Unlock()
			tray.Lock()
			added, changed := tray.added, tray.icon != icon || tray.tip != tip
			tray.icon, tray.tip = icon, tip
			tray.Unlock()
			if !added { // right after signing in, Explorer may not be ready yet
				notifyTray(nimAdd, nifMessage|nifIcon|nifTip, "", "")
			} else if changed {
				notifyTray(nimModify, nifIcon|nifTip, "", "")
			}
			time.Sleep(3 * time.Second)
		}
	}()

	var m winMessage
	for {
		r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		pTranslate.Call(uintptr(unsafe.Pointer(&m)))
		pDispatch.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func trayMenu(e *Engine, url string, wnd uintptr) {
	menu, _, _ := pCreateMenu.Call()
	if menu == 0 {
		return
	}
	defer pDestroyMenu.Call(menu)
	for i, t := range []string{"Open PyroSync", "Sync all devices now", "Quit"} {
		p, _ := syscall.UTF16PtrFromString(t)
		pAppendMenu.Call(menu, 0, uintptr(i+1), uintptr(unsafe.Pointer(p)))
	}
	var at struct{ X, Y int32 }
	pCursor.Call(uintptr(unsafe.Pointer(&at)))
	pForeground.Call(wnd) // otherwise the menu won't close when you click elsewhere
	pick, _, _ := pTrackMenu.Call(menu, 0x100|0x80, uintptr(at.X), uintptr(at.Y), 0, wnd, 0)
	pPost.Call(wnd, 0, 0, 0)
	switch pick {
	case 1:
		go openWindow(url)
	case 2:
		go func() {
			if err := e.syncAll(false); err != nil {
				notifyTray(nimModify, nifInfo, "Couldn't sync", err.Error())
			}
		}()
	case 3:
		go func() {
			e.mu.Lock() // let any copying finish
			removeTray()
			os.Exit(0)
		}()
	}
}

//go:build windows

package tray

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procRegisterClassEx       = user32.NewProc("RegisterClassExW")
	procCreateWindowEx        = user32.NewProc("CreateWindowExW")
	procDefWindowProc         = user32.NewProc("DefWindowProcW")
	procDestroyWindow         = user32.NewProc("DestroyWindow")
	procGetMessage            = user32.NewProc("GetMessageW")
	procTranslateMessage      = user32.NewProc("TranslateMessage")
	procDispatchMessage       = user32.NewProc("DispatchMessageW")
	procPostMessage           = user32.NewProc("PostMessageW")
	procPostQuitMessage       = user32.NewProc("PostQuitMessage")
	procCreatePopupMenu       = user32.NewProc("CreatePopupMenu")
	procAppendMenu            = user32.NewProc("AppendMenuW")
	procTrackPopupMenu        = user32.NewProc("TrackPopupMenu")
	procDestroyMenu           = user32.NewProc("DestroyMenu")
	procSetForegroundWindow   = user32.NewProc("SetForegroundWindow")
	procGetCursorPos          = user32.NewProc("GetCursorPos")
	procLoadImage             = user32.NewProc("LoadImageW")
	procLoadIcon              = user32.NewProc("LoadIconW")
	procRegisterWindowMessage = user32.NewProc("RegisterWindowMessageW")
	procShellNotifyIcon       = shell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandle       = kernel32.NewProc("GetModuleHandleW")
)

const (
	wmNull          = 0x0000
	wmClose         = 0x0010
	wmDestroy       = 0x0002
	wmLButtonUp     = 0x0202
	wmRButtonUp     = 0x0205
	wmLButtonDblClk = 0x0203

	// WM_APP range: private messages of the tray window.
	wmTray          = 0x8001 // Shell callback (lParam = mouse message)
	wmNotify        = 0x8002 // show the next queued balloon
	menuOpen        = 0x8003 // menu items use WM_APP ids and are dispatched directly
	menuLogs        = 0x8004
	menuQuit        = 0x8005
	ninBalloonClick = 0x0405 // NIN_BALLOONUSERCLICK, also valid with the version 3 callback

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010
	niifInfo   = 0x00000001

	mfString    = 0x00000000
	mfGrayed    = 0x00000001
	mfSeparator = 0x00000800

	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100
	tpmNoNotify    = 0x0080

	wsOverlapped   = 0x00cf0000
	imageIcon      = 1
	lrShared       = 0x8000
	idiApplication = 32512

	errClassAlreadyExists = syscall.Errno(1410)
)

type wndClassExW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   syscall.Handle
	Icon       syscall.Handle
	Cursor     syscall.Handle
	Background syscall.Handle
	MenuName   *uint16
	ClassName  *uint16
	IconSm     syscall.Handle
}

type point struct{ X, Y int32 }

type msgW struct {
	Hwnd    syscall.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

// notifyIconData mirrors NOTIFYICONDATAW. The field order and natural alignment must match the
// Win32 structure exactly.
type notifyIconData struct {
	Size            uint32
	Wnd             syscall.Handle
	ID              uint32
	Flags           uint32
	CallbackMessage uint32
	Icon            syscall.Handle
	Tip             [128]uint16
	State           uint32
	StateMask       uint32
	Info            [256]uint16
	Version         uint32
	InfoTitle       [64]uint16
	InfoFlags       uint32
	GUID            [16]byte
	BalloonIcon     syscall.Handle
}

type balloon struct{ title, body string }

type impl struct {
	opts           Options
	hwnd           syscall.Handle
	icon           syscall.Handle
	nid            notifyIconData // template used to add/re-add the icon
	taskbarCreated uint32

	pendingMu sync.Mutex
	pending   *balloon // one at a time: balloons replace each other in Windows anyway

	stopped chan struct{}
}

// start creates a hidden window and its icon on a dedicated OS thread, then returns as soon as
// the icon is in the notification area. All later shell calls happen on that same thread.
func start(opts Options) (*impl, error) {
	if opts.Tooltip == "" {
		opts.Tooltip = "Panel Tracker"
	}
	im := &impl{opts: opts, stopped: make(chan struct{})}
	ready := make(chan error, 1)
	go im.run(ready)

	select {
	case err := <-ready:
		return im, err
	case <-time.After(5 * time.Second):
		return nil, errors.New("timed out creating the tray window")
	}
}

func (im *impl) run(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(im.stopped)

	hInst := syscall.Handle(0)
	if r, _, err := procGetModuleHandle.Call(0); r != 0 {
		hInst = syscall.Handle(r)
	} else {
		ready <- fmt.Errorf("get module handle: %w", err)
		return
	}

	class, err := syscall.UTF16PtrFromString("PanelTracker.TrayWindow")
	if err != nil {
		ready <- fmt.Errorf("tray window class: %w", err)
		return
	}
	// A distinct title keeps the hidden message window apart from the real "Panel Tracker"
	// window when looking it up with FindWindow during diagnostics.
	title, err := syscall.UTF16PtrFromString("PanelTracker.TrayWindow")
	if err != nil {
		ready <- fmt.Errorf("tray window title: %w", err)
		return
	}

	// NewCallback keeps the closure alive for the lifetime of the process, which is fine: there
	// is at most one tray icon.
	wndProc := syscall.NewCallback(func(hwnd, msg, wParam, lParam uintptr) uintptr {
		return im.handle(syscall.Handle(hwnd), uint32(msg), wParam, lParam)
	})
	wc := wndClassExW{
		Size:      uint32(unsafe.Sizeof(wndClassExW{})),
		WndProc:   wndProc,
		Instance:  hInst,
		ClassName: class,
	}
	if atom, _, callErr := procRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 && callErr != errClassAlreadyExists {
		ready <- fmt.Errorf("register tray window class: %w", callErr)
		return
	}

	hwnd, _, callErr := procCreateWindowEx.Call(0,
		uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)), wsOverlapped,
		0, 0, 0, 0, 0, 0, uintptr(hInst), 0)
	if hwnd == 0 {
		ready <- fmt.Errorf("create tray window: %w", callErr)
		return
	}
	im.hwnd = syscall.Handle(hwnd)

	im.icon = loadIcon(hInst)
	if im.icon == 0 {
		ready <- errors.New("load tray icon")
		return
	}
	taskbar, _, _ := procRegisterWindowMessage.Call(uintptr(unsafe.Pointer(mustUTF16("TaskbarCreated"))))
	im.taskbarCreated = uint32(taskbar)
	im.nid = im.iconData()

	if err := im.shellCall(nimAdd, im.nid); err != nil {
		ready <- fmt.Errorf("add tray icon: %w", err)
		return
	}
	ready <- nil

	var m msgW
	for {
		r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		switch int32(r) {
		case -1:
			im.opts.Log.Warn("tray message loop failed", "op", "tray")
			return
		case 0:
			return
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func loadIcon(hInst syscall.Handle) syscall.Handle {
	// The Wails build embeds build/windows/icon.ico as the first icon resource. `go run` and
	// other builds without that resource fall back to the standard application icon.
	if h, _, _ := procLoadImage.Call(uintptr(hInst), 1, imageIcon, 16, 16, lrShared); h != 0 {
		return syscall.Handle(h)
	}
	h, _, _ := procLoadIcon.Call(0, idiApplication)
	return syscall.Handle(h)
}

func (im *impl) iconData() notifyIconData {
	nid := notifyIconData{
		Size:            uint32(unsafe.Sizeof(notifyIconData{})),
		Wnd:             im.hwnd,
		ID:              1,
		Flags:           nifMessage | nifIcon | nifTip,
		CallbackMessage: wmTray,
		Icon:            im.icon,
	}
	copyUTF16(nid.Tip[:], im.opts.Tooltip)
	return nid
}

func (im *impl) handle(hwnd syscall.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmTray:
		switch uint32(lParam) {
		case wmLButtonUp, wmLButtonDblClk, ninBalloonClick:
			im.call(im.opts.Actions.Open)
		case wmRButtonUp:
			im.showMenu()
		}
		return 0
	case wmNotify:
		im.showBalloon()
		return 0
	case menuOpen:
		im.call(im.opts.Actions.Open)
		return 0
	case menuLogs:
		im.call(im.opts.Actions.OpenLogs)
		return 0
	case menuQuit:
		im.call(im.opts.Actions.Quit)
		return 0
	case wmClose:
		_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
		return 0
	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}
	if im.taskbarCreated != 0 && msg == im.taskbarCreated {
		// Explorer restarted: the icon disappears with it and has to be registered again.
		if err := im.shellCall(nimAdd, im.iconData()); err != nil {
			im.opts.Log.Warn("restore tray icon", "op", "tray", "err", err)
		}
		return 0
	}
	r, _, _ := procDefWindowProc.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return r
}

func (im *impl) showMenu() {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer func() { _, _, _ = procDestroyMenu.Call(menu) }()

	im.appendItem(menu, mfString, menuOpen, "Открыть окно")
	if im.opts.Actions.Summary != nil {
		if s := safeCall(im.opts.Actions.Summary, im.opts.Log); s != "" {
			im.appendItem(menu, mfString|mfGrayed, 0, s)
		}
	}
	im.appendItem(menu, mfSeparator, 0, "")
	im.appendItem(menu, mfString, menuLogs, "Открыть папку логов")
	im.appendItem(menu, mfSeparator, 0, "")
	im.appendItem(menu, mfString, menuQuit, "Выход")

	var p point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	// SetForegroundWindow before the menu and WM_NULL after it are the standard workaround for
	// menus that cannot be dismissed by clicking outside.
	_, _, _ = procSetForegroundWindow.Call(uintptr(im.hwnd))
	cmd, _, _ := procTrackPopupMenu.Call(menu, tpmRightButton|tpmReturnCmd|tpmNoNotify,
		uintptr(p.X), uintptr(p.Y), 0, uintptr(im.hwnd), 0)
	_, _, _ = procPostMessage.Call(uintptr(im.hwnd), wmNull, 0, 0)

	switch uint32(cmd) {
	case menuOpen:
		im.call(im.opts.Actions.Open)
	case menuLogs:
		im.call(im.opts.Actions.OpenLogs)
	case menuQuit:
		im.call(im.opts.Actions.Quit)
	}
}

func (im *impl) appendItem(menu uintptr, flags, id uint32, text string) {
	p := uintptr(0)
	if text != "" {
		p = uintptr(unsafe.Pointer(mustUTF16(text)))
	}
	_, _, _ = procAppendMenu.Call(menu, uintptr(flags), uintptr(id), p)
}

// notify queues a balloon and asks the tray thread to show it. Shell_NotifyIcon is therefore
// always called from the window's own thread, never from an event pump.
func (im *impl) notify(title, body string) {
	im.pendingMu.Lock()
	im.pending = &balloon{title: title, body: body}
	im.pendingMu.Unlock()
	_, _, _ = procPostMessage.Call(uintptr(im.hwnd), wmNotify, 0, 0)
}

func (im *impl) showBalloon() {
	im.pendingMu.Lock()
	p := im.pending
	im.pending = nil
	im.pendingMu.Unlock()
	if p == nil {
		return
	}
	nid := im.iconData()
	nid.Flags = nifInfo
	nid.InfoFlags = niifInfo
	copyUTF16(nid.InfoTitle[:], p.title)
	copyUTF16(nid.Info[:], p.body)
	if err := im.shellCall(nimModify, nid); err != nil {
		im.opts.Log.Warn("native notification failed", "op", "tray", "err", err)
	}
}

func (im *impl) shellCall(code uintptr, nid notifyIconData) error {
	r, _, err := procShellNotifyIcon.Call(code, uintptr(unsafe.Pointer(&nid)))
	if r != 0 {
		return nil
	}
	if err == nil || err == syscall.Errno(0) {
		return errors.New("Shell_NotifyIcon rejected the request")
	}
	return err
}

func (im *impl) stop() {
	select {
	case <-im.stopped:
		return
	default:
	}
	_, _, _ = procPostMessage.Call(uintptr(im.hwnd), wmClose, 0, 0)
	select {
	case <-im.stopped:
	case <-time.After(3 * time.Second):
		im.opts.Log.Warn("tray thread did not stop", "op", "tray")
	}
}

// call protects the tray thread from a panic in a Wails callback.
func (im *impl) call(fn func()) {
	if fn == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			im.opts.Log.Error("tray callback panicked", "op", "tray", "panic", r)
		}
	}()
	fn()
}

func safeCall(fn func() string, log interface{ Error(string, ...any) }) (out string) {
	defer func() {
		if r := recover(); r != nil {
			log.Error("tray callback panicked", "op", "tray", "panic", r)
			out = ""
		}
	}()
	return fn()
}

func mustUTF16(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		panic(err) // strings here are constants or short UI text without NUL bytes
	}
	return p
}

func copyUTF16(dst []uint16, s string) {
	if len(dst) == 0 {
		return
	}
	n := 0
	for i, r := range utf16.Encode([]rune(s)) {
		if i >= len(dst)-1 {
			break
		}
		dst[i] = r
		n = i + 1
	}
	// Clear the tail too: the same field can be reused by a shorter notification, and a stale
	// character before the NUL would be shown to the user.
	for i := n; i < len(dst); i++ {
		dst[i] = 0
	}
}

//go:build windows

package main

// Ikon kcgdesk di system tray (pojok kanan bawah taskbar): klik kiri membuka
// panel kontrol, klik kanan membuka menu, dan notifikasi muncul saat ada yang
// me-remote. Ikon berubah selama PC sedang di-remote, sebagai pengganti
// indikator "berbagi layar" GNOME. Ditulis langsung dengan Win32.

import (
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

type trayMenuItem struct {
	Label     string
	Checked   bool
	Disabled  bool
	Default   bool // tebal; aksi klik kiri
	Separator bool
	Action    func()
}

type tray struct {
	OnClick        func()
	OnBalloonClick func()
	Menu           func() []trayMenuItem
	OnEndSession   func()    // Windows logoff / dimatikan
	IconFiles      [2]string // .ico biasa dan "sedang di-remote"

	hwnd           uintptr
	icons          [2]uintptr // 0 = biasa, 1 = sedang di-remote
	taskbarCreated uint32
	ready          chan struct{}

	mu      sync.Mutex
	active  bool
	tip     string
	balloon *[2]string // judul, isi
	added   bool
}

const (
	wmTray       = wmApp + 1 // pesan dari ikon
	wmTrayUpdate = wmApp + 2 // terapkan perubahan ikon/tooltip/notifikasi
	trayIconID   = 1
)

func newTray() *tray { return &tray{ready: make(chan struct{}), tip: "kcgdesk"} }

// Run membuat ikon lalu menjalankan antrean pesan Windows sampai Quit.
func (t *tray) Run() error {
	runtime.LockOSThread() // jendela & antrean pesan terikat ke satu thread
	defer runtime.UnlockOSThread()

	hinst, _, _ := procGetModuleHandleW.Call(0)
	className := utf16Ptr("kcgdeskTray")
	wc := wndClassEx{
		Size:      uint32(unsafe.Sizeof(wndClassEx{})),
		WndProc:   windows.NewCallback(t.wndProc),
		Instance:  hinst,
		ClassName: className,
	}
	if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("RegisterClassEx: %v", err)
	}
	hwnd, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(utf16Ptr("kcgdesk"))), 0, 0, 0, 0, 0, 0, 0, hinst, 0)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowEx: %v", err)
	}
	t.hwnd = hwnd
	r, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(utf16Ptr("TaskbarCreated"))))
	t.taskbarCreated = uint32(r)
	for i, p := range t.IconFiles {
		if p != "" {
			t.icons[i] = loadIconFile(p)
		}
	}
	if t.icons[0] == 0 { // cadangan: ikon aplikasi standar Windows
		t.icons[0], _, _ = procLoadImageW.Call(0, idiApplication, imageIcon, 0, 0, lrShared|lrDefaultSize)
	}
	if t.icons[1] == 0 {
		t.icons[1] = t.icons[0]
	}
	close(t.ready)
	t.apply() // tambahkan ikon + notifikasi yang sudah menunggu

	var m winMsg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 { // 0 = WM_QUIT, -1 = error
			return nil
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func (t *tray) wndProc(hwnd, msg, wparam, lparam uintptr) uintptr {
	switch uint32(msg) {
	case wmTray:
		switch uint32(lparam) & 0xffff {
		case wmLButtonUp:
			if t.OnClick != nil {
				go t.OnClick()
			}
		case wmRButtonUp:
			t.showMenu()
		case ninBalloonUserClick:
			if t.OnBalloonClick != nil {
				go t.OnBalloonClick()
			}
		}
		return 0
	case wmTrayUpdate:
		t.apply()
		return 0
	case wmQueryEndSession:
		return 1
	case wmEndSession:
		if wparam != 0 && t.OnEndSession != nil {
			t.OnEndSession()
		}
		return 0
	case wmClose:
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		t.deleteIcon()
		procPostQuitMessage.Call(0)
		return 0
	}
	if t.taskbarCreated != 0 && uint32(msg) == t.taskbarCreated { // Explorer dinyalakan ulang
		t.mu.Lock()
		t.added = false
		t.mu.Unlock()
		t.apply()
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wparam, lparam)
	return r
}

func (t *tray) nidLocked(flags uint32) notifyIconData {
	nid := notifyIconData{Wnd: t.hwnd, ID: trayIconID, Flags: flags, CallbackMessage: wmTray}
	nid.Size = uint32(unsafe.Sizeof(nid))
	nid.Icon = t.icons[0]
	if t.active {
		nid.Icon = t.icons[1]
	}
	copyUTF16(nid.Tip[:], t.tip)
	return nid
}

// apply menerapkan keadaan terbaru ke ikon (di thread jendela).
func (t *tray) apply() {
	t.mu.Lock()
	if !t.added {
		nid := t.nidLocked(nifMessage | nifIcon | nifTip)
		r, _, _ := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		t.added = r != 0
	}
	nid := t.nidLocked(nifIcon | nifTip)
	if b := t.balloon; b != nil && t.added {
		nid.Flags |= nifInfo
		copyUTF16(nid.InfoTitle[:], b[0])
		copyUTF16(nid.Info[:], b[1])
		nid.InfoFlags = niifUser // pakai ikon kcgdesk
		t.balloon = nil
	}
	t.mu.Unlock()
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (t *tray) deleteIcon() {
	t.mu.Lock()
	nid := t.nidLocked(0)
	t.added = false
	t.mu.Unlock()
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func (t *tray) showMenu() {
	if t.Menu == nil {
		return
	}
	items := t.Menu()
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)
	for i, it := range items {
		id := uintptr(i + 1)
		if it.Separator {
			procAppendMenuW.Call(menu, mfSeparator, 0, 0)
			continue
		}
		flags := uintptr(mfString)
		if it.Checked {
			flags |= mfChecked
		}
		if it.Disabled {
			flags |= mfGrayed
		}
		procAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(utf16Ptr(it.Label))))
		if it.Default {
			procSetMenuDefaultItem.Call(menu, id, 0)
		}
	}
	var pt winPoint
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(t.hwnd) // supaya menu tertutup saat klik di luar
	cmd, _, _ := procTrackPopupMenu.Call(menu, tpmRightButton|tpmReturnCmd|tpmNoNotify,
		uintptr(pt.X), uintptr(pt.Y), 0, t.hwnd, 0)
	procPostMessageW.Call(t.hwnd, wmNull, 0, 0)
	if cmd > 0 && int(cmd) <= len(items) && items[cmd-1].Action != nil {
		go items[cmd-1].Action()
	}
}

func (t *tray) post() {
	select {
	case <-t.ready:
		procPostMessageW.Call(t.hwnd, wmTrayUpdate, 0, 0)
	default: // ikon belum dibuat; keadaan diterapkan saat dibuat
	}
}

// Window: jendela tersembunyi milik ikon; 0 kalau belum dibuat.
func (t *tray) Window() uintptr {
	select {
	case <-t.ready:
		return t.hwnd
	default:
		return 0
	}
}

// SetState mengganti ikon (active = sedang di-remote) dan tooltip.
func (t *tray) SetState(active bool, tip string) {
	t.mu.Lock()
	changed := t.active != active || t.tip != tip
	t.active, t.tip = active, tip
	t.mu.Unlock()
	if changed {
		t.post()
	}
}

// Notify menampilkan notifikasi Windows dari ikon kcgdesk.
func (t *tray) Notify(title, text string) {
	t.mu.Lock()
	t.balloon = &[2]string{title, text}
	t.mu.Unlock()
	t.post()
}

// Quit menghapus ikon dan menghentikan Run.
func (t *tray) Quit() {
	select {
	case <-t.ready:
		procPostMessageW.Call(t.hwnd, wmClose, 0, 0)
	default:
	}
}

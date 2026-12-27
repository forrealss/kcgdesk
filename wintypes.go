package main

// Struktur dan tabel Win32 yang dipakai versi Windows. Sengaja tanpa build
// tag: tidak memanggil apa pun, jadi ukuran struktur (harus sama persis
// dengan versi C di Windows 64-bit) dan tabel tombolnya bisa diuji di Linux
// (wintypes_test.go).

// INPUT untuk SendInput: type (4 byte) + union 32 byte (rata 8) = 40 byte.
type winMouseInput struct {
	Dx, Dy    int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type winKeybdInput struct {
	Vk, Scan  uint16
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
	_         [8]byte // union INPUT seukuran MOUSEINPUT
}

type winMouseINPUT struct {
	Type uint32
	Mi   winMouseInput
}

type winKeybdINPUT struct {
	Type uint32
	Ki   winKeybdInput
}

// NOTIFYICONDATAW (Windows Vista ke atas), 976 byte di 64-bit.
type notifyIconData struct {
	Size             uint32
	Wnd              uintptr
	ID               uint32
	Flags            uint32
	CallbackMessage  uint32
	Icon             uintptr
	Tip              [128]uint16
	State            uint32
	StateMask        uint32
	Info             [256]uint16
	TimeoutOrVersion uint32
	InfoTitle        [64]uint16
	InfoFlags        uint32
	GuidItem         [16]byte
	BalloonIcon      uintptr
}

// WNDCLASSEXW, 80 byte di 64-bit.
type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type winPoint struct{ X, Y int32 }

// MSG, 48 byte di 64-bit.
type winMsg struct {
	Hwnd     uintptr
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	Pt       winPoint
	LPrivate uint32
}

// winKey: tombol Windows untuk satu keycode evdev. Kalau Scan = 0, VK yang dipakai.
type winKey struct {
	Scan uint16 // scancode set 1
	Ext  bool   // tombol "extended" (awalan E0), KEYEVENTF_EXTENDEDKEY
	VK   uint16
}

// evdevToWin menerjemahkan keycode evdev (KEY_*, dari tabel keyCodes) ke
// tombol Windows. Untuk blok utama (1..88) keycode evdev memang sama dengan
// scancode set 1 PC; sisanya tombol extended.
func evdevToWin(code int32) (winKey, bool) {
	if k, ok := winExtKeys[code]; ok {
		return k, true
	}
	if code >= 1 && code <= 88 && code != 84 && code != 85 {
		return winKey{Scan: uint16(code)}, true
	}
	return winKey{}, false
}

var winExtKeys = map[int32]winKey{
	69:  {Scan: 0x45, Ext: true}, // NumLock (tanpa E0 terbaca sebagai Pause)
	96:  {Scan: 0x1C, Ext: true}, // NumpadEnter
	97:  {Scan: 0x1D, Ext: true}, // ControlRight
	98:  {Scan: 0x35, Ext: true}, // NumpadDivide
	99:  {Scan: 0x37, Ext: true}, // PrintScreen
	100: {Scan: 0x38, Ext: true}, // AltRight (AltGr)
	102: {Scan: 0x47, Ext: true}, // Home
	103: {Scan: 0x48, Ext: true}, // ArrowUp
	104: {Scan: 0x49, Ext: true}, // PageUp
	105: {Scan: 0x4B, Ext: true}, // ArrowLeft
	106: {Scan: 0x4D, Ext: true}, // ArrowRight
	107: {Scan: 0x4F, Ext: true}, // End
	108: {Scan: 0x50, Ext: true}, // ArrowDown
	109: {Scan: 0x51, Ext: true}, // PageDown
	110: {Scan: 0x52, Ext: true}, // Insert
	111: {Scan: 0x53, Ext: true}, // Delete
	119: {VK: 0x13},              // Pause (scancode-nya urutan E1 khusus; pakai VK_PAUSE)
	125: {Scan: 0x5B, Ext: true}, // MetaLeft (tombol Windows)
	126: {Scan: 0x5C, Ext: true}, // MetaRight
	127: {Scan: 0x5D, Ext: true}, // ContextMenu
}

// winButton: tombol mouse evdev (BTN_*) -> flag MOUSEEVENTF_* tekan/lepas + mouseData.
func winButton(button int32, pressed bool) (flags, data uint32, ok bool) {
	pick := func(down, up uint32) uint32 {
		if pressed {
			return down
		}
		return up
	}
	switch button {
	case 0x110: // BTN_LEFT
		return pick(0x0002, 0x0004), 0, true
	case 0x111: // BTN_RIGHT
		return pick(0x0008, 0x0010), 0, true
	case 0x112: // BTN_MIDDLE
		return pick(0x0020, 0x0040), 0, true
	case 0x113: // BTN_SIDE (back) = XBUTTON1
		return pick(0x0080, 0x0100), 1, true
	case 0x114: // BTN_EXTRA (forward) = XBUTTON2
		return pick(0x0080, 0x0100), 2, true
	}
	return 0, 0, false
}

// wheelAccum mengubah scroll halus (piksel layar) jadi satuan roda Windows
// (120 = satu "klik", ±3 baris ≈ 100 piksel). Sisa yang belum cukup disimpan;
// dikirim per kelipatan 30 supaya aplikasi lama (yang menghitung per klik)
// tetap ikut bergulir.
type wheelAccum struct{ acc float64 }

func (w *wheelAccum) add(px float64) int32 {
	w.acc += px * 1.2
	if w.acc > -30 && w.acc < 30 {
		return 0
	}
	n := int32(w.acc/30) * 30
	w.acc -= float64(n)
	return n
}

// SYSTEM_POWER_STATUS dari GetSystemPowerStatus, 12 byte.
type systemPowerStatus struct {
	ACLine      byte // 0 = baterai, 1 = dicolok, 255 = tidak diketahui
	Flag        byte // bit 8 = sedang diisi, 128 = tidak ada baterai, 255 = tidak diketahui
	Percent     byte // 255 = tidak diketahui
	SystemFlag  byte
	Seconds     uint32 // sisa waktu; 0xffffffff = tidak diketahui
	FullSeconds uint32
}

func (p systemPowerStatus) battery() (batteryInfo, bool) {
	if p.Flag&128 != 0 || p.Percent > 100 { // 255 juga memuat bit 128
		return batteryInfo{}, false
	}
	b := batteryInfo{Pct: int(p.Percent), Plugged: p.ACLine != 0, Charging: p.Flag&8 != 0}
	if !b.Plugged && p.Seconds != 0xffffffff {
		b.Minutes = int(p.Seconds / 60)
	}
	return b, true
}

package main

import (
	"testing"
	"unsafe"
)

// Ukuran harus sama dengan struct C di Windows 64-bit; kalau beda, SendInput
// dan Shell_NotifyIcon menolak atau salah membaca datanya.
func TestWin32StructSizes(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("hanya untuk 64-bit")
	}
	for name, got := range map[string]uintptr{
		"INPUT (mouse)":    unsafe.Sizeof(winMouseINPUT{}),
		"INPUT (keyboard)": unsafe.Sizeof(winKeybdINPUT{}),
		"NOTIFYICONDATAW":  unsafe.Sizeof(notifyIconData{}),
		"WNDCLASSEXW":      unsafe.Sizeof(wndClassEx{}),
		"MSG":              unsafe.Sizeof(winMsg{}),
		"POWER":            unsafe.Sizeof(systemPowerStatus{}),
	} {
		want := map[string]uintptr{"INPUT (mouse)": 40, "INPUT (keyboard)": 40,
			"NOTIFYICONDATAW": 976, "WNDCLASSEXW": 80, "MSG": 48, "POWER": 12}[name]
		if got != want {
			t.Errorf("%s: %d byte, seharusnya %d", name, got, want)
		}
	}
	var n notifyIconData
	if off := unsafe.Offsetof(n.Info); off != 304 {
		t.Errorf("NOTIFYICONDATAW.szInfo di offset %d, seharusnya 304", off)
	}
	if off := unsafe.Offsetof(n.BalloonIcon); off != 968 {
		t.Errorf("NOTIFYICONDATAW.hBalloonIcon di offset %d, seharusnya 968", off)
	}
	var in winKeybdINPUT
	if off := unsafe.Offsetof(in.Ki); off != 8 {
		t.Errorf("INPUT.ki di offset %d, seharusnya 8", off)
	}
}

// Setiap tombol yang bisa dikirim viewer harus punya padanan di Windows.
func TestEveryKeyHasWindowsScancode(t *testing.T) {
	for name, code := range keyCodes {
		k, ok := evdevToWin(code)
		if !ok || (k.Scan == 0 && k.VK == 0) {
			t.Errorf("%s (evdev %d) tidak punya scancode Windows", name, code)
		}
	}
	for code, want := range map[string]winKey{
		"KeyA": {Scan: 0x1E}, "Enter": {Scan: 0x1C}, "NumpadEnter": {Scan: 0x1C, Ext: true},
		"ArrowLeft": {Scan: 0x4B, Ext: true}, "MetaLeft": {Scan: 0x5B, Ext: true},
		"F12": {Scan: 0x58}, "NumLock": {Scan: 0x45, Ext: true}, "Pause": {VK: 0x13},
	} {
		if got, _ := evdevToWin(keyCodes[code]); got != want {
			t.Errorf("%s: %+v, seharusnya %+v", code, got, want)
		}
	}
	for _, b := range mouseButtons {
		if _, _, ok := winButton(b, true); !ok {
			t.Errorf("tombol mouse %#x tidak punya padanan Windows", b)
		}
	}
}

func TestWheelAccum(t *testing.T) {
	var w wheelAccum
	if n := w.add(10); n != 0 { // 12 satuan: belum cukup
		t.Fatalf("scroll kecil langsung terkirim: %d", n)
	}
	if n := w.add(20); n != 30 { // total 36 -> kirim 30, sisa 6
		t.Fatalf("seharusnya 30, dapat %d", n)
	}
	if n := w.add(-100); n != -90 { // 6 - 120 = -114 -> kirim -90
		t.Fatalf("seharusnya -90, dapat %d", n)
	}
}

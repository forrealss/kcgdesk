//go:build windows

package main

// Layar dan input Windows: layar utama dibagikan (lihat capture_windows.go),
// mouse dan keyboard disuntikkan lewat SendInput.
//
// Batasan Windows untuk program biasa (bukan layanan sistem): layar kunci,
// layar login, dan jendela izin admin (UAC) tidak bisa ditangkap maupun
// dikendalikan; jendela program yang berjalan sebagai administrator bisa
// dilihat tapi tidak bisa diklik/diketik.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	errLocked        = errors.New("layar PC sedang terkunci; buka kuncinya dulu di PC")
	errSecureDesktop = errors.New("PC sedang menampilkan layar aman Windows (mis. jendela izin admin/UAC); tunggu sampai ditutup di PC")
)

type winDesktop struct {
	// OnSharing dipanggil saat berbagi layar mulai (true) atau berhenti (false).
	OnSharing func(active bool)

	mu      sync.Mutex
	sharing bool
	wheelX  wheelAccum
	wheelY  wheelAccum
}

func (d *winDesktop) Open(time.Duration) error {
	if err := d.blocked(); err != nil {
		return err
	}
	d.setSharing(true)
	return nil
}

func (d *winDesktop) CloseSession() { d.setSharing(false) }

func (d *winDesktop) setSharing(on bool) {
	d.mu.Lock()
	changed := d.sharing != on
	d.sharing = on
	d.mu.Unlock()
	if !changed {
		return
	}
	if on {
		log.Println("berbagi layar aktif")
	} else {
		log.Println("berbagi layar dimatikan (tidak ada yang tersambung)")
	}
	if d.OnSharing != nil {
		d.OnSharing(on)
	}
}

// blocked: nil kalau layar bisa dibagikan dan dikendalikan sekarang.
func (d *winDesktop) blocked() error {
	if sessionLocked() {
		return errLocked
	}
	if !inputDesktopIsDefault() {
		return errSecureDesktop
	}
	return nil
}

// CurrentStream: ukuran layar utama dalam piksel fisik (aplikasi ditandai
// DPI-aware lewat manifest, jadi skala tampilan 125%/150% tidak mengecoh).
func (d *winDesktop) CurrentStream() Stream {
	w, _, _ := procGetSystemMetrics.Call(smCxScreen)
	h, _, _ := procGetSystemMetrics.Call(smCyScreen)
	return Stream{Width: int32(w), Height: int32(h)}
}

func sendMouse(in winMouseINPUT) error {
	in.Type = inputMouse
	n, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	if n != 1 {
		return fmt.Errorf("SendInput (mouse): %v", err)
	}
	return nil
}

func sendKeys(in []winKeybdINPUT) error {
	if len(in) == 0 {
		return nil
	}
	for i := range in {
		in[i].Type = inputKeyboard
	}
	n, _, err := procSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	if int(n) != len(in) {
		return fmt.Errorf("SendInput (keyboard): %v", err)
	}
	return nil
}

// PointerMotion: koordinat absolut 0..65535 dipetakan Windows ke layar utama.
func (d *winDesktop) PointerMotion(nx, ny float64) error {
	return sendMouse(winMouseINPUT{Mi: winMouseInput{
		Dx: int32(math.Round(nx * 65535)), Dy: int32(math.Round(ny * 65535)),
		Flags: mouseeventfMove | mouseeventfAbsolute}})
}

func (d *winDesktop) PointerButton(button int32, pressed bool) error {
	flags, data, ok := winButton(button, pressed)
	if !ok {
		return nil
	}
	return sendMouse(winMouseINPUT{Mi: winMouseInput{MouseData: data, Flags: flags}})
}

func wheel(flags uint32, delta int32) error {
	return sendMouse(winMouseINPUT{Mi: winMouseInput{MouseData: uint32(delta), Flags: flags}})
}

// PointerAxis: scroll halus (piksel) -> roda Windows. dy positif = konten
// naik = roda diputar ke arah pengguna (delta negatif).
func (d *winDesktop) PointerAxis(dx, dy float64, finish bool) error {
	d.mu.Lock()
	wy, wx := d.wheelY.add(-dy), d.wheelX.add(dx)
	if finish {
		d.wheelX, d.wheelY = wheelAccum{}, wheelAccum{}
	}
	d.mu.Unlock()
	var err error
	if wy != 0 {
		err = wheel(mouseeventfWheel, wy)
	}
	if wx != 0 && err == nil {
		err = wheel(mouseeventfHWheel, wx)
	}
	return err
}

// PointerAxisDiscrete: satu langkah roda = 120. Arah vertikal dibalik
// (Windows: positif = menjauhi pengguna = ke atas).
func (d *winDesktop) PointerAxisDiscrete(axis uint32, steps int32) error {
	if axis == 0 {
		return wheel(mouseeventfWheel, -steps*120)
	}
	return wheel(mouseeventfHWheel, steps*120)
}

func keyInput(k winKey, up bool) winKeybdINPUT {
	var in winKeybdINPUT
	if k.Scan != 0 {
		in.Ki.Scan = k.Scan
		in.Ki.Flags = keyeventfScancode
		if k.Ext {
			in.Ki.Flags |= keyeventfExtendedKey
		}
	} else {
		in.Ki.Vk = k.VK
	}
	if up {
		in.Ki.Flags |= keyeventfKeyUp
	}
	return in
}

// KeyboardKeycode menekan tombol berdasarkan posisi fisiknya (scancode);
// Windows sendiri yang menerjemahkannya sesuai layout keyboard PC.
func (d *winDesktop) KeyboardKeycode(code int32, pressed bool) error {
	k, ok := evdevToWin(code)
	if !ok {
		return nil
	}
	return sendKeys([]winKeybdINPUT{keyInput(k, !pressed)})
}

// TypeRune mengetik karakter apa adanya (KEYEVENTF_UNICODE), tidak
// bergantung layout keyboard PC. Enter dan Tab lewat tombolnya.
func (d *winDesktop) TypeRune(r rune) error {
	switch r {
	case '\n', '\r':
		k := winKey{Scan: 0x1C}
		return sendKeys([]winKeybdINPUT{keyInput(k, false), keyInput(k, true)})
	case '\t':
		k := winKey{Scan: 0x0F}
		return sendKeys([]winKeybdINPUT{keyInput(k, false), keyInput(k, true)})
	}
	var in []winKeybdINPUT
	for _, u := range utf16.Encode([]rune{r}) {
		down := winKeybdINPUT{Ki: winKeybdInput{Scan: u, Flags: keyeventfUnicode}}
		up := down
		up.Ki.Flags |= keyeventfKeyUp
		in = append(in, down, up)
	}
	return sendKeys(in)
}

// sessionLocked: sesi Windows ini sedang terkunci (Win+L, layar kunci) atau
// tidak sedang aktif di layar (mis. ganti pengguna).
func sessionLocked() bool {
	const (
		wtsCurrentSession = 0xFFFFFFFF
		wtsSessionInfoEx  = 25
		wtsActive         = 0
		wtsSessionLock    = 0
	)
	var buf *byte
	var n uint32
	r, _, _ := procWTSQuerySessionInfoW.Call(0, wtsCurrentSession, wtsSessionInfoEx,
		uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&n)))
	if r == 0 || buf == nil {
		return false
	}
	defer procWTSFreeMemory.Call(uintptr(unsafe.Pointer(buf)))
	if n < 20 {
		return false
	}
	// WTSINFOEXW: Level (4 byte), lalu WTSINFOEX_LEVEL1_W di offset 8:
	// SessionId, SessionState, SessionFlags.
	b := unsafe.Slice(buf, n)
	if binary.LittleEndian.Uint32(b[0:]) != 1 {
		return false
	}
	state := binary.LittleEndian.Uint32(b[12:])
	flags := int32(binary.LittleEndian.Uint32(b[16:]))
	return state != wtsActive || flags == wtsSessionLock
}

// inputDesktopIsDefault: desktop yang sedang tampil adalah desktop biasa
// ("Default"), bukan layar aman Windows (UAC, Ctrl+Alt+Del, layar login).
func inputDesktopIsDefault() bool {
	const desktopReadObjects = 0x0001
	const uoiName = 2
	h, _, _ := procOpenInputDesktop.Call(0, 0, desktopReadObjects)
	if h == 0 {
		return false // layar aman tidak bisa dibuka program biasa
	}
	defer procCloseDesktop.Call(h)
	var name [64]uint16
	var need uint32
	r, _, _ := procGetUserObjectInfoW.Call(h, uoiName, uintptr(unsafe.Pointer(&name[0])),
		unsafe.Sizeof(name), uintptr(unsafe.Pointer(&need)))
	if r == 0 {
		return true
	}
	return strings.EqualFold(windows.UTF16ToString(name[:]), "Default")
}

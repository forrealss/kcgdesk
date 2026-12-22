//go:build windows

package main

// Clipboard Windows (teks, CF_UNICODETEXT). Perubahan dipantau lewat nomor
// urut clipboard setiap 0,5 detik, hanya selama ada viewer tersambung.
// Memori clipboard disalin dengan RtlMoveMemory, tanpa mengubah alamat
// menjadi pointer Go.

import (
	"errors"
	"runtime"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"
)

var (
	procOpenClipboard              = user32.NewProc("OpenClipboard")
	procCloseClipboard             = user32.NewProc("CloseClipboard")
	procEmptyClipboard             = user32.NewProc("EmptyClipboard")
	procGetClipboardData           = user32.NewProc("GetClipboardData")
	procSetClipboardData           = user32.NewProc("SetClipboardData")
	procIsClipboardFormatAvailable = user32.NewProc("IsClipboardFormatAvailable")
	procGetClipboardSequenceNumber = user32.NewProc("GetClipboardSequenceNumber")
	procRegisterClipboardFormatW   = user32.NewProc("RegisterClipboardFormatW")
	procGlobalAlloc                = kernel32.NewProc("GlobalAlloc")
	procGlobalFree                 = kernel32.NewProc("GlobalFree")
	procGlobalLock                 = kernel32.NewProc("GlobalLock")
	procGlobalUnlock               = kernel32.NewProc("GlobalUnlock")
	procGlobalSize                 = kernel32.NewProc("GlobalSize")
	procRtlMoveMemory              = kernel32.NewProc("RtlMoveMemory")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

type winClipboard struct {
	// owner: jendela pemilik clipboard saat kita mengisinya. Tanpa jendela,
	// EmptyClipboard mengosongkan pemiliknya dan SetClipboardData bisa ditolak
	// (dokumentasi OpenClipboard). Dipakai jendela ikon tray, karena pemilik
	// clipboard harus punya antrean pesan yang jalan.
	owner     func() uintptr
	mu        sync.Mutex
	fn        func(c clipText, init bool)
	stop      chan struct{} // nil = tidak sedang memantau
	ownSeq    uint32        // nomor urut clipboard setelah kita sendiri mengisinya
	ownText   string        // teks dari HP yang terakhir kita isikan
	secretFmt uintptr       // format penanda dari pengelola password (KeePass, dll.)
}

func newWinClipboard(owner func() uintptr) *winClipboard {
	f, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(utf16Ptr("ExcludeClipboardContentFromMonitorProcessing"))))
	return &winClipboard{owner: owner, secretFmt: f}
}

func (c *winClipboard) ClipState() (bool, string) { return true, "" }

func (c *winClipboard) SetClipboardHandler(fn func(c clipText, init bool)) {
	c.mu.Lock()
	c.fn = fn
	c.mu.Unlock()
}

func (c *winClipboard) WatchClipboard(on bool) {
	c.mu.Lock()
	if on == (c.stop != nil) {
		c.mu.Unlock()
		return
	}
	if on {
		c.stop = make(chan struct{})
		go c.poll(c.stop)
		c.mu.Unlock()
		return
	}
	close(c.stop)
	c.stop = nil
	fn := c.fn
	c.mu.Unlock()
	if fn != nil {
		fn(clipText{}, false) // tidak dipantau lagi: lupakan isi lama
	}
}

func (c *winClipboard) poll(stop chan struct{}) {
	last := clipSeq()
	c.emit(true) // isi yang sudah ada saat viewer pertama tersambung
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		seq := clipSeq()
		if seq == last {
			continue
		}
		last = seq
		c.mu.Lock()
		own := seq == c.ownSeq
		c.mu.Unlock()
		if !own { // isi dari HP sendiri tidak dikirim balik
			c.emit(false)
		}
	}
}

func (c *winClipboard) emit(init bool) {
	text, secret, err := readWinClipboard(c.secretFmt)
	if err != nil || text == "" {
		return
	}
	text = toLF(text)
	c.mu.Lock()
	fn, own := c.fn, c.ownText
	if text != own {
		c.ownText = "" // komputer menyalin teks lain; menyalin teks HP lagi nanti = salinan baru
	}
	c.mu.Unlock()
	if fn != nil && text != own { // teks dari HP sendiri tidak dikirim balik
		t, cut := limitClip(text)
		fn(clipText{Text: t, Secret: secret, Cut: cut}, init)
	}
}

func clipSeq() uint32 {
	r, _, _ := procGetClipboardSequenceNumber.Call()
	return uint32(r)
}

// openClipboard: clipboard dipakai bergantian dengan aplikasi lain; coba beberapa kali.
func openClipboard(owner uintptr) error {
	for i := 0; i < 10; i++ {
		if r, _, _ := procOpenClipboard.Call(owner); r != 0 {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errors.New("clipboard sedang dipakai aplikasi lain")
}

func readWinClipboard(secretFmt uintptr) (string, bool, error) {
	if r, _, _ := procIsClipboardFormatAvailable.Call(cfUnicodeText); r == 0 {
		return "", false, nil // bukan teks
	}
	runtime.LockOSThread() // OpenClipboard terikat ke thread pemanggil
	defer runtime.UnlockOSThread()
	if err := openClipboard(0); err != nil { // hanya membaca: tidak perlu jendela pemilik
		return "", false, err
	}
	defer procCloseClipboard.Call()
	secret := false
	if secretFmt != 0 {
		if r, _, _ := procIsClipboardFormatAvailable.Call(secretFmt); r != 0 {
			secret = true
		}
	}
	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", secret, errors.New("isi clipboard tidak terbaca")
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return "", secret, errors.New("isi clipboard tidak terbaca")
	}
	defer procGlobalUnlock.Call(h)
	size, _, _ := procGlobalSize.Call(h)
	n := int(size / 2)
	if n > maxClipBytes+2 { // cukup untuk batas teks; sisanya dipotong limitClip
		n = maxClipBytes + 2
	}
	if n == 0 {
		return "", secret, nil
	}
	buf := make([]uint16, n)
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), p, uintptr(n*2))
	for i, v := range buf {
		if v == 0 {
			buf = buf[:i]
			break
		}
	}
	return string(utf16.Decode(buf)), secret, nil
}

// SetClipboard mengisi clipboard Windows dengan teks dari HP.
func (c *winClipboard) SetClipboard(text string) error {
	owner := c.owner()
	if owner == 0 {
		return errors.New("kcgdesk di PC belum siap, coba lagi")
	}
	c.mu.Lock()
	c.ownText = toLF(text)
	c.mu.Unlock()
	if err := writeWinClipboard(owner, text); err != nil {
		return err
	}
	// Dibaca setelah clipboard ditutup: Windows masih bisa menaikkan nomornya
	// saat menutup (menambahkan format turunan seperti CF_TEXT).
	c.mu.Lock()
	c.ownSeq = clipSeq()
	c.mu.Unlock()
	return nil
}

func writeWinClipboard(owner uintptr, text string) error {
	u := append(utf16.Encode([]rune(toCRLF(text))), 0)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := openClipboard(owner); err != nil {
		return err
	}
	defer procCloseClipboard.Call()
	if r, _, _ := procEmptyClipboard.Call(); r == 0 {
		return errors.New("clipboard tidak bisa dikosongkan")
	}
	h, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(u)*2))
	if h == 0 {
		return errors.New("memori clipboard tidak cukup")
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		procGlobalFree.Call(h)
		return errors.New("memori clipboard tidak bisa dipakai")
	}
	procRtlMoveMemory.Call(p, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)*2))
	procGlobalUnlock.Call(h)
	if r, _, _ := procSetClipboardData.Call(cfUnicodeText, h); r == 0 {
		procGlobalFree.Call(h) // gagal: memori masih milik kita
		return errors.New("clipboard tidak bisa diisi")
	}
	return nil
}

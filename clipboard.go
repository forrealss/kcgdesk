package main

// Clipboard teks antara komputer yang di-remote dan viewer, lewat data
// channel "input" yang sama dengan mouse dan keyboard:
//   - komputer -> viewer: {"t":"clip","s":"...","secret":true,"cut":true,"init":true}
//     setiap ada teks disalin di komputer. init = isi yang sudah ada saat
//     viewer baru tersambung (tidak pernah disalin otomatis ke perangkatnya).
//   - viewer -> komputer: {"t":"clip","s":"...","paste":true} mengisi
//     clipboard komputer, lalu (kalau paste) menekan Ctrl+V.
// Clipboard hanya dipakai selama ada viewer tersambung, dan isinya tidak
// pernah ditulis ke log (hanya panjangnya).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pion/webrtc/v4"
)

// maxClipBytes: batas teks clipboard (UTF-8). Pesan data channel yang bisa
// dibaca Pion maksimal 64 KiB, jadi viewer juga memeriksa panjang pesannya.
const maxClipBytes = 60 << 10

// Status clipboard di Ubuntu, untuk aplikasi kcgdesk di laptop (status.json).
const (
	clipStateOn          = "on"
	clipStateOff         = "off"         // portal mendukung, tapi izin tersimpan belum mencakup clipboard
	clipStateUnsupported = "unsupported" // portal di laptop ini belum punya clipboard
)

// clipText: teks yang disalin di komputer.
type clipText struct {
	Text   string
	Secret bool // disalin dari pengelola password: viewer tidak menampilkan isinya
	Cut    bool // dipotong karena melebihi maxClipBytes
}

// clipboardBackend: clipboard komputer yang di-remote. Linux: portal GNOME
// (portal_clipboard.go), Windows: Win32 (clipboard_windows.go).
type clipboardBackend interface {
	// ClipState: clipboard bisa dipakai, atau alasannya kalau tidak (untuk viewer).
	ClipState() (ok bool, why string)
	// SetClipboard mengisi clipboard komputer dengan teks dari viewer.
	SetClipboard(text string) error
	// SetClipboardHandler: fn dipanggil setiap komputer menyalin teks, dan
	// dengan teks kosong saat isi clipboard tidak lagi diketahui (sesi
	// ditutup, pemantauan berhenti), supaya isi lama tidak dikirim ke viewer.
	SetClipboardHandler(fn func(c clipText, init bool))
	// WatchClipboard: pantau clipboard (on) selama ada viewer tersambung.
	WatchClipboard(on bool)
}

// clipRequest membaca pesan clipboard dari viewer.
func clipRequest(data []byte) (text string, paste bool, ok bool) {
	if !bytes.Contains(data, []byte(`"t":"clip"`)) {
		return "", false, false
	}
	var m struct {
		T     string `json:"t"`
		S     string `json:"s"`
		Paste bool   `json:"paste"`
	}
	if err := json.Unmarshal(data, &m); err != nil || m.T != "clip" {
		return "", false, false
	}
	return m.S, m.Paste, true
}

// clipMessage: isi clipboard komputer untuk viewer.
func clipMessage(c clipText, init bool) string {
	b, _ := json.Marshal(struct {
		T      string `json:"t"`
		S      string `json:"s"`
		Secret bool   `json:"secret,omitempty"`
		Cut    bool   `json:"cut,omitempty"`
		Init   bool   `json:"init,omitempty"`
	}{"clip", c.Text, c.Secret, c.Cut, init})
	return string(b)
}

// clipReply: jawaban untuk viewer setelah mengisi clipboard komputer.
func clipReply(paste bool, err string) string {
	b, _ := json.Marshal(struct {
		T     string `json:"t"`
		OK    bool   `json:"ok,omitempty"`
		Paste bool   `json:"paste,omitempty"`
		Err   string `json:"err,omitempty"`
	}{"clip", err == "", paste && err == "", err})
	return string(b)
}

// limitClip merapikan teks clipboard: UTF-8 yang valid, tanpa NUL di ujung,
// dan dipotong di batas karakter kalau melebihi maxClipBytes.
func limitClip(s string) (string, bool) {
	s = strings.TrimRight(strings.ToValidUTF8(s, ""), "\x00")
	if len(s) <= maxClipBytes {
		return s, false
	}
	cut := maxClipBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// Baris baru di clipboard Windows (CF_UNICODETEXT) ditulis CR-LF; di HP dan
// Linux cukup LF.
func toLF(s string) string   { return strings.ReplaceAll(s, "\r\n", "\n") }
func toCRLF(s string) string { return strings.ReplaceAll(toLF(s), "\n", "\r\n") }

// textMimes: jenis isi teks yang ditawarkan saat clipboard laptop diisi dari
// HP, sekaligus urutan pilihan saat membaca clipboard laptop.
var textMimes = []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain", "STRING", "TEXT"}

// pickTextMime memilih jenis teks terbaik dari isi clipboard; "" kalau
// isinya bukan teks (gambar, file).
func pickTextMime(mimes []string) string {
	for _, want := range textMimes {
		for _, m := range mimes {
			if strings.EqualFold(strings.ReplaceAll(m, " ", ""), want) {
				return m
			}
		}
	}
	return ""
}

// hasSecretHint: pengelola password (KeePassXC, dll.) menandai isi yang
// rahasia dengan jenis tambahan ini.
func hasSecretHint(mimes []string) bool {
	for _, m := range mimes {
		if m == "x-kde-passwordManagerHint" {
			return true
		}
	}
	return false
}

// ---------- di server ----------

func (s *server) setupClipboard(cb clipboardBackend) {
	if cb == nil {
		return
	}
	s.clip = cb
	cb.SetClipboardHandler(s.computerClip)
}

// clipCaps: untuk pesan "size" ke viewer.
func (s *server) clipCaps() (bool, string) {
	if s.clip == nil {
		return false, ""
	}
	return s.clip.ClipState()
}

// computerClip: teks baru disalin di komputer; kirim ke semua viewer.
// Teks kosong: isinya tidak diketahui lagi, lupakan yang lama.
func (s *server) computerClip(c clipText, init bool) {
	if c.Text == "" {
		s.mu.Lock()
		s.lastClip = nil
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	s.lastClip = &c
	s.mu.Unlock()
	if n := s.broadcast(clipMessage(c, init)); !init && n > 0 {
		log.Printf("clipboard: komputer menyalin teks (%d byte), dikirim ke %d viewer", len(c.Text), n)
	}
}

// sendLastClip: viewer baru tersambung mendapat isi clipboard terakhir
// (hanya kalau clipboard memang boleh dipakai).
func (s *server) sendLastClip(dc *webrtc.DataChannel) {
	if ok, _ := s.clipCaps(); !ok {
		return
	}
	s.mu.Lock()
	c := s.lastClip
	s.mu.Unlock()
	if c != nil {
		_ = dc.SendText(clipMessage(*c, true))
	}
}

// clipWatch: clipboard dipantau hanya selama ada viewer. Isi terakhir tetap
// diingat (hanya di memori) supaya viewer yang menyambung ulang mendapatkannya;
// backend melupakannya saat isinya tidak bisa dipantau lagi.
func (s *server) clipWatch() {
	if s.clip == nil {
		return
	}
	s.mu.Lock()
	n := len(s.chans)
	s.mu.Unlock()
	s.clip.WatchClipboard(n > 0)
}

// setClip: viewer mengisi clipboard komputer (dan menempelkannya kalau paste).
// reply mengirim jawaban ke viewer itu.
func (s *server) setClip(who, text string, paste bool, reply func(msg string)) {
	fail := func(msg string) { reply(clipReply(paste, msg)) }
	if s.clip == nil {
		fail("Clipboard tidak tersedia di komputer ini")
		return
	}
	if ok, why := s.clip.ClipState(); !ok {
		fail(why)
		return
	}
	if len(text) > maxClipBytes {
		fail(fmt.Sprintf("Teks terlalu panjang untuk clipboard (maks %d KB)", maxClipBytes>>10))
		return
	}
	if err := s.clip.SetClipboard(text); err != nil {
		log.Printf("viewer %s: mengisi clipboard gagal: %v", who, err)
		fail("Clipboard gagal: " + err.Error())
		return
	}
	log.Printf("viewer %s: clipboard komputer diisi (%d byte)%s", who, len(text), map[bool]string{true: ", lalu Ctrl+V"}[paste])
	if paste {
		// Beri waktu compositor/Windows mengganti pemilik clipboard sebelum Ctrl+V.
		time.Sleep(150 * time.Millisecond)
		s.pressPaste()
	}
	reply(clipReply(paste, ""))
}

// pressPaste menekan Ctrl+V di komputer.
func (s *server) pressPaste() {
	ctrl, v := keyCodes["ControlLeft"], keyCodes["KeyV"]
	_ = s.desk.KeyboardKeycode(ctrl, true)
	_ = s.desk.KeyboardKeycode(v, true)
	_ = s.desk.KeyboardKeycode(v, false)
	_ = s.desk.KeyboardKeycode(ctrl, false)
}

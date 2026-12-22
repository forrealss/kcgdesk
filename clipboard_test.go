package main

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func TestClipRequest(t *testing.T) {
	text, paste, ok := clipRequest([]byte(`{"t":"clip","s":"halo dunia 👋","paste":true}`))
	if !ok || text != "halo dunia 👋" || !paste {
		t.Fatalf("clipRequest = %q, %v, %v", text, paste, ok)
	}
	if _, paste, ok := clipRequest([]byte(`{"t":"clip","s":"x"}`)); !ok || paste {
		t.Fatalf("tanpa paste: paste=%v ok=%v", paste, ok)
	}
	for _, m := range []string{`{"t":"k","c":"KeyA","d":true}`, `{"t":"clip"`, `{"t":"clipboard","s":"x"}`, `{"t":"q","p":"tajam"}`} {
		if _, _, ok := clipRequest([]byte(m)); ok {
			t.Errorf("clipRequest(%s) seharusnya bukan pesan clipboard", m)
		}
	}
}

func TestLimitClip(t *testing.T) {
	if s, cut := limitClip("teks pendek\x00\x00"); s != "teks pendek" || cut {
		t.Errorf("NUL di ujung: %q, %v", s, cut)
	}
	if s, _ := limitClip("a\xffb"); s != "ab" {
		t.Errorf("UTF-8 rusak: %q", s)
	}
	long := strings.Repeat("é", maxClipBytes) // 2 byte per karakter
	s, cut := limitClip(long)
	if !cut || len(s) > maxClipBytes || !utf8.ValidString(s) {
		t.Fatalf("dipotong: cut=%v len=%d valid=%v", cut, len(s), utf8.ValidString(s))
	}
	if len(s) < maxClipBytes-1 {
		t.Errorf("terlalu banyak dipotong: %d", len(s))
	}
}

func TestClipLineEndings(t *testing.T) {
	for _, in := range []string{"a\nb\n", "a\r\nb\r\n", "a\r\nb\n"} {
		if got := toCRLF(in); got != "a\r\nb\r\n" {
			t.Errorf("toCRLF(%q) = %q", in, got)
		}
		if got := toLF(in); got != "a\nb\n" {
			t.Errorf("toLF(%q) = %q", in, got)
		}
	}
}

func TestPickTextMime(t *testing.T) {
	cases := []struct {
		mimes []string
		want  string
	}{
		{[]string{"text/html", "text/plain", "text/plain;charset=utf-8"}, "text/plain;charset=utf-8"},
		{[]string{"TEXT", "UTF8_STRING"}, "UTF8_STRING"},
		{[]string{"text/plain; charset=UTF-8"}, "text/plain; charset=UTF-8"},
		{[]string{"image/png", "x-special/gnome-copied-files"}, ""},
		{nil, ""},
	}
	for _, c := range cases {
		if got := pickTextMime(c.mimes); got != c.want {
			t.Errorf("pickTextMime(%v) = %q, mau %q", c.mimes, got, c.want)
		}
	}
	if !hasSecretHint([]string{"text/plain", "x-kde-passwordManagerHint"}) || hasSecretHint([]string{"text/plain"}) {
		t.Error("hasSecretHint salah")
	}
}

func TestClipMessages(t *testing.T) {
	var m map[string]any
	if err := json.Unmarshal([]byte(clipMessage(clipText{Text: "a\"b", Secret: true}, true)), &m); err != nil {
		t.Fatal(err)
	}
	if m["t"] != "clip" || m["s"] != "a\"b" || m["secret"] != true || m["init"] != true || m["cut"] != nil {
		t.Errorf("clipMessage = %v", m)
	}
	if got := clipReply(true, ""); got != `{"t":"clip","ok":true,"paste":true}` {
		t.Errorf("clipReply ok = %s", got)
	}
	if got := clipReply(true, "gagal"); got != `{"t":"clip","err":"gagal"}` {
		t.Errorf("clipReply err = %s", got)
	}
}

// fakeClip: clipboard komputer palsu.
type fakeClip struct {
	mu       sync.Mutex
	ok       bool
	why      string
	err      error
	set      []string
	watching bool
	fn       func(clipText, bool)
}

func (f *fakeClip) ClipState() (bool, string) { return f.ok, f.why }
func (f *fakeClip) SetClipboard(text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.set = append(f.set, text)
	return nil
}
func (f *fakeClip) SetClipboardHandler(fn func(clipText, bool)) { f.fn = fn }
func (f *fakeClip) WatchClipboard(on bool)                      { f.watching = on }

// keyDesk mencatat tombol yang ditekan agent.
type keyDesk struct {
	*fakeDesk
	keys []int32 // positif = ditekan, negatif = dilepas
}

func (k *keyDesk) KeyboardKeycode(code int32, pressed bool) error {
	if !pressed {
		code = -code
	}
	k.keys = append(k.keys, code)
	return nil
}

func clipServer(cb *fakeClip) (*server, *keyDesk) {
	d := &keyDesk{fakeDesk: &fakeDesk{}}
	s := &server{desk: d}
	s.setupClipboard(cb)
	return s, d
}

func TestSetClipPaste(t *testing.T) {
	cb := &fakeClip{ok: true}
	s, d := clipServer(cb)
	var replies []string
	s.setClip("hp", "halo dari HP", true, func(m string) { replies = append(replies, m) })
	if len(cb.set) != 1 || cb.set[0] != "halo dari HP" {
		t.Fatalf("clipboard = %v", cb.set)
	}
	if want := []int32{29, 47, -47, -29}; len(d.keys) != 4 || d.keys[0] != want[0] || d.keys[1] != want[1] || d.keys[2] != want[2] || d.keys[3] != want[3] {
		t.Errorf("tombol = %v, mau Ctrl+V %v", d.keys, want)
	}
	if len(replies) != 1 || replies[0] != clipReply(true, "") {
		t.Errorf("jawaban = %v", replies)
	}

	// tanpa paste: clipboard diisi, tanpa Ctrl+V
	d.keys, replies = nil, nil
	s.setClip("hp", "x", false, func(m string) { replies = append(replies, m) })
	if len(d.keys) != 0 || replies[0] != `{"t":"clip","ok":true}` {
		t.Errorf("tanpa paste: tombol %v, jawaban %v", d.keys, replies)
	}
}

func TestSetClipRefused(t *testing.T) {
	cases := []struct {
		name string
		cb   *fakeClip
		text string
		want string
	}{
		{"belum diizinkan", &fakeClip{ok: false, why: "izinkan dulu"}, "x", "izinkan dulu"},
		{"terlalu panjang", &fakeClip{ok: true}, strings.Repeat("a", maxClipBytes+1), "terlalu panjang"},
		{"gagal diisi", &fakeClip{ok: true, err: errors.New("sibuk")}, "x", "sibuk"},
	}
	for _, c := range cases {
		s, d := clipServer(c.cb)
		var replies []string
		s.setClip("hp", c.text, true, func(m string) { replies = append(replies, m) })
		if len(replies) != 1 || !strings.Contains(replies[0], `"err"`) || !strings.Contains(replies[0], c.want) {
			t.Errorf("%s: jawaban %v", c.name, replies)
		}
		if len(d.keys) != 0 {
			t.Errorf("%s: Ctrl+V tetap ditekan", c.name)
		}
	}
	// komputer tanpa clipboard sama sekali
	s := &server{desk: &keyDesk{fakeDesk: &fakeDesk{}}}
	var replies []string
	s.setClip("hp", "x", false, func(m string) { replies = append(replies, m) })
	if len(replies) != 1 || !strings.Contains(replies[0], "tidak tersedia") {
		t.Errorf("tanpa clipboard: %v", replies)
	}
	if ok, _ := s.clipCaps(); ok {
		t.Error("clipCaps tanpa backend seharusnya false")
	}
}

func TestClipLastClip(t *testing.T) {
	cb := &fakeClip{ok: true}
	s, _ := clipServer(cb)
	cb.fn(clipText{Text: "isi kecil"}, false) // komputer menyalin, belum ada viewer
	if s.lastClip == nil || s.lastClip.Text != "isi kecil" {
		t.Fatalf("lastClip = %v", s.lastClip)
	}
	cb.watching = true
	s.clipWatch() // tidak ada viewer: berhenti memantau, isi tetap diingat untuk sambung ulang
	if cb.watching || s.lastClip == nil {
		t.Errorf("watching=%v lastClip=%v", cb.watching, s.lastClip)
	}
	cb.fn(clipText{}, false) // backend: isinya tidak diketahui lagi
	if s.lastClip != nil {
		t.Errorf("teks kosong seharusnya melupakan isi lama: %v", s.lastClip)
	}
}

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const sec = time.Second

// touchLocked: layar mati dengan "kunci kalau disentuh", lalu laptopnya disentuh.
func touchLocked(t *testing.T) (*screenOff, *fakePanel, *[]screenEvent) {
	t.Helper()
	s, f, ev := newFakeScreen(t)
	if err := s.Set(true, true); err != nil {
		t.Fatal(err)
	}
	after(s, f, 2*sec, 2*sec)
	if after(s, f, 10*sec, 0) || !f.locked {
		t.Fatalf("disentuh: off=%v terkunci=%v", s.Off(), f.locked)
	}
	return s, f, ev
}

func TestTouchLocks(t *testing.T) {
	s, f, ev := touchLocked(t)
	if !reflect.DeepEqual(f.seen, []bool{true}) {
		t.Fatal("layar menyala sebelum terkunci: desktop sempat terlihat")
	}
	if !reflect.DeepEqual(*ev, []screenEvent{{true, ""}, {false, wakeGuarded}}) || f.light["eDP-1"] != 100 {
		t.Fatalf("kabar=%+v lampu=%v", *ev, f.light)
	}
	if f.awake != 1 || !f.dim {
		t.Fatalf("terkunci: tidak boleh tidur (%d), tapi layar kuncinya harus boleh padam (%v)", f.awake, f.dim)
	}
	if s.TouchedAt().IsZero() {
		t.Fatal("jam disentuh tidak dicatat")
	}
}

func TestTouchWithoutLock(t *testing.T) {
	s, f, ev := newFakeScreen(t)
	_ = s.Set(true, false)
	after(s, f, 2*sec, 2*sec)
	if after(s, f, 10*sec, 0) || f.locked || (*ev)[1].Why != wakeTouched || f.awake != 0 {
		t.Fatalf("terkunci=%v kabar=%+v bangun=%d", f.locked, *ev, f.awake)
	}
	// Diaktifkan belakangan, selagi layar sudah mati.
	_ = s.Set(true, false)
	_ = s.Set(true, true)
	if !s.LockTouch() || len(*ev) != 3 || f.awake != 1 {
		t.Fatalf("kunci=%v kabar=%+v bangun=%d", s.LockTouch(), *ev, f.awake)
	}
}

func TestTouchLockRefused(t *testing.T) {
	s, f, ev := newFakeScreen(t)
	_ = s.Set(true, true)
	after(s, f, 2*sec, 2*sec)
	f.refuse = errors.New("ditolak")
	if after(s, f, 10*sec, 0) || (*ev)[1].Why != wakeTouched || f.awake != 0 || f.light["eDP-1"] != 100 {
		t.Fatalf("gagal dikunci, layar harus tetap menyala: %+v %+v", *ev, f)
	}
}

// HP membuka kunci: layarnya gelap lagi sebelum desktopnya terbuka.
func TestUnlockGoesDarkAgain(t *testing.T) {
	s, f, ev := touchLocked(t)
	if err := s.Unlock(); err != nil {
		t.Fatal(err)
	}
	if f.locked || !s.Off() || !f.dark() || !reflect.DeepEqual(f.seen, []bool{true, true}) {
		t.Fatalf("terkunci=%v off=%v gelap saat dikunci/dibuka=%v", f.locked, s.Off(), f.seen)
	}
	if f.awake != 1 || f.dim || !s.TouchedAt().IsZero() || (*ev)[2] != (screenEvent{true, ""}) {
		t.Fatalf("bangun=%d dim=%v kabar=%+v", f.awake, f.dim, *ev)
	}
	// Masih mode yang sama: sentuhan berikutnya mengunci lagi.
	after(s, f, 2*sec, 2*sec)
	if after(s, f, 10*sec, 0) || !f.locked {
		t.Fatal("sentuhan kedua tidak mengunci")
	}
	_ = s.Unlock()
	_ = s.Set(false, false)
	if f.awake != 0 || f.dark() || !reflect.DeepEqual(f.gamma[0], linearLUT(16)) {
		t.Fatalf("setelah selesai: %+v", f)
	}
}

// Kuncinya dibuka di laptopnya sendiri: pemiliknya sudah kembali.
func TestUnlockedAtLaptop(t *testing.T) {
	s, f, ev := touchLocked(t)
	g := s.guard
	if !s.guardStep(g) {
		t.Fatal("berhenti menunggu padahal masih terkunci")
	}
	f.locked = false
	if s.guardStep(g) || f.awake != 0 || s.Off() || len(*ev) != 2 {
		t.Fatalf("bangun=%d off=%v kabar=%+v", f.awake, s.Off(), *ev)
	}
	if err := s.Unlock(); err != nil || s.Off() {
		t.Fatalf("layar tidak boleh gelap lagi: %v off=%v", err, s.Off())
	}
}

func TestUnlockRefused(t *testing.T) {
	s, f, _ := touchLocked(t)
	at := s.TouchedAt()
	f.refuse = errors.New("ditolak")
	if err := s.Unlock(); err == nil || s.Off() || f.dark() {
		t.Fatalf("masih terkunci, layar kuncinya harus terlihat: %v off=%v", err, s.Off())
	}
	if f.awake != 1 || !f.dim || s.TouchedAt() != at || s.guard == nil {
		t.Fatalf("masih menunggu dibuka: bangun=%d dim=%v", f.awake, f.dim)
	}
	f.refuse = nil
	if err := s.Unlock(); err != nil || !s.Off() || f.awake != 1 {
		t.Fatalf("percobaan kedua: %v off=%v bangun=%d", err, s.Off(), f.awake)
	}
}

// Panel yang sedang dimatikan GNOME tidak bisa digelapkan; dicoba lagi setelah
// kuncinya terbuka.
func TestUnlockDarkensAfterwards(t *testing.T) {
	s, f, _ := touchLocked(t)
	real := f.gamma
	f.gamma = map[uint32]gammaLUT{}
	s.p = &wakesOnUnlock{f, real}
	if err := s.Unlock(); err != nil || !s.Off() || !f.dark() || f.awake != 1 {
		t.Fatalf("%v off=%v bangun=%d", err, s.Off(), f.awake)
	}
}

type wakesOnUnlock struct {
	*fakePanel
	gamma map[uint32]gammaLUT
}

func (w *wakesOnUnlock) Unlock() error {
	w.fakePanel.gamma = w.gamma
	return w.fakePanel.Unlock()
}

// Dikunci dari HP selagi layarnya mati, lalu dinyalakan dari aplikasi laptop.
func TestLockWhileDark(t *testing.T) {
	s, f, ev := newFakeScreen(t)
	_ = s.Set(true, true)
	if err := s.Lock(); err != nil {
		t.Fatal(err)
	}
	for d := 10 * sec; d < 12*sec; d += sec / 4 {
		after(s, f, d, d)
	}
	if s.Off() || (*ev)[1].Why != wakeLocked || f.awake != 1 || !s.TouchedAt().IsZero() {
		t.Fatalf("off=%v kabar=%+v bangun=%d", s.Off(), *ev, f.awake)
	}
	_ = s.Set(false, false) // tidak perlu gelap lagi
	if f.awake != 0 {
		t.Fatalf("bangun=%d", f.awake)
	}
	if err := s.Unlock(); err != nil || s.Off() {
		t.Fatalf("%v off=%v", err, s.Off())
	}
}

func TestLockRequest(t *testing.T) {
	for in, want := range map[string]bool{
		`{"t":"lock"}`:                        true,
		`{"t":"screen","lock":true}`:          false,
		`{"t":"c","s":"\"t\":\"lock\""}`:      false,
		`{"t":"clip","s":"{\"t\":\"lock\"}`:   false,
		`{"t":"clip","s":"{\"t\":\"lock\"}"}`: false,
	} {
		if got := lockRequest([]byte(in)); got != want {
			t.Errorf("%s = %v", in, got)
		}
	}
}

func passwordAuth(t *testing.T, pw string) *auth {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return &auth{hash: h, fails: map[string]*failInfo{}}
}

func TestUnlockHTTP(t *testing.T) {
	s, f, _ := touchLocked(t)
	srv := &server{auth: passwordAuth(t, "password uji"), lock: s}
	call := func(h http.HandlerFunc, method, pw string) (int, string) {
		r := httptest.NewRequest(method, "/", nil)
		if pw != "" {
			r.Header.Set("Authorization", "Bearer "+pw)
		}
		w := httptest.NewRecorder()
		h(w, r)
		return w.Code, w.Body.String()
	}
	config := func() (c viewerConfig) {
		code, body := call(srv.config, "GET", "password uji")
		if err := json.Unmarshal([]byte(body), &c); code != 200 || err != nil || c.ICEServers == nil {
			t.Fatalf("config: %d %s", code, body)
		}
		return c
	}
	if c := config(); !c.Locked || !c.Unlock || time.Since(time.UnixMilli(c.Touched)) > time.Minute {
		t.Fatalf("terkunci: %+v", c)
	}
	if code, body := call(srv.config, "GET", ""); code != 401 || strings.Contains(body, "locked") {
		t.Fatalf("tanpa password, keadaan laptop tidak boleh bocor: %d %s", code, body)
	}
	for _, pw := range []string{"", "salah"} {
		if code, _ := call(srv.unlock, "POST", pw); code != 401 || !f.locked {
			t.Fatalf("password %q: %d, terkunci=%v", pw, code, f.locked)
		}
	}
	srv.noUnlock = true
	if code, _ := call(srv.unlock, "POST", "password uji"); code != 403 || !f.locked || config().Unlock {
		t.Fatalf("dilarang pemilik: %d, terkunci=%v", code, f.locked)
	}
	srv.noUnlock = false
	f.refuse = errors.New("ditolak")
	if code, body := call(srv.unlock, "POST", "password uji"); code != 503 || !strings.Contains(body, "ditolak") {
		t.Fatalf("GNOME menolak: %d %s", code, body)
	}
	f.refuse = nil
	if code, _ := call(srv.unlock, "POST", "password uji"); code != 204 || f.locked {
		t.Fatalf("password benar: %d, terkunci=%v", code, f.locked)
	}
	if c := config(); c.Locked || c.Unlock || c.Touched != 0 {
		t.Fatalf("sudah terbuka: %+v", c)
	}

	// Token di QR atau bookmark tidak boleh membuka kunci.
	f.locked = true
	tok, _ := newAuth("token", "")
	srv.auth = tok
	if code, _ := call(srv.unlock, "POST", "token"); code != 403 || !f.locked {
		t.Fatalf("mode token: %d, terkunci=%v", code, f.locked)
	}
	srv.lock = nil // mis. Windows
	if code, _ := call(srv.unlock, "POST", "token"); code != 403 {
		t.Fatalf("tanpa dukungan: %d", code)
	}
}

func TestSetLock(t *testing.T) {
	var got []string
	reply := func(m string) { got = append(got, m) }
	srv := &server{}
	srv.setLock("uji", reply)
	s, f, _ := newFakeScreen(t)
	srv.lock = s
	f.refuse = errors.New("ditolak")
	srv.setLock("uji", reply)
	f.refuse = nil
	srv.setLock("uji", reply)
	if len(got) != 2 || !strings.Contains(got[1], "ditolak") || !f.locked {
		t.Fatalf("jawaban=%v terkunci=%v", got, f.locked)
	}
}

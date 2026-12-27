package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakePanel: layar palsu. SetGamma gagal kalau keadaan semula belum disimpan,
// karena itulah yang membuat layar bisa pulih setelah kcgdesk mati mendadak.
type fakePanel struct {
	t      *testing.T
	file   string
	shell  string
	gamma  map[uint32]gammaLUT
	light  map[string]int32
	idle   time.Duration
	last   time.Time
	held   bool
	locked bool
	awake  int    // penjagaan tetap bangun yang belum dilepas
	dim    bool   // penjagaan terakhir: layar boleh meredup dan mengunci sendiri
	err    error  // GNOME tidak menjawab
	setErr error  // layar menolak digelapkan
	refuse error  // GNOME menolak mengunci atau membuka kunci
	seen   []bool // setiap dikunci atau dibuka: apakah layarnya gelap saat itu
}

func (f *fakePanel) Shell() string { return f.shell }
func (f *fakePanel) Gamma() (map[uint32]gammaLUT, error) {
	out := map[uint32]gammaLUT{}
	for id, l := range f.gamma {
		out[id] = l
	}
	return out, f.err
}
func (f *fakePanel) SetGamma(m map[uint32]gammaLUT) error {
	if len(m) == 0 {
		return nil
	}
	if _, err := os.Stat(f.file); err != nil {
		f.t.Errorf("layar diubah sebelum keadaan semula disimpan: %v", err)
	}
	for id, l := range m {
		if f.setErr != nil && l.black() {
			return f.setErr
		}
		f.gamma[id] = l
	}
	return nil
}
func (f *fakePanel) Light() (map[string]int32, error) {
	out := map[string]int32{}
	for n, v := range f.light {
		out[n] = v
	}
	return out, nil
}
func (f *fakePanel) SetLight(m map[string]int32) error {
	for n, v := range m {
		f.light[n] = v
	}
	return nil
}
func (f *fakePanel) Idle() (time.Duration, error)   { return f.idle, f.err }
func (f *fakePanel) RemoteInput() (time.Time, bool) { return f.last, f.held }
func (f *fakePanel) Locked() bool                   { return f.locked }
func (f *fakePanel) Lock() error                    { return f.setLocked(true) }
func (f *fakePanel) Unlock() error                  { return f.setLocked(false) }
func (f *fakePanel) StayAwake(dark bool) (func(), error) {
	f.awake++
	f.dim = !dark
	return func() { f.awake-- }, nil
}

func (f *fakePanel) setLocked(v bool) error {
	if f.refuse != nil {
		return f.refuse
	}
	f.seen = append(f.seen, f.dark())
	f.locked = v
	return nil
}

func (f *fakePanel) dark() bool {
	for _, l := range f.gamma {
		if !l.black() {
			return false
		}
	}
	for _, v := range f.light {
		if v != 0 {
			return false
		}
	}
	return true
}

type screenEvent struct {
	Off bool
	Why string
}

func newFakeScreen(t *testing.T) (*screenOff, *fakePanel, *[]screenEvent) {
	file := filepath.Join(t.TempDir(), "kcgdesk", "screen-off.json")
	f := &fakePanel{t: t, file: file, shell: "gnome-1", idle: time.Hour,
		gamma: map[uint32]gammaLUT{0: linearLUT(16)}, light: map[string]int32{"eDP-1": 100}}
	s := newScreenOff(f, file)
	s.tick = time.Hour // tes memanggil step sendiri
	var ev []screenEvent
	s.SetScreenHandler(func(off bool, why string) { ev = append(ev, screenEvent{off, why}) })
	return s, f, &ev
}

// after menjalankan satu pemeriksaan pada d setelah layar dimatikan, dengan
// input terakhir di komputer idle yang lalu.
func after(s *screenOff, f *fakePanel, d, idle time.Duration) (off bool) {
	f.idle = idle
	s.step(s.stop, s.since.Add(d), 0)
	return s.Off()
}

func TestScreenOffAndBack(t *testing.T) {
	s, f, ev := newFakeScreen(t)
	warm := linearLUT(16)
	warm.B = make([]uint16, 16) // Night Light: warnanya bukan bawaan
	f.gamma = map[uint32]gammaLUT{0: warm, 2: linearLUT(16)}
	if err := s.Set(true, false); err != nil {
		t.Fatal(err)
	}
	if !s.Off() || !f.dark() || f.awake != 1 {
		t.Fatalf("mati: off=%v gelap=%v tetap bangun=%d", s.Off(), f.dark(), f.awake)
	}
	if err := s.Set(true, false); err != nil || f.awake != 1 {
		t.Fatalf("diminta dua kali: %v, tetap bangun=%d", err, f.awake)
	}
	if err := s.Set(false, false); err != nil {
		t.Fatal(err)
	}
	if s.Off() || f.awake != 0 || f.light["eDP-1"] != 100 ||
		!reflect.DeepEqual(f.gamma, map[uint32]gammaLUT{0: warm, 2: linearLUT(16)}) {
		t.Fatalf("menyala lagi: %+v", f)
	}
	if _, err := os.Stat(f.file); !os.IsNotExist(err) {
		t.Fatalf("file keadaan semula masih ada: %v", err)
	}
	if want := []screenEvent{{true, ""}, {false, ""}}; !reflect.DeepEqual(*ev, want) {
		t.Fatalf("kabar = %+v", *ev)
	}
}

func TestScreenTouchedWakes(t *testing.T) {
	const sec = time.Second
	s, f, ev := newFakeScreen(t)
	if err := s.Set(true, false); err != nil {
		t.Fatal(err)
	}
	// Baru menekan tombol di laptop: tangan masih menggerakkan mouse.
	if !after(s, f, sec/2, 0) || !after(s, f, sec, 0) {
		t.Fatal("layar menyala lagi padahal tangan baru melepas mouse")
	}
	// Diam 2 detik, lalu disentuh.
	if !after(s, f, 3*sec, 2*sec) || !after(s, f, 60*sec, 59*sec) {
		t.Fatal("layar menyala tanpa disentuh")
	}
	if after(s, f, 61*sec, sec/10) || !reflect.DeepEqual(*ev, []screenEvent{{true, ""}, {false, wakeTouched}}) {
		t.Fatalf("disentuh tapi tetap mati: %+v", *ev)
	}
	if f.light["eDP-1"] != 100 || f.awake != 0 {
		t.Fatalf("belum kembali: %+v", f)
	}
}

func TestScreenRestlessHandWakes(t *testing.T) {
	const sec = time.Second
	s, f, _ := newFakeScreen(t)
	_ = s.Set(true, false)
	// Orangnya berubah pikiran dan terus menggoyang mouse tanpa berhenti.
	for d := sec / 4; d < 5*sec; d += sec / 4 {
		if !after(s, f, d, 0) {
			t.Fatalf("menyala terlalu cepat, setelah %s", d)
		}
	}
	after(s, f, 5*sec, 0)
	if after(s, f, 5*sec+sec/4, 0) {
		t.Fatal("mouse terus digoyang, tapi layar tidak menyala")
	}
}

func TestScreenIgnoresRemoteInput(t *testing.T) {
	const sec = time.Second
	s, f, ev := newFakeScreen(t)
	_ = s.Set(true, false)
	after(s, f, 2*sec, 2*sec) // siap mendeteksi sentuhan
	at := func(d time.Duration) time.Time { return s.since.Add(d) }

	f.last = at(10 * sec) // HP menggerakkan kursor
	if !after(s, f, 10*sec+sec/10, 0) {
		t.Fatal("input dari HP dianggap sentuhan di laptop")
	}
	if !after(s, f, 11*sec, sec*2/10) { // GNOME baru memprosesnya 0,8 detik kemudian
		t.Fatal("input HP yang terlambat diproses dianggap sentuhan")
	}
	f.held = true // HP menahan Backspace: GNOME mengulanginya sendiri
	if !after(s, f, 20*sec, 0) {
		t.Fatal("tombol yang ditahan dari HP dianggap sentuhan")
	}
	f.held, f.last = false, at(21*sec)
	if !after(s, f, 21*sec, 0) || !after(s, f, 30*sec, 9*sec) {
		t.Fatal("menyala padahal tidak disentuh")
	}
	if after(s, f, 31*sec, 0) || (*ev)[1].Why != wakeTouched { // HP diam, laptop disentuh
		t.Fatalf("sentuhan di laptop terlewat setelah input HP: %+v", *ev)
	}
}

// Tidak ada perubahan dari luar yang membuat layar tertinggal terang, dan
// keadaan terbarulah yang dikembalikan.
func TestScreenKeepsDark(t *testing.T) {
	const sec = time.Second
	s, f, _ := newFakeScreen(t)
	_ = s.Set(true, false)
	night := linearLUT(16)
	night.G = make([]uint16, 16)
	f.gamma[0] = night        // Night Light mengganti warna
	f.gamma[3] = linearLUT(8) // monitor eksternal dicolok
	f.gamma[4] = gammaLUT{}   // monitor tanpa tabel warna: dilewati
	f.light["eDP-1"] = 250    // kecerahan diubah dari HP lewat menu GNOME
	for d := 60 * sec; !f.dark(); d += sec / 4 {
		if d > 62*sec || !after(s, f, d, d) {
			t.Fatalf("tidak digelapkan lagi: %+v", f)
		}
	}
	_ = s.Set(false, false)
	if !reflect.DeepEqual(f.gamma, map[uint32]gammaLUT{0: night, 3: linearLUT(8), 4: {}}) || f.light["eDP-1"] != 250 {
		t.Fatalf("yang dikembalikan bukan keadaan terbaru: %+v", f)
	}
}

func TestScreenWakeReasons(t *testing.T) {
	const sec = time.Second
	for why, run := range map[string]func(s *screenOff, f *fakePanel){
		wakeLocked: func(s *screenOff, f *fakePanel) {
			f.locked = true
			for d := 10 * sec; d < 12*sec; d += sec / 4 {
				after(s, f, d, d)
			}
		},
		wakeSlept: func(s *screenOff, f *fakePanel) {
			s.step(s.stop, s.since.Add(10*sec), 40*time.Minute)
		},
		wakeError: func(s *screenOff, f *fakePanel) {
			f.err = errors.New("tidak menjawab")
			for d := 10 * sec; d < 13*sec; d += sec / 4 {
				after(s, f, d, d)
			}
		},
	} {
		s, f, ev := newFakeScreen(t)
		_ = s.Set(true, false)
		stop := s.stop
		run(s, f)
		if s.Off() || len(*ev) != 2 || (*ev)[1].Why != why {
			t.Errorf("%s: off=%v kabar=%+v", why, s.Off(), *ev)
		}
		if s.step(stop, time.Now(), 0) { // pemeriksa lama harus berhenti
			t.Errorf("%s: pemeriksa masih jalan", why)
		}
	}
}

func TestScreenRefuses(t *testing.T) {
	s, f, ev := newFakeScreen(t)
	f.locked = true
	if err := s.Set(true, false); err == nil {
		t.Error("layar terkunci harus ditolak")
	}
	f.locked, f.setErr = false, errors.New("ditolak")
	if err := s.Set(true, false); err == nil || s.Off() || f.awake != 0 || f.light["eDP-1"] != 100 {
		t.Errorf("gagal digelapkan: err=%v %+v", err, f)
	}
	f.setErr, f.gamma = nil, map[uint32]gammaLUT{0: {}} // driver tanpa tabel warna
	if err := s.Set(true, false); err == nil || s.Supported() == nil {
		t.Error("layar tanpa tabel warna harus ditolak")
	}
	if len(*ev) != 0 {
		t.Errorf("kabar = %+v", *ev)
	}
}

func TestScreenAlreadyBlack(t *testing.T) {
	s, f, _ := newFakeScreen(t)
	f.gamma[0] = blackLUT(16)
	_ = s.Set(true, false)
	_ = s.Set(false, false)
	if !reflect.DeepEqual(f.gamma[0], linearLUT(16)) {
		t.Fatalf("layar dikembalikan ke hitam: %+v", f.gamma[0])
	}
}

func TestScreenRecover(t *testing.T) {
	crash := func(t *testing.T) (*screenOff, *fakePanel) {
		s, f, _ := newFakeScreen(t)
		if err := s.Set(true, false); err != nil {
			t.Fatal(err)
		}
		return newScreenOff(f, f.file), f // kcgdesk baru; yang lama mati tanpa sempat menyalakan layar
	}
	t.Run("GNOME yang sama", func(t *testing.T) {
		s, f := crash(t)
		s.Recover()
		if f.light["eDP-1"] != 100 || !reflect.DeepEqual(f.gamma[0], linearLUT(16)) {
			t.Fatalf("tidak dipulihkan: %+v", f)
		}
		if _, err := os.Stat(f.file); !os.IsNotExist(err) {
			t.Fatal("file masih ada")
		}
	})
	t.Run("laptop dinyalakan ulang", func(t *testing.T) {
		s, f := crash(t)
		other := linearLUT(16)
		other.R = make([]uint16, 16)
		f.shell, f.gamma = "gnome-2", map[uint32]gammaLUT{0: other}
		s.Recover()
		if f.light["eDP-1"] != 100 || !reflect.DeepEqual(f.gamma[0], other) {
			t.Fatalf("hanya lampu latar yang boleh dikembalikan: %+v", f)
		}
	})
	t.Run("Ubuntu menyalakan lampu seadanya", func(t *testing.T) {
		s, f := crash(t) // saat boot, lampu yang tersimpan mati dinaikkan ke 5%
		f.shell, f.light["eDP-1"] = "gnome-2", 40
		s.Recover()
		if f.light["eDP-1"] != 100 {
			t.Fatalf("lampu masih redup: %d", f.light["eDP-1"])
		}
	})
	t.Run("sudah dibuat lebih terang", func(t *testing.T) {
		s, f := crash(t)
		f.shell, f.light["eDP-1"] = "gnome-2", 300
		s.Recover()
		if f.light["eDP-1"] != 300 {
			t.Fatalf("kecerahan pilihan user tertimpa: %d", f.light["eDP-1"])
		}
	})
	t.Run("GNOME belum siap", func(t *testing.T) {
		s, f := crash(t)
		f.shell = ""
		s.Recover()
		if _, err := os.Stat(f.file); err != nil {
			t.Fatal("file terhapus padahal layar belum dipulihkan")
		}
	})
	t.Run("tidak pernah gelap", func(t *testing.T) {
		s, f, _ := newFakeScreen(t)
		s.Recover()
		if f.light["eDP-1"] != 100 {
			t.Fatalf("%+v", f)
		}
	})
}

func TestScreenRequest(t *testing.T) {
	for in, want := range map[string][3]bool{ // off, lock, ok
		`{"t":"screen","off":true}`:             {true, false, true},
		`{"t":"screen","off":true,"lock":true}`: {true, true, true},
		`{"t":"screen","off":false}`:            {false, false, true},
		`{"t":"screen"}`:                        {false, false, true},
		`{"t":"audio","on":true}`:               {},
		`{"t":"c","s":"\"t\":\"screen\""}`:      {},
		`{"t":"screen",`:                        {},
	} {
		if off, lock, ok := screenRequest([]byte(in)); off != want[0] || lock != want[1] || ok != want[2] {
			t.Errorf("%s = %v %v %v", in, off, lock, ok)
		}
	}
}

func TestSetScreenReply(t *testing.T) {
	var got []string
	reply := func(m string) { got = append(got, m) }
	srv := &server{}
	srv.setScreen("uji", true, false, reply)
	if !strings.Contains(got[0], `"off":false`) || !strings.Contains(got[0], `"err":`) {
		t.Fatalf("tanpa dukungan: %s", got[0])
	}
	s, f, _ := newFakeScreen(t)
	var app []bool
	srv.setupScreen(s, func(off bool) { app = append(app, off) })
	srv.setScreen("uji", true, true, reply)
	srv.setScreen("uji", false, true, reply)
	f.locked = true
	srv.setScreen("uji", true, false, reply)
	if got[1] != `{"t":"screen","off":true,"lock":true}` || got[2] != `{"t":"screen","off":false}` || !strings.Contains(got[3], "terkunci") {
		t.Fatalf("jawaban = %v", got[1:])
	}
	if !reflect.DeepEqual(app, []bool{true, false}) {
		t.Fatalf("kabar ke aplikasi laptop = %v", app)
	}
}

package main

// Layar mati: layar fisik komputer digelapkan, tapi tetap dibagikan ke viewer
// dan komputernya tetap bangun, jadi HP bisa menyambung kapan saja.
//
// Gambar untuk viewer diambil dari compositor (GNOME), sebelum dikirim ke
// panel. Jadi cukup panelnya yang dibuat gelap: tabel warnanya diisi nol
// (semua warna jadi hitam) dan lampu latarnya dimatikan. Panel sengaja tidak
// dimatikan lewat PowerSaveMode GNOME: selama panel mati, GNOME 50 menggambar
// tanpa rem (terukur ±2.700 gambar per detik selama ada animasi, padahal
// layarnya 144 Hz), jadi laptop malah panas dan boros.
//
// Komputer yang tidur atau hibernate tidak bisa dibagikan sama sekali, jadi
// keduanya dicegah selama layar mati.
//
// Layar menyala lagi kalau diminta, kalau komputernya disentuh, terkunci, atau
// baru bangun dari sleep, dan saat kcgdesk berhenti. Keadaan semula disimpan ke
// file sebelum layar digelapkan, supaya bisa dipulihkan kalau kcgdesk mati
// mendadak.
//
// Kunci kalau disentuh (bawaan): komputer dikunci dulu, baru layarnya menyala,
// jadi yang menyentuhnya hanya melihat layar kunci. Kalau HP lalu membuka
// kuncinya (lock.go), layarnya kembali gelap.
//
// Pesan di data channel "input":
//   - viewer -> komputer: {"t":"screen","off":true,"lock":true}
//   - komputer -> viewer: {"t":"screen","off":true,"lock":true,"why":"touched","err":"..."}

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// Sebab layar menyala lagi tanpa diminta.
const (
	wakeTouched = "touched" // keyboard, mouse, atau touchpad komputer disentuh
	wakeGuarded = "guarded" // disentuh, dan sudah dikunci sebelum layarnya menyala
	wakeLocked  = "locked"  // layar dikunci: harus terlihat untuk membukanya
	wakeSlept   = "slept"   // komputer baru bangun dari sleep (mis. layar laptop dibuka)
	wakeError   = "error"   // GNOME tidak menjawab: jangan sampai tertinggal gelap
)

const (
	screenTick = 250 * time.Millisecond
	// remoteMargin: input dari HP baru dihitung GNOME sesaat setelah dikirim,
	// lebih lama lagi kalau GNOME sedang sibuk.
	remoteMargin = time.Second
	// Setelah menekan tombol di laptop, tangan biasanya masih menyentuh mouse.
	// Sentuhan baru dianggap "nyalakan lagi" setelah laptop diam sebentar, atau
	// setelah armLimit kalau tangannya tidak juga diam.
	quietFirst = 1500 * time.Millisecond
	armLimit   = 5 * time.Second
)

// gammaLUT: tabel warna satu jalur layar. Semua nol = layar hitam.
type gammaLUT struct {
	R, G, B []uint16
}

func (l gammaLUT) black() bool {
	for _, ch := range [][]uint16{l.R, l.G, l.B} {
		for _, v := range ch {
			if v != 0 {
				return false
			}
		}
	}
	return true
}

func blackLUT(n int) gammaLUT {
	return gammaLUT{make([]uint16, n), make([]uint16, n), make([]uint16, n)}
}

// linearLUT: warna apa adanya.
func linearLUT(n int) gammaLUT {
	ramp := func() []uint16 {
		v := make([]uint16, n)
		for i := range v {
			v[i] = uint16(i * 0xffff / max(n-1, 1))
		}
		return v
	}
	return gammaLUT{ramp(), ramp(), ramp()}
}

// screenPanel: layar fisik komputer (Linux: Mutter, lihat screenoff_linux.go).
type screenPanel interface {
	// Shell: tanda pengenal sesi GNOME yang sedang jalan. Tabel warna kembali
	// normal sendiri kalau GNOME dimulai ulang; lampu latar tidak.
	Shell() string
	// Gamma: tabel warna semua layar yang sedang menyala.
	Gamma() (map[uint32]gammaLUT, error)
	SetGamma(map[uint32]gammaLUT) error
	// Light: terang lampu latar per layar; 0 = mati. Kosong kalau tidak bisa
	// diatur (mis. monitor eksternal).
	Light() (map[string]int32, error)
	SetLight(map[string]int32) error
	// Idle: lama tidak ada input apa pun, dari komputer maupun dari HP.
	Idle() (time.Duration, error)
	// RemoteInput: kapan HP terakhir mengirim input, dan apakah HP sedang
	// menahan tombol keyboard (pengulangannya juga dihitung sebagai input).
	RemoteInput() (last time.Time, held bool)
	Locked() bool
	// Lock mengunci layar, Unlock membukanya tanpa password komputer. Keduanya
	// kembali setelah benar-benar terjadi.
	Lock() error
	Unlock() error
	// StayAwake mencegah komputer tidur atau hibernate, dan kalau dark juga
	// mencegahnya meredup atau mengunci sendiri.
	StayAwake(dark bool) (release func(), err error)
}

// screenSwitch: yang dipakai server untuk viewer (dipisah supaya bisa diuji).
type screenSwitch interface {
	// Set mematikan (off) atau menyalakan layar. lock: kunci kalau disentuh.
	Set(off, lock bool) error
	Off() bool
	LockTouch() bool // selama layar mati: sentuhan mengunci komputer
	// SetScreenHandler: fn dipanggil setiap layar dimatikan atau menyala lagi.
	// why kosong kalau memang diminta.
	SetScreenHandler(fn func(off bool, why string))
}

// screenState: keadaan layar sebelum digelapkan.
type screenState struct {
	Shell string              `json:"shell"`
	Gamma map[uint32]gammaLUT `json:"gamma"`
	Light map[string]int32    `json:"light"`
}

type screenOff struct {
	p    screenPanel
	file string        // keadaan semula selama layar gelap
	tick time.Duration // jarak antar-pemeriksaan
	off  atomic.Bool

	mu        sync.Mutex // satu perubahan pada satu waktu; melindungi field di bawah
	handler   func(off bool, why string)
	orig      screenState
	release   func() // boleh tidur lagi (StayAwake); nil = tidak sedang dicegah
	stop      chan struct{}
	since     time.Time
	armed     time.Time // sentuhan setelah saat ini menyalakan layar; nol = belum siap
	ticks     int
	fails     int
	lockTouch bool          // kunci kalau disentuh
	guard     chan struct{} // terkunci selagi layar mati: menunggu kuncinya dibuka; nil = tidak
	touchedAt time.Time     // terkunci karena disentuh, sejak saat ini; nol = bukan karena itu
}

func newScreenOff(p screenPanel, file string) *screenOff {
	return &screenOff{p: p, file: file, tick: screenTick}
}

func (s *screenOff) SetScreenHandler(fn func(off bool, why string)) {
	s.mu.Lock()
	s.handler = fn
	s.mu.Unlock()
}

// Supported: layar komputer ini bisa digelapkan, dan sentuhan di komputernya
// bisa dideteksi untuk menyalakannya lagi.
func (s *screenOff) Supported() error {
	luts, err := s.p.Gamma()
	if err != nil {
		return err
	}
	if len(luts) == 0 {
		return errors.New("tidak ada layar yang menyala")
	}
	for _, l := range luts {
		if len(l.R) == 0 || len(l.G) != len(l.R) || len(l.B) != len(l.R) {
			return errors.New("driver layar ini tidak mendukung")
		}
	}
	_, err = s.p.Idle()
	return err
}

func (s *screenOff) Off() bool { return s.off.Load() }

func (s *screenOff) LockTouch() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lockTouch
}

// Set mematikan (off) atau menyalakan lagi layar komputer.
func (s *screenOff) Set(off, lock bool) error {
	s.mu.Lock()
	was := s.off.Load()
	if off == was && (!off || lock == s.lockTouch) {
		s.endGuard() // off=false: jangan digelapkan lagi setelah kuncinya dibuka
		s.mu.Unlock()
		return nil
	}
	switch {
	case !off:
		s.light()
	case !was:
		var err error
		if s.p.Locked() {
			err = errors.New("layar sedang terkunci")
		} else {
			err = s.darken()
		}
		if err != nil {
			s.mu.Unlock()
			return err
		}
	}
	if off {
		s.lockTouch = lock
	}
	s.mu.Unlock()
	if off != was {
		s.changed(off, "")
	}
	return nil
}

// Close: kcgdesk berhenti; layar tidak boleh tertinggal gelap.
func (s *screenOff) Close() { _ = s.Set(false, false) }

func (s *screenOff) changed(off bool, why string) {
	switch {
	case off && s.LockTouch():
		log.Println("layar: dimatikan; tetap dibagikan, dan laptop dikunci kalau disentuh")
	case off:
		log.Println("layar: dimatikan; tetap dibagikan, dan menyala lagi kalau laptop disentuh")
	case why == "":
		log.Println("layar: menyala lagi")
	default:
		log.Printf("layar: menyala lagi (%s)", map[string]string{wakeTouched: "laptop disentuh",
			wakeGuarded: "laptop disentuh, jadi dikunci dulu", wakeLocked: "layar terkunci",
			wakeSlept: "laptop baru bangun dari sleep", wakeError: "GNOME tidak menjawab"}[why])
	}
	s.mu.Lock()
	fn := s.handler
	s.mu.Unlock()
	if fn != nil {
		fn(off, why)
	}
}

func (s *screenOff) darken() error {
	if err := s.Supported(); err != nil {
		return err
	}
	st := screenState{Shell: s.p.Shell(), Gamma: map[uint32]gammaLUT{}, Light: map[string]int32{}}
	s.orig = st
	// Tetap bangun lebih dulu: GNOME menata ulang kecerahan saat ini berubah.
	s.stayAwake(true)
	if err := s.keepDark(); err != nil {
		s.light()
		return err
	}
	now := time.Now()
	s.since, s.armed, s.ticks, s.fails = now, time.Time{}, 0, 0
	s.stop = make(chan struct{})
	s.off.Store(true)
	go s.watch(s.stop, now)
	return nil
}

// stayAwake mengganti penjagaan tetap bangun yang lama, kalau ada, tanpa sela.
func (s *screenOff) stayAwake(dark bool) {
	release, err := s.p.StayAwake(dark)
	if err != nil {
		log.Printf("layar: laptop tidak bisa dijaga tetap bangun: %v", err)
	}
	s.maySleep()
	s.release = release
}

func (s *screenOff) maySleep() {
	if s.release != nil {
		s.release()
		s.release = nil
	}
}

// keepDark menggelapkan semua layar yang belum gelap. Dipanggil juga secara
// berkala, karena Night Light, monitor baru, atau tombol kecerahan bisa
// mengubahnya; perubahan itu diingat sebagai keadaan yang nanti dikembalikan.
func (s *screenOff) keepDark() error {
	luts, err := s.p.Gamma()
	if err != nil {
		return err
	}
	dark, dim := map[uint32]gammaLUT{}, map[string]int32{}
	for id, l := range luts {
		_, known := s.orig.Gamma[id]
		switch {
		case len(l.R) == 0: // monitor yang baru dicolok, tanpa tabel warna
			continue
		case !l.black():
			s.orig.Gamma[id] = l
		case !known: // sudah hitam sebelum kita sentuh: jangan sampai "dikembalikan" ke hitam
			s.orig.Gamma[id] = linearLUT(len(l.R))
		default:
			continue
		}
		dark[id] = blackLUT(len(l.R))
	}
	lamps, _ := s.p.Light() // gagal = lampunya tidak bisa diatur; layar tetap hitam
	for name, v := range lamps {
		if v > 0 {
			s.orig.Light[name] = v
			dim[name] = 0
		}
	}
	if len(dark)+len(dim) == 0 {
		return nil
	}
	// Simpan dulu, baru gelapkan: kalau kcgdesk mati di tengah jalan, keadaan
	// semula tetap diketahui.
	if err := s.save(); err != nil {
		return fmt.Errorf("keadaan layar tidak bisa disimpan: %w", err)
	}
	if err := s.p.SetGamma(dark); err != nil {
		return err
	}
	if err := s.p.SetLight(dim); err != nil {
		log.Printf("layar: lampu latar tidak bisa dimatikan: %v", err)
	}
	return nil
}

// light mengembalikan layar ke keadaan semula.
func (s *screenOff) light() {
	if s.stop != nil {
		close(s.stop)
		s.stop = nil
	}
	s.restore(s.orig)
	s.maySleep()
	s.off.Store(false)
}

func (s *screenOff) restore(st screenState) {
	for try := 1; ; try++ {
		err := errors.Join(s.p.SetLight(st.Light), s.p.SetGamma(st.Gamma))
		if err == nil {
			_ = os.Remove(s.file)
			return
		}
		if try == 5 { // filenya dibiarkan: dicoba lagi saat kcgdesk menyala
			log.Printf("layar: gagal dikembalikan: %v", err)
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (s *screenOff) watch(stop chan struct{}, prev time.Time) {
	t := time.NewTicker(s.tick)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		now := time.Now()
		// Jam monotonik berhenti selama laptop tidur, jam dinding tidak.
		slept := now.Round(0).Sub(prev.Round(0)) - now.Sub(prev)
		prev = now
		if !s.step(stop, now, slept) {
			return
		}
	}
}

// step: satu pemeriksaan selama layar mati; false kalau layar sudah menyala.
func (s *screenOff) step(stop chan struct{}, now time.Time, slept time.Duration) bool {
	s.mu.Lock()
	if s.stop == nil || s.stop != stop { // sudah dinyalakan lewat jalur lain
		s.mu.Unlock()
		return false
	}
	why := s.reason(now, slept)
	if why == "" {
		s.mu.Unlock()
		return true
	}
	var touched time.Time
	if why == wakeTouched && s.lockTouch {
		// Kunci dulu, baru nyalakan: desktopnya tidak sempat terlihat.
		if err := s.p.Lock(); err != nil {
			log.Printf("layar: disentuh, tapi gagal dikunci: %v", err)
		} else {
			why, touched = wakeGuarded, now
		}
	}
	s.light()
	if why == wakeGuarded || why == wakeLocked {
		s.startGuard(touched)
	}
	s.mu.Unlock()
	s.changed(false, why)
	return false
}

// startGuard: komputer terkunci selagi layarnya mati. Mode layar mati belum
// selesai: HP mungkin membuka kuncinya lagi, jadi komputernya tetap tidak boleh
// tidur sampai kuncinya dibuka, dari HP atau di komputernya sendiri.
func (s *screenOff) startGuard(touched time.Time) {
	s.stayAwake(false)
	s.touchedAt = touched
	s.guard = make(chan struct{})
	go func(stop chan struct{}) {
		t := time.NewTicker(4 * s.tick)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if !s.guardStep(stop) {
					return
				}
			}
		}
	}(s.guard)
}

// guardStep: satu pemeriksaan selama terkunci; false kalau sudah selesai.
func (s *screenOff) guardStep(stop chan struct{}) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guard == nil || s.guard != stop {
		return false
	}
	if s.p.Locked() {
		return true
	}
	log.Println("layar: kunci dibuka di laptop; mode layar mati selesai")
	s.endGuard()
	return false
}

// endGuard: kuncinya sudah dibuka, atau tidak ditunggu lagi.
func (s *screenOff) endGuard() {
	if s.guard != nil {
		close(s.guard)
		s.guard, s.touchedAt = nil, time.Time{}
	}
	if !s.off.Load() {
		s.maySleep()
	}
}

// ---------- kunci (dipakai lock.go) ----------

func (s *screenOff) Locked() bool { return s.p.Locked() }

// Lock mengunci komputer. Kalau layarnya sedang mati, step yang menyalakannya.
func (s *screenOff) Lock() error { return s.p.Lock() }

// TouchedAt: kapan komputer disentuh sampai terkunci; nol = bukan karena itu.
func (s *screenOff) TouchedAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.touchedAt
}

// Unlock membuka kunci atas permintaan HP. Kalau terkuncinya selagi layar mati,
// layarnya digelapkan lagi lebih dulu, jadi yang ada di depan komputer tidak
// melihat desktopnya terbuka.
func (s *screenOff) Unlock() error {
	s.mu.Lock()
	again, touched := s.guard != nil, s.touchedAt
	var darkErr error
	if again {
		darkErr = s.darken()
	}
	if err := s.p.Unlock(); err != nil { // masih terkunci: layar kuncinya harus terlihat
		if again {
			if s.off.Load() {
				s.light()
			}
			s.endGuard()
			s.startGuard(touched)
		}
		s.mu.Unlock()
		return err
	}
	if darkErr != nil { // mis. panelnya sedang dimatikan GNOME; sekarang sudah menyala
		if darkErr = s.darken(); darkErr != nil {
			log.Printf("layar: tidak bisa digelapkan lagi setelah kuncinya dibuka: %v", darkErr)
		}
	}
	s.endGuard()
	s.mu.Unlock()
	if again && darkErr == nil {
		s.changed(true, "")
	}
	return nil
}

// reason: alasan layar harus menyala sekarang; kosong = tetap mati.
func (s *screenOff) reason(now time.Time, slept time.Duration) string {
	if slept > 5*time.Second {
		return wakeSlept
	}
	idle, err := s.p.Idle()
	if err == nil {
		touched := s.touched(now, idle)
		if s.ticks++; touched || s.ticks%4 == 0 { // tiap detik
			if s.p.Locked() {
				return wakeLocked
			}
		}
		if touched {
			return wakeTouched
		}
		if s.ticks%4 == 0 {
			err = s.keepDark()
		}
	}
	if err == nil {
		s.fails = 0
	} else if s.fails++; s.fails >= 8 {
		log.Printf("layar: %v", err)
		return wakeError
	}
	return ""
}

// touched: ada yang menyentuh komputernya langsung. GNOME hanya memberi tahu
// kapan input terakhir masuk, dari mana pun; input yang bukan dari HP berarti
// dari komputernya sendiri.
func (s *screenOff) touched(now time.Time, idle time.Duration) bool {
	last, held := s.p.RemoteInput()
	at := now.Add(-idle)
	remote := held || !at.After(last.Add(remoteMargin))
	if s.armed.IsZero() {
		if remote || idle >= quietFirst || now.Sub(s.since) >= armLimit {
			s.armed = now
		}
		return false
	}
	return !remote && at.After(s.armed)
}

func (s *screenOff) save() error {
	b, err := json.Marshal(s.orig)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.file), 0o700); err != nil {
		return err
	}
	return writeAtomic(s.file, b)
}

// Recover dipanggil saat kcgdesk baru menyala: kalau kcgdesk sebelumnya mati
// mendadak selagi layar gelap, layarnya dinyalakan lagi.
func (s *screenOff) Recover() {
	b, err := os.ReadFile(s.file)
	if err != nil {
		return
	}
	var st screenState
	if err := json.Unmarshal(b, &st); err != nil {
		_ = os.Remove(s.file)
		return
	}
	shell := s.p.Shell()
	if shell == "" { // GNOME belum siap; filenya dibiarkan untuk lain kali
		return
	}
	if st.Shell != shell {
		// GNOME sudah dimulai ulang (mis. laptop dinyalakan ulang): tabel
		// warnanya sudah normal, hanya lampu latar yang mungkin masih redup.
		st.Gamma = nil
		lamps, _ := s.p.Light()
		for name, v := range lamps {
			if v >= st.Light[name] {
				delete(st.Light, name)
			}
		}
	}
	log.Println("layar: kcgdesk sebelumnya berhenti mendadak selagi layar mati; layar dinyalakan lagi")
	s.restore(st)
}

// ---------- pesan & server ----------

// screenRequest membaca pesan {"t":"screen","off":true,"lock":true} dari viewer.
func screenRequest(data []byte) (off, lock, ok bool) {
	if !bytes.Contains(data, []byte(`"t":"screen"`)) {
		return false, false, false
	}
	var m struct {
		T    string `json:"t"`
		Off  bool   `json:"off"`
		Lock bool   `json:"lock"`
	}
	if err := json.Unmarshal(data, &m); err != nil || m.T != "screen" {
		return false, false, false
	}
	return m.Off, m.Lock, true
}

func screenMessage(off, lock bool, why, err string) string {
	b, _ := json.Marshal(struct {
		T    string `json:"t"`
		Off  bool   `json:"off"`
		Lock bool   `json:"lock,omitempty"` // selama mati: kunci kalau disentuh
		Why  string `json:"why,omitempty"`
		Err  string `json:"err,omitempty"`
	}{"screen", off, off && lock, why, err})
	return string(b)
}

// setupScreen: setiap layar dimatikan atau menyala lagi, semua viewer dan
// aplikasi kcgdesk di laptop (onScreen, boleh nil) dikabari.
func (s *server) setupScreen(sw screenSwitch, onScreen func(off bool)) {
	if sw == nil {
		return
	}
	s.screen = sw
	sw.SetScreenHandler(func(_ bool, why string) {
		off := sw.Off() // keadaan terbaru, kalau dua perubahan datang berdekatan
		if onScreen != nil {
			onScreen(off)
		}
		if why == wakeGuarded || why == wakeLocked {
			s.announceLocked() // gambarnya ikut terputus: HP langsung ditawari membuka kunci
			return
		}
		s.broadcast(screenMessage(off, sw.LockTouch(), why, ""))
	})
}

// setScreen: viewer mematikan atau menyalakan layar komputer. reply mengirim
// jawaban ke viewer itu.
func (s *server) setScreen(who string, off, lock bool, reply func(msg string)) {
	if s.screen == nil {
		reply(screenMessage(false, false, "", "Layar komputer ini belum bisa dimatikan dari sini"))
		return
	}
	log.Printf("viewer %s: minta layar %s", who, map[bool]string{true: "dimatikan", false: "dinyalakan"}[off])
	msg := ""
	if err := s.screen.Set(off, lock); err != nil {
		log.Printf("layar: gagal: %v", err)
		msg = "Layar gagal dimatikan: " + err.Error()
	}
	reply(screenMessage(s.screen.Off(), s.screen.LockTouch(), "", msg))
}

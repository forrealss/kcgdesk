package main

// Kualitas otomatis: gambar mengikuti jaringan ke viewer (network.go).
//
// Turun: begitu paket mengantre di jaringan, kualitas langsung diturunkan ke
// tingkat yang muat. Itu harus cepat, karena yang sudah mengantre tetap harus
// lewat dulu: makin lama terlambat, makin lama gambarnya tertinggal. Kalau
// kemampuan jaringannya sudah terukur kurang, turunnya tidak menunggu macet.
// Setelah macet, kiriman berhenti sejenak sampai antreannya habis, lalu mulai
// lagi dengan gambar terbaru; tanpa itu gambar terus tertinggal beberapa detik.
//
// Naik: setiap kali jaringannya lancar cukup lama dan terukur sanggup. Kalau
// ternyata tetap macet padahal terukur sanggup, dicoba lagi setelah jeda yang
// makin panjang.

import (
	"log"
	"math"
	"sync"
	"time"
)

type autoLevel struct {
	profile
	// Key: besar gambar utuh (keyframe) dibanding tingkat lain, dalam KB. Diukur di
	// Radeon 760M dengan layar ramai (editor penuh teks dan foto).
	Key int
	// Stall: selama gambar utuh lewat, gambar di viewer berhenti, dan itu terjadi
	// tiap 2 detik. Lebih lama dari ini terasa tersendat. Di tingkat rendah lebih
	// longgar: teks yang masih terbaca lebih penting.
	Stall time.Duration
}

// autoLevels: tingkat kualitas otomatis, dari yang paling ringan.
var autoLevels = [...]autoLevel{
	{profile{Kbps: 700, FPS: 10, MaxWidth: 960, MinQP: 28}, 67, time.Hour}, // sinyal sangat lemah
	{profiles["hemat"], 100, 450 * time.Millisecond},
	{profile{Kbps: 2500, FPS: 24, MaxWidth: 1600, MinQP: 26}, 160, 350 * time.Millisecond},
	{profiles["seimbang"], 370, 300 * time.Millisecond},
	{profiles["tajam"], 370, 250 * time.Millisecond},
}

const (
	autoStart    = 3                      // tingkat awal: seimbang
	autoTick     = 200 * time.Millisecond // jarak antar-penilaian
	autoClimb    = 6 * time.Second        // lancar selama ini sebelum naik satu tingkat
	autoShort    = 3 * time.Second        // terukur kurang selama ini sebelum turun
	autoForget   = 5 * time.Minute        // tidak dipakai selama ini: mulai lagi dari tingkat awal
	backoffFirst = 20 * time.Second
	backoffMax   = 5 * time.Minute
	pauseMax     = 2 * time.Second

	queueStand  = 150 * time.Millisecond // antrean yang tidak habis-habis
	queueUrgent = 600 * time.Millisecond // antrean yang tidak boleh ditunggu; lebih lama dari gambar utuh mana pun
	queueCalm   = 50 * time.Millisecond
	lossBad     = 0.10
	lossCalm    = 0.03
	// Kiriman yang tiba secepat ini belum membuktikan apa-apa tentang batas
	// jaringannya; yang selambat ini jelas dibatasi jaringannya.
	burstFast = 30 * time.Millisecond
	burstSlow = 120 * time.Millisecond
	// staySlack: tingkat yang sudah dipakai boleh melewati batasnya sedikit,
	// supaya tidak naik turun terus di perbatasan.
	staySlack = 1.25
)

// full: kita mengirim lebih banyak daripada yang sanggup dibawa jaringan.
func (n netState) full() bool {
	if n.Falling { // sudah menyusut sendiri, mis. setelah sinyalnya sempat hilang
		return false
	}
	return n.Queue >= queueUrgent || n.Stand >= queueStand || n.Loss >= lossBad
}

func (n netState) calm() bool { return n.Ready && n.Stand <= queueCalm && n.Loss <= lossCalm }

// room: kemampuan jaringan (kbps); MaxInt kalau tidak terlihat batasnya.
func (n netState) room() int {
	room := math.MaxInt
	if n.Room > 0 && n.Burst >= burstFast {
		room = n.Room
	}
	// Kiriman besar terakhir bisa berasal dari sebelum jaringannya melambat. Kalau
	// yang kita kirim menumpuk, yang tiba itulah batasnya sekarang.
	if n.Queue >= queueStand && n.Arrived > 0 && n.Recent*4 >= n.Arrived*5 {
		room = min(room, n.Arrived)
	}
	return room
}

// drain: berapa lama sampai semua yang sudah dikirim tiba. Paket terbaru yang
// dilaporkan sudah agak lama dikirim; di belakangnya biasanya mengantre lebih
// banyak lagi.
func (n netState) drain() time.Duration {
	if room := n.room(); room < math.MaxInt {
		return max(n.Queue, time.Duration(float64(n.Flight)*8/float64(room)*float64(time.Millisecond)))
	}
	return n.Queue
}

type autoQuality struct {
	level, max int
	calmAt     time.Time     // jaringan lancar sejak
	fitAt      time.Time     // terakhir kali tingkat ini terukur muat
	doubt      bool          // terukur kurang; perlu diukur sekali lagi sebelum turun
	pause      time.Duration // berhenti mengirim selama ini sebelum tingkat baru dimulai
	holdTill   time.Time     // baru turun: antrean yang lama diberi waktu habis
	holdQueue  time.Duration
	retry      time.Time     // boleh naik lagi mulai
	backoff    time.Duration // jeda setelah kemacetan terakhir
	failedAt   time.Time
}

func newAutoQuality(now time.Time, limit int) *autoQuality {
	return &autoQuality{level: min(autoStart, limit), max: limit, calmAt: now, fitAt: now}
}

// fits: tingkat l muat di jaringan n, dilihat dari kiriman tingkat cur sekarang.
func fits(l, cur int, n netState, slack float64) bool {
	room := float64(n.room())
	if n.room() == math.MaxInt {
		return true
	}
	key := float64(n.Key) * float64(autoLevels[l].Key) / float64(autoLevels[cur].Key)
	stall := time.Duration(key * 8 / room * float64(time.Millisecond))
	return float64(autoLevels[l].Kbps) <= room*0.9*slack && stall <= time.Duration(float64(autoLevels[l].Stall)*slack)
}

// fit: tingkat tertinggi, paling tinggi from, yang muat di semua jaringan.
func (a *autoQuality) fit(from int, nets []netState) int {
	for l := from; l > 0; l-- {
		ok := true
		for _, n := range nets {
			ok = ok && fits(l, a.level, n, 1)
		}
		if ok {
			return l
		}
	}
	return 0
}

// step menilai keadaan jaringan semua viewer; true kalau tingkatnya berganti.
// Gambarnya dipakai bersama, jadi viewer dengan jaringan terburuk yang menentukan.
func (a *autoQuality) step(now time.Time, nets []netState) bool {
	full, calm, short, seen := false, len(nets) > 0, false, math.MaxInt
	var queue time.Duration
	for _, n := range nets {
		// Menurunkan kualitas hanya berguna kalau memang kiriman kita yang
		// memenuhi jaringan, bukan mis. unduhan lain di HP itu.
		ours := a.level > 0 && n.Sent*2 >= autoLevels[a.level-1].Kbps
		waiting := now.Before(a.holdTill) && n.Queue < a.holdQueue+queueStand
		full = full || (ours && !waiting && n.full())
		calm = calm && n.calm()
		short = short || (n.Burst >= burstSlow && !fits(a.level, a.level, n, staySlack))
		seen, queue = min(seen, n.Room), max(queue, n.drain())
	}
	if !short {
		a.fitAt = now
	}
	a.doubt = short && a.level > 0
	a.pause = 0
	switch {
	case full:
		if a.fit(a.level, nets) == a.level { // macet, padahal terukur muat
			a.jammed(now)
		}
		a.down(now, nets, queue)
		return true
	case a.level > a.max:
		a.set(a.max, now)
		return true
	case a.level > 0 && now.Sub(a.fitAt) >= autoShort:
		a.down(now, nets, 0)
		return true
	case !calm:
		a.calmAt = now
	case a.level < a.max && now.Sub(a.calmAt) >= autoClimb && !now.Before(a.retry):
		// Lebih dari satu tingkat sekaligus hanya kalau jelas jauh lebih longgar.
		top := a.level + 1
		for top < a.max && autoLevels[top+1].Kbps <= seen/10*6 {
			top++
		}
		if to := a.fit(top, nets); to > a.level {
			a.set(to, now)
			return true
		}
	}
	return false
}

func (a *autoQuality) set(level int, now time.Time) {
	a.level, a.calmAt, a.fitAt = level, now, now
}

// down turun paling sedikit satu tingkat, sampai yang muat. queue: lama antrean
// yang harus habis dulu.
func (a *autoQuality) down(now time.Time, nets []netState, queue time.Duration) {
	a.set(a.fit(a.level-1, nets), now)
	if queue >= queueStand {
		a.pause = min(queue, pauseMax)
	}
	a.holdQueue = queue - a.pause
	a.holdTill = now.Add(a.pause + time.Second + 3*a.holdQueue)
}

// jammed: macet padahal kemampuan jaringannya terukur cukup. Percobaan naik
// berikutnya ditunda, makin sering makin lama; yang berdekatan dihitung sekali.
func (a *autoQuality) jammed(now time.Time) {
	since := now.Sub(a.failedAt)
	switch {
	case a.backoff == 0 || since > 2*a.backoff+time.Minute:
		a.backoff = backoffFirst
	case since > 15*time.Second:
		a.backoff = min(a.backoff*2, backoffMax)
	}
	a.failedAt, a.retry = now, now.Add(a.backoff)
}

// forget: viewer pindah jaringan; kemacetan di jaringan lama tidak berlaku lagi.
func (a *autoQuality) forget(now time.Time) {
	a.retry, a.backoff, a.calmAt, a.fitAt = time.Time{}, 0, now, now
}

// ---------- server ----------

// qualityState: kualitas yang berlaku untuk gambar bersama.
type qualityState struct {
	mu      sync.Mutex
	name    string         // preset, "auto", atau "" (bawaan agent)
	auto    *autoQuality   // hanya untuk "auto"
	limits  map[string]int // tingkat tertinggi menurut tiap viewer (mis. seimbang di data seluler)
	checked time.Time
	usedAt  time.Time
}

// limit: viewer dengan batas terendah yang menentukan.
func (q *qualityState) limit() int {
	l := len(autoLevels) - 1
	for _, v := range q.limits {
		l = min(l, v)
	}
	return l
}

func autoLevelOf(name string) int {
	if name == "ringan" { // HP-nya sedang jadi kamera di data seluler
		return 0
	}
	for i, l := range autoLevels {
		if p, ok := profiles[name]; ok && p == l.profile {
			return i
		}
	}
	return len(autoLevels) - 1
}

// setAuto: viewer id memilih Otomatis. limit: preset tertinggi yang boleh
// dipakai. moved: viewer itu baru pindah jaringan.
func (s *server) setAuto(id, limit string, moved bool) {
	q := &s.quality
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	if q.limits == nil {
		q.limits = map[string]int{}
	}
	q.limits[id] = autoLevelOf(limit)
	if q.auto == nil || now.Sub(q.usedAt) > autoForget {
		q.auto = newAutoQuality(now, q.limit())
	}
	if q.auto.max = q.limit(); q.auto.level > q.auto.max {
		q.auto.level = q.auto.max
	}
	if moved {
		q.auto.forget(now)
	}
	q.auto.pause = 0
	q.name, q.usedAt = "auto", now
	s.applyAuto()
}

// applyAuto memakai tingkat sekarang dan mengabari semua viewer. q.mu dipegang.
func (s *server) applyAuto() {
	p := autoLevels[s.quality.auto.level]
	changed, err := s.capt.SetProfile(p.profile, s.quality.auto.pause)
	if err != nil {
		log.Printf("kualitas otomatis: %v", err)
		return
	}
	if changed {
		log.Printf("kualitas otomatis: %d kbps, %d fps, lebar maks %d", p.Kbps, p.FPS, p.MaxWidth)
		for _, m := range s.netProbes() {
			m.restart(time.Now())
		}
	}
	s.broadcast(s.qualityMessage())
}

// autoStep dipanggil setiap browser melaporkan paket yang tiba.
func (s *server) autoStep(now time.Time) {
	q := &s.quality
	if !q.mu.TryLock() { // kualitas sedang diganti
		return
	}
	defer q.mu.Unlock()
	if q.auto == nil || now.Sub(q.checked) < autoTick {
		return
	}
	q.checked, q.usedAt = now, now
	var nets []netState
	for _, m := range s.netProbes() {
		nets = append(nets, m.state(now))
	}
	if q.auto.step(now, nets) {
		s.applyAuto()
	} else if q.auto.doubt {
		s.capt.NeedKey()
	}
}

// measure: jaringan viewer id ikut (on) atau tidak ikut menentukan kualitas.
func (s *server) measure(id string, p *netProbe, on bool) {
	if p == nil {
		return
	}
	p.restart(time.Now())
	s.mu.Lock()
	defer s.mu.Unlock()
	if !on {
		delete(s.nets, id)
		return
	}
	if s.nets == nil {
		s.nets = map[string]*netProbe{}
	}
	s.nets[id] = p
}

func (s *server) netProbes() []*netProbe {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]*netProbe, 0, len(s.nets))
	for _, m := range s.nets {
		list = append(list, m)
	}
	return list
}

// leaveAuto: viewer pergi; batas dan jaringannya tidak ikut menentukan lagi.
func (s *server) leaveAuto(id string) {
	s.quality.mu.Lock()
	defer s.quality.mu.Unlock()
	delete(s.quality.limits, id)
	if a := s.quality.auto; a != nil {
		a.max = s.quality.limit()
	}
}

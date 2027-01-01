package main

// Penyangga suara mic HP.
//
// Paket mic dari HP tidak datang teratur. Di data seluler atau Wi-Fi yang ramai,
// paket sering tertahan puluhan sampai ratusan milidetik, lalu datang sekaligus.
// Mic virtual hanya menyangga 60 ms; setiap kali kosong, suaranya hilang dan
// penyangganya diisi ulang dari awal, jadi suaranya putus-putus.
//
// micPacer menampung paket kapan pun datangnya, lalu memberikannya ke mic virtual
// satu per satu tepat waktu:
//   - Paket telat: jedanya ditambal decoder (opusFiller), lalu suaranya lanjut
//     dari tempat terakhir. Tidak ada kata yang dibuang; hanya penundaannya yang
//     bertambah.
//   - Jaringan tenang lagi: penundaannya dikurangi, dengan melewati potongan
//     yang hening atau jauh lebih pelan daripada suara orangnya.
//   - Tertahan sangat lama: yang paling lama dibuang, supaya percakapannya tidak
//     tertinggal lebih dari micMax.
//
// Semua waktu dihitung dalam sampel 48 kHz, jam RTP Opus. "Cadangan" sebuah paket
// adalah jarak dari kedatangannya sampai saat ia harus diputar.

import (
	"fmt"
	"slices"
	"time"
)

const (
	micRate   = 48000
	micMs     = micRate / 1000
	micFill   = 20 * micMs       // panjang satu potongan pengisi
	micStart  = 40 * micMs       // penundaan di awal
	micKeep   = 20 * micMs       // cadangan yang selalu disisakan
	micSoft   = 400 * micMs      // lebih dari ini, setiap potongan hening dilewati
	micMax    = 800 * micMs      // penundaan terbesar
	micStale  = 10               // sebanyak ini paket "lama" berturut-turut berarti jam HP yang mundur
	micWindow = 10 * time.Second // jaringan harus setenang ini dulu sebelum penundaan dikurangi

	// Kerasnya suara satu paket dalam dB di bawah maksimum (0 = paling keras,
	// 127 = hening). Yang sepelan micHush, atau micBelow lebih pelan daripada
	// suara orangnya, dianggap jeda dan boleh dilewati.
	micHush  = 60
	micBelow = 25
)

type micFrame struct {
	ts, dur int64 // jam HP
	level   int   // kerasnya; -1 = tidak diketahui
	data    []byte
}

type micPacer struct {
	started bool
	raw     uint32     // timestamp RTP paket terakhir yang datang, dan
	ref     int64      // nilainya setelah diperpanjang (32 bit berputar balik tiap 25 jam)
	queue   []micFrame // belum diputar, terurut menurut ts
	play    int64      // yang diputar berikutnya,
	due     time.Time  // dan kapan
	last    int64      // paket terakhir yang diputar; yang lebih lama sudah tidak berguna
	stale   int        // berapa paket berturut-turut yang begitu
	toc     byte       // jenis paket terakhir yang diputar, untuk membuat pengisi
	quiet   bool       // paket terakhir yang diputar hening
	cut     bool       // potongan sebelumnya dilewati
	hole    int64      // pengisi sejak paket terakhir, selagi orangnya bicara
	voice   float64    // kerasnya suara orangnya akhir-akhir ini

	// cadangan terkecil selama micWindow terakhir dan sebelumnya
	low, before int64
	window      time.Time
	calm        bool // sudah ada satu micWindow penuh

	stat micStat
}

// push menampung paket yang baru datang.
func (b *micPacer) push(now time.Time, ts uint32, level int, data []byte) {
	dur := opusSamples(data)
	if dur == 0 {
		return // bukan paket Opus
	}
	if !b.started {
		b.started, b.raw, b.toc = true, ts, data[0]
		b.play, b.last, b.due = -micStart, -1, now
		b.window, b.voice = now, micHush-micBelow
	}
	b.ref += int64(int32(ts - b.raw))
	b.raw = ts
	f := micFrame{ts: b.ref, dur: dur, level: level, data: data}
	if f.ts <= b.last { // penggantinya sudah diputar
		if b.stale++; b.stale < micStale {
			return
		}
		b.queue, b.last = nil, f.ts-1 // jam HP mundur: mulai lagi dari sini
		b.move(f.ts - micStart - b.play)
	}
	b.stale = 0
	at, dup := slices.BinarySearchFunc(b.queue, f.ts, func(q micFrame, ts int64) int { return int(q.ts - ts) })
	if dup {
		return
	}
	spare := f.ts - b.play + int64(b.due.Sub(now)*micMs/time.Millisecond)
	if spare < 0 { // telat: lanjutkan dari paket ini
		if back := b.play - f.ts; back > 0 {
			b.move(-back)
		}
		b.stat.late++
		spare = 0
	}
	if now.Sub(b.window) >= micWindow {
		b.before, b.low, b.window, b.calm = b.low, spare, now, true
	}
	b.low = min(b.low, spare)
	b.queue = slices.Insert(b.queue, at, f)
	for over := b.delay() - micMax; over > 0; over = b.delay() - micMax {
		if gap := b.queue[0].ts - b.play; gap > 0 {
			b.move(min(gap, over)) // jam HP melompat, atau heningnya panjang
			continue
		}
		old := b.queue[0]
		b.move(old.ts + old.dur - b.play)
		b.queue, b.last = b.queue[1:], old.ts
		b.stat.dropped += old.dur
	}
	b.stat.delay = max(b.stat.delay, b.delay())
}

// pop memberi potongan berikutnya dan panjangnya. Dipanggil tepat saat potongan
// sebelumnya habis; now adalah waktu yang dijadwalkan. Selalu ada isinya: kalau
// paketnya belum datang, isinya pengisi.
func (b *micPacer) pop(now time.Time) (data []byte, dur int64) {
	defer func() { b.due = now.Add(samples(dur)) }()
	for len(b.queue) > 0 {
		f := b.queue[0]
		if gap := f.ts - b.play; gap > 0 {
			// Bagian yang tidak ada paketnya: hilang di jalan, atau HP sengaja
			// tidak mengirim selama hening. Yang hening boleh dipersingkat.
			if skip := min(gap, b.excess()); b.quiet && skip > 0 {
				b.move(skip)
				continue
			}
			break
		}
		b.queue, b.last = b.queue[1:], f.ts
		b.play = f.ts + f.dur
		quiet := b.hush(f)
		if e := b.excess(); quiet && e >= f.dur && (!b.cut || b.delay() > micSoft) {
			b.low, b.before, b.cut = b.low-f.dur, b.before-f.dur, true
			continue
		}
		b.cut, b.quiet, b.toc = false, quiet, f.data[0]
		b.stat.filled += b.hole
		b.hole = 0
		return f.data, f.dur
	}
	b.play += micFill
	if !b.quiet {
		b.hole += micFill
	}
	return opusFiller(b.toc), micFill
}

// move memajukan (n > 0) atau memundurkan yang diputar berikutnya, tanpa
// memutar apa pun: penundaannya berkurang atau bertambah n.
func (b *micPacer) move(n int64) {
	b.play += n
	b.low -= n
	b.before -= n
}

// delay: berapa lama lagi paket terbaru selesai diputar.
func (b *micPacer) delay() int64 {
	if len(b.queue) == 0 {
		return 0
	}
	f := b.queue[len(b.queue)-1]
	return f.ts + f.dur - b.play
}

// excess: penundaan yang ternyata tidak terpakai, jadi boleh dikurangi.
func (b *micPacer) excess() int64 {
	e := b.delay() - micSoft
	if b.calm {
		e = max(e, min(b.low, b.before)-micKeep)
	}
	return e
}

// hush: apakah paket ini hening, atau jauh lebih pelan daripada suara orangnya.
func (b *micPacer) hush(f micFrame) bool {
	if len(f.data) <= 2 {
		return true // HP sendiri menyatakannya hening (DTX)
	}
	if f.level < 0 {
		return false
	}
	// Ikut naik seketika, turun perlahan (4 dB per detik).
	b.voice = min(float64(f.level), b.voice+4*float64(f.dur)/micRate, micHush-micBelow)
	b.stat.heard(f, b.voice)
	return float64(f.level) >= b.voice+micBelow
}

func samples(n int64) time.Duration { return time.Duration(n) * time.Second / micRate }

// opusSamples: panjang suara satu paket Opus (RFC 6716 bagian 3); 0 = tidak dikenal.
func opusSamples(p []byte) int64 {
	if len(p) == 0 {
		return 0
	}
	c := int64(p[0] >> 3)
	var d int64
	switch {
	case c < 12: // SILK: 10, 20, 40, 60 ms
		d = [...]int64{480, 960, 1920, 2880}[c&3]
	case c < 16: // campuran: 10, 20 ms
		d = 480 << (c & 1)
	default: // CELT: 2,5, 5, 10, 20 ms
		d = 120 << (c & 3)
	}
	switch p[0] & 3 {
	case 0:
		return d
	case 1, 2:
		return 2 * d
	}
	if len(p) < 2 {
		return 0
	}
	if n := int64(p[1]&0x3f) * d; n <= 120*micMs {
		return n
	}
	return 0
}

// opusFiller: paket 20 ms tanpa isi, sejenis dengan paket terakhir. Decoder
// menganggapnya hilang di jalan dan menambalnya sendiri: suaranya diteruskan
// sebentar lalu memudar, bukan langsung senyap.
func opusFiller(toc byte) []byte {
	c := toc >> 3
	switch {
	case c < 12:
		c = c&^3 | 1
	case c < 16:
		c |= 1
	default:
		c |= 3
	}
	return []byte{c<<3 | toc&4}
}

// micStat: ringkasan satu kali pemakaian mic, untuk log.
type micStat struct {
	since                time.Time
	bytes, packets, lost int
	next                 uint16  // nomor urut paket yang ditunggu
	late                 int     // paket yang telat
	filled, dropped      int64   // yang ditambal, dan yang dibuang karena tertinggal terlalu jauh
	delay                int64   // penundaan terbesar
	level, spoken        float64 // jumlah kerasnya suara selama bicara, dan banyaknya
}

func (s *micStat) got(seq uint16, size int) {
	if d := int16(seq - s.next); s.packets == 0 || d >= 0 {
		if s.packets > 0 {
			s.lost += int(d)
		}
		s.next = seq + 1
	} else if s.lost > 0 {
		s.lost-- // datang belakangan
	}
	s.packets++
	s.bytes += size
}

// heard mencatat kerasnya paket yang berisi suara orang.
func (s *micStat) heard(f micFrame, voice float64) {
	if float64(f.level) < voice+10 && f.level < micHush {
		s.level += float64(f.level)
		s.spoken++
	}
}

func (s micStat) String() string {
	sec := max(time.Since(s.since).Seconds(), 1)
	mb := float64(s.bytes) / 1e6
	out := fmt.Sprintf("%.0f detik, %.1f MB dari HP (±%.0f MB/jam), %d dari %d paket hilang, telat %d kali (ditambal %.1f detik, dibuang %.1f detik), penundaan sampai %d ms",
		sec, mb, mb/sec*3600, s.lost, s.packets+s.lost, s.late, float64(s.filled)/micRate, float64(s.dropped)/micRate, s.delay/micMs)
	if s.spoken > 0 {
		out += fmt.Sprintf(", suara rata-rata -%.0f dB", s.level/s.spoken)
	}
	return out
}

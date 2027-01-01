package main

import (
	"math"
	"math/rand"
	"slices"
	"testing"
	"time"
)

// opusPacket: paket Opus palsu 20 ms yang bisa dikenali lagi dari isinya.
func opusPacket(n int) []byte { return []byte{15<<3 | 0, byte(n >> 8), byte(n), 0xaa} }

// micSim menjalankan micPacer dengan jam buatan: paket i dikirim HP pada i*20 ms
// dan datang late(i) kemudian. Hasilnya potongan yang diputar, berurutan.
type micSim struct {
	b      micPacer
	played []int // nomor paket yang diputar; -1 = pengisi
	wait   []time.Duration
	delay  []time.Duration // dari dikirim HP sampai diputar
}

func runMicSim(n int, late func(i int) time.Duration, level func(i int) int, skip func(i int) bool) *micSim {
	const step = 20 * time.Millisecond
	s := &micSim{}
	t0 := time.Unix(1000, 0)
	type arrival struct {
		at time.Time
		i  int
	}
	var in []arrival
	for i := range n {
		if skip == nil || !skip(i) {
			in = append(in, arrival{t0.Add(time.Duration(i)*step + late(i)), i})
		}
	}
	slices.SortStableFunc(in, func(a, b arrival) int { return a.at.Compare(b.at) })
	next := in[0].at
	base := uint32(math.MaxUint32 - 5*960) // jam RTP berputar balik di tengah jalan
	for end := in[len(in)-1].at.Add(2 * time.Second); next.Before(end); {
		for len(in) > 0 && !in[0].at.After(next) {
			s.b.push(in[0].at, base+uint32(in[0].i*960), level(in[0].i), opusPacket(in[0].i))
			in = in[1:]
		}
		data, dur := s.b.pop(next)
		if len(data) == 1 {
			s.played = append(s.played, -1)
		} else {
			i := int(data[1])<<8 | int(data[2])
			s.played = append(s.played, i)
			s.delay = append(s.delay, next.Sub(t0.Add(time.Duration(i)*step)))
		}
		next = next.Add(samples(dur))
	}
	return s
}

// lost: paket yang tidak pernah diputar; juga memastikan urutannya benar.
func (s *micSim) lost(t *testing.T, n int) (lost []int) {
	t.Helper()
	seen, last := make([]bool, n), -1
	for _, i := range s.played {
		if i < 0 {
			continue
		}
		if i <= last {
			t.Fatalf("paket %d diputar setelah %d", i, last)
		}
		seen[i], last = true, i
	}
	for i, ok := range seen {
		if !ok {
			lost = append(lost, i)
		}
	}
	return lost
}

func talking(int) int { return 25 }

// speech: 3 detik bicara, 1 detik jeda.
func speech(i int) int {
	if i%200 >= 150 {
		return 90
	}
	return 20 + i%9
}

func jittery(seed int64, spread time.Duration) func(int) time.Duration {
	r := rand.New(rand.NewSource(seed))
	return func(int) time.Duration { return 30*time.Millisecond + time.Duration(r.Int63n(int64(spread)+1)) }
}

func TestMicPacerCalmNetwork(t *testing.T) {
	s := runMicSim(3000, jittery(1, 10*time.Millisecond), talking, nil)
	if l := s.lost(t, 3000); len(l) != 0 {
		t.Errorf("%d paket hilang di jaringan yang tenang", len(l))
	}
	if s.b.stat.filled != 0 && s.b.stat.late > 1 {
		t.Errorf("ditambal %d ms, telat %d kali", s.b.stat.filled/micMs, s.b.stat.late)
	}
	if d := s.delay[len(s.delay)-1]; d > 100*time.Millisecond {
		t.Errorf("penundaan %v", d)
	}
}

// Tersendat: paket tertahan lalu datang sekaligus. Tidak ada kata yang hilang,
// dan setelah jaringannya tenang penundaannya kembali kecil.
func TestMicPacerStalls(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	const n = 6000
	late := make([]time.Duration, n)
	for i := range late {
		late[i] = 30*time.Millisecond + time.Duration(r.Int63n(int64(8*time.Millisecond)))
	}
	for at := 100; at < 3000; at += 40 + r.Intn(120) { // menit pertama: tertahan 60 sampai 260 ms
		hold := time.Duration(60+r.Intn(200)) * time.Millisecond
		for i := at; i < n && time.Duration(i-at)*20*time.Millisecond < hold; i++ {
			late[i] = max(late[i], hold-time.Duration(i-at)*20*time.Millisecond)
		}
	}
	s := runMicSim(n, func(i int) time.Duration { return late[i] }, speech, nil)
	for _, i := range s.lost(t, n) {
		if speech(i) < micHush {
			t.Fatalf("paket %d berisi suara, tapi dibuang", i)
		}
	}
	if f := s.b.stat.filled; f > micRate/2 {
		t.Errorf("ditambal %d ms dalam semenit", f/micMs)
	}
	if d := s.delay[len(s.delay)-1]; d > 100*time.Millisecond {
		t.Errorf("semenit setelah jaringan tenang, penundaannya masih %v", d)
	}
}

// Terputus 1,5 detik lalu semuanya datang sekaligus: yang paling lama dibuang,
// sisanya diputar, dan penundaannya tidak pernah lebih dari micMax.
func TestMicPacerOutage(t *testing.T) {
	const n = 3000
	s := runMicSim(n, func(i int) time.Duration {
		if i >= 500 && i < 575 {
			return time.Duration(575-i)*20*time.Millisecond + 30*time.Millisecond
		}
		return 30 * time.Millisecond
	}, speech, nil)
	var talk int
	for _, i := range s.lost(t, n) {
		if speech(i) < micHush {
			talk++
		}
	}
	if talk == 0 || talk > 40 {
		t.Errorf("%d paket suara dibuang, seharusnya sekitar 35 (1,5 detik dikurangi micMax)", talk)
	}
	if s.b.stat.delay > micMax {
		t.Errorf("penundaan sampai %d ms", s.b.stat.delay/micMs)
	}
	if d := s.delay[len(s.delay)-1]; d > 100*time.Millisecond {
		t.Errorf("penundaan akhir %v", d)
	}
}

// Hilang di jalan: ditambal di tempatnya, tanpa menggeser yang lain.
func TestMicPacerLoss(t *testing.T) {
	s := runMicSim(1000, jittery(2, 5*time.Millisecond), talking, func(i int) bool { return i%50 == 20 })
	if l := s.lost(t, 1000); len(l) != 20 {
		t.Errorf("%d paket tidak diputar, seharusnya hanya 20 yang hilang", len(l))
	}
	if f := s.b.stat.filled / micFill; f < 20 || f > 22 {
		t.Errorf("ditambal %d potongan, seharusnya sekitar 20", f)
	}
	if i := slices.Index(s.played, 69); s.played[i+1] != -1 || s.played[i+2] != 71 {
		t.Errorf("sekitar paket 70 yang hilang: %v", s.played[i-1:i+4])
	}
}

// Tertukar di jalan: tetap diputar berurutan.
func TestMicPacerReorder(t *testing.T) {
	s := runMicSim(600, func(i int) time.Duration {
		if i%7 == 3 {
			return 55 * time.Millisecond // disalip satu paket sesudahnya
		}
		return 30 * time.Millisecond
	}, talking, nil)
	if l := s.lost(t, 600); len(l) != 0 {
		t.Errorf("paket hilang: %v", l)
	}
}

// Kuota: HP hanya mengirim satu paket tiap 400 ms selama hening. Kata pertama
// sesudahnya tidak boleh terpotong atau tertunda.
func TestMicPacerSilenceNotSent(t *testing.T) {
	quiet := func(i int) bool { return i%250 >= 100 } // 2 detik bicara, 3 detik hening
	s := runMicSim(2500, jittery(5, 12*time.Millisecond), func(i int) int {
		if quiet(i) {
			return 127
		}
		return 22
	}, func(i int) bool { return quiet(i) && (i%250-100)%20 != 0 })
	for _, i := range s.lost(t, 2500) {
		if !quiet(i) {
			t.Fatalf("paket %d berisi suara, tapi tidak diputar", i)
		}
	}
	if s.b.stat.late > 2 || slices.Max(s.delay) > 120*time.Millisecond {
		t.Errorf("telat %d kali, penundaan sampai %v", s.b.stat.late, slices.Max(s.delay))
	}
}

// Jam HP sedikit lebih cepat atau lebih lambat daripada jam komputer: penundaannya
// tidak boleh menumpuk, dan suaranya tidak boleh terpotong.
func TestMicPacerClockDrift(t *testing.T) {
	for _, ppm := range []float64{-300, 300} {
		const n = 30000 // 10 menit
		s := runMicSim(n, func(i int) time.Duration {
			return 200*time.Millisecond + time.Duration(float64(i)*20e6*ppm/1e6)
		}, speech, nil)
		for _, i := range s.lost(t, n) {
			if speech(i) < micHush {
				t.Fatalf("%v ppm: paket %d berisi suara, tapi dibuang", ppm, i)
			}
		}
		if d := s.delay[len(s.delay)-1] - 200*time.Millisecond - time.Duration(n*20e6*ppm/1e6); d > 90*time.Millisecond {
			t.Errorf("%v ppm: penundaan akhir %v", ppm, d)
		}
	}
}

// Jam HP melompat (mic dibuka ulang): lanjut, tanpa menunggu atau membuang.
func TestMicPacerJump(t *testing.T) {
	for _, jump := range []int64{-90 * micRate, 90 * micRate} {
		var b micPacer
		now := time.Unix(50, 0)
		var got int
		for i := range 400 {
			ts := int64(i * 960)
			if i >= 200 {
				ts += jump
			}
			b.push(now, uint32(ts), 25, opusPacket(i))
			if data, _ := b.pop(now); len(data) > 1 {
				got++
			}
			now = now.Add(20 * time.Millisecond)
		}
		if got < 355 || b.delay() > micMax {
			t.Errorf("lompat %d detik: %d dari 400 paket diputar, penundaan %d ms", jump/micRate, got, b.delay()/micMs)
		}
	}
}

func TestOpusPackets(t *testing.T) {
	for _, c := range []struct {
		p    []byte
		want int64
	}{
		{nil, 0}, {[]byte{9 << 3}, 960}, {[]byte{11 << 3, 1}, 2880}, {[]byte{15 << 3}, 960}, {[]byte{31<<3 | 4, 1, 2}, 960},
		{[]byte{15<<3 | 1, 1, 2}, 1920}, {[]byte{15<<3 | 3, 0x83, 1, 2}, 2880}, {[]byte{15<<3 | 3}, 0}, {[]byte{11<<3 | 3, 0x3f}, 0}, {[]byte{16 << 3}, 120},
	} {
		if got := opusSamples(c.p); got != c.want {
			t.Errorf("opusSamples(%x) = %d, mau %d", c.p, got, c.want)
		}
		if len(c.p) > 0 {
			f := opusFiller(c.p[0])
			if opusSamples(f) != micFill || f[0]&4 != c.p[0]&4 {
				t.Errorf("pengisi untuk %x = %x", c.p, f)
			}
		}
	}
}

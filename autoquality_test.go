package main

import (
	"container/heap"
	"fmt"
	"math/rand"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor/pkg/twcc"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// simNet: jaringan tiruan dengan waktu tiruan. Pengirimnya memakai netProbe dan
// autoQuality yang asli, dan laporannya paket TWCC sungguhan.
type simNet struct {
	kbps   func(t time.Duration) int           // kemampuan jaringan; 0 = terputus
	moving func(t time.Duration) bool          // isi layar bergerak penuh; nil = selalu
	other  func(t time.Duration) time.Duration // antrean dari pemakaian lain di HP itu
	delay  time.Duration
	jitter time.Duration
	buf    time.Duration // antrean terpanjang; lebih dari ini paketnya dibuang
	loss   float64
	limit  int     // tingkat tertinggi (0 = tajam)
	key    float64 // besar gambar utuh dibanding layar ramai (0 = 1)
}

type simResult struct {
	levels  []int // tingkat di setiap detik
	changes int
	lag     []time.Duration // antrean terlama di setiap detik
	sent    []int           // byte yang dikirim di setiap detik
}

// simLate: lebih lama dari gambar utuh terbesar yang masih dianggap wajar.
const simLate = 600 * time.Millisecond

// lagged: berapa detik gambarnya tertinggal.
func (r simResult) lagged() (n int) {
	for _, l := range r.lag {
		if l > simLate {
			n++
		}
	}
	return n
}

func (r simResult) String() string {
	var b strings.Builder
	for i, l := range r.levels {
		mark := ""
		if r.lag[i] > simLate {
			mark = "!"
		}
		fmt.Fprintf(&b, "%d%s", l, mark)
	}
	return fmt.Sprintf("%s (%d kali ganti)", b.String(), r.changes)
}

type simArrival struct {
	at  time.Duration
	seq uint16
}
type simQueue []simArrival

func (q simQueue) Len() int           { return len(q) }
func (q simQueue) Less(i, j int) bool { return q[i].at < q[j].at }
func (q simQueue) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *simQueue) Push(x any)        { *q = append(*q, x.(simArrival)) }
func (q *simQueue) Pop() any {
	old := *q
	x := old[len(old)-1]
	*q = old[:len(old)-1]
	return x
}

func (s simNet) run(seconds int) simResult {
	rnd := rand.New(rand.NewSource(7))
	limit := s.limit
	if limit == 0 {
		limit = len(autoLevels) - 1
	}
	if s.key == 0 {
		s.key = 1
	}
	p := newNetProbe()
	clock := func(t time.Duration) time.Time { return p.start.Add(t) }
	a := newAutoQuality(clock(0), limit)
	res := simResult{levels: make([]int, seconds), lag: make([]time.Duration, seconds), sent: make([]int, seconds)}

	rec := twcc.NewRecorder(1)
	var onAir simQueue
	type report struct {
		at  time.Duration
		pkt []rtcp.Packet
	}
	var reports []report
	var free, nextFrame, checked time.Duration
	seq, pic := uint16(65000), uint32(0)
	var keys keyPacer // aturan gambar utuh yang asli
	key := true
	const browser = 5000 * time.Second // jam HP berbeda dari jam laptop

	for t := time.Duration(0); t < time.Duration(seconds)*time.Second; t += time.Millisecond {
		i := int(t / time.Second)
		if t >= nextFrame {
			lv := autoLevels[a.level]
			moving := s.moving == nil || s.moving(t)
			size, nal := 60, byte(1) // layar diam
			if moving {
				size = lv.Kbps * 800 / 8 / lv.FPS
			}
			if key {
				size, nal, key = int(float64(lv.Key)*1000*s.key), 5, false
			}
			pic++
			nextFrame = t + time.Second/time.Duration(lv.FPS)
			for ; size > 0; size -= 1200 {
				pkt := &rtp.Packet{Header: rtp.Header{Timestamp: pic}, Payload: append([]byte{nal}, make([]byte, min(size, 1200)-1)...)}
				key = keys.step(pkt, clock(t), a.doubt) || key
				n := len(pkt.Payload) + 40
				res.sent[i] += n
				seq++
				p.sent(seq, n, clock(t))
				rate := s.kbps(t)
				start := max(t, free)
				if rate == 0 || start-t > s.buf || rnd.Float64() < s.loss {
					continue // terbuang
				}
				free = start + time.Duration(float64(n)*8/float64(rate)*float64(time.Millisecond))
				at := free + s.delay
				if s.jitter > 0 {
					at += time.Duration(rnd.Int63n(int64(s.jitter)))
				}
				if s.other != nil {
					at += s.other(t)
				}
				heap.Push(&onAir, simArrival{at, seq})
				res.lag[i] = max(res.lag[i], at-t-s.delay)
			}
		}
		for len(onAir) > 0 && onAir[0].at <= t {
			x := heap.Pop(&onAir).(simArrival)
			rec.Record(1, x.seq, (x.at + browser).Microseconds())
		}
		if t%(100*time.Millisecond) == 0 {
			if pkts := rec.BuildFeedbackPacket(); len(pkts) > 0 {
				reports = append(reports, report{t + s.delay, pkts})
			}
		}
		for len(reports) > 0 && reports[0].at <= t {
			for _, pkt := range reports[0].pkt {
				p.feedback(pkt.(*rtcp.TransportLayerCC), clock(t))
			}
			reports = reports[1:]
			if t-checked < autoTick {
				continue
			}
			checked = t
			if a.step(clock(t), []netState{p.state(clock(t))}) {
				res.changes++
				p.restart(clock(t))
				keys, key, nextFrame = keyPacer{}, true, t+a.pause+150*time.Millisecond // encoder dinyalakan ulang
			}
		}
		res.levels[i] = a.level
	}
	return res
}

func steady(kbps int) func(time.Duration) int { return func(time.Duration) int { return kbps } }

func between(a, b int) func(time.Duration) bool {
	return func(t time.Duration) bool { return t >= time.Duration(a)*sec && t < time.Duration(b)*sec }
}

func TestAutoQuality(t *testing.T) {
	for _, c := range []struct {
		name    string
		net     simNet
		at      map[int]int // tingkat yang diharapkan pada detik tertentu
		changes int         // paling banyak berganti
		lagged  int         // paling lama tertinggal (detik)
	}{
		// Layar ramai (editor penuh teks dan foto) yang terus bergerak.
		{"Wi-Fi bagus: naik ke yang tertinggi dan tetap", simNet{kbps: steady(50000)}, map[int]int{0: 3, 10: 4, 119: 4}, 1, 0},
		{"10 Mbps", simNet{kbps: steady(10000)}, map[int]int{10: 3, 119: 3}, 0, 0},
		{"6 Mbps", simNet{kbps: steady(6000)}, map[int]int{10: 2, 119: 2}, 1, 1},
		{"3 Mbps", simNet{kbps: steady(3000)}, map[int]int{12: 1, 119: 1}, 2, 2},
		{"1,2 Mbps", simNet{kbps: steady(1200), delay: 60 * time.Millisecond}, map[int]int{2: 0, 119: 0}, 1, 2},
		// Layar biasa: gambar utuhnya sepertiga dari yang ramai.
		{"6 Mbps, layar biasa", simNet{kbps: steady(6000), key: 0.35}, map[int]int{10: 3, 119: 3}, 0, 0},
		{"3 Mbps, layar biasa", simNet{kbps: steady(3000), key: 0.35}, map[int]int{5: 2, 119: 2}, 1, 1},
		{"mendadak lambat lalu pulih", simNet{kbps: func(t time.Duration) int {
			if between(30, 60)(t) {
				return 2000
			}
			return 20000
		}}, map[int]int{29: 4, 33: 1, 59: 1, 78: 4}, 5, 2},
		// Gambar utuhnya sudah terukur terlalu berat, jadi tidak menunggu macet.
		{"2 Mbps, layar diam lalu bergerak", simNet{kbps: steady(2000), moving: between(60, 90)}, map[int]int{8: 1, 62: 1, 119: 1}, 1, 2},
		{"terputus sesaat", simNet{kbps: func(t time.Duration) int {
			if t >= 30*sec && t < 31500*time.Millisecond {
				return 0
			}
			return 20000
		}}, map[int]int{29: 4, 34: 3, 60: 4}, 3, 0},
		{"jaringan naik turun", simNet{key: 0.35, kbps: func(t time.Duration) int {
			return []int{8000, 1500, 5000, 900, 15000, 2500}[int(t/(20*sec))%6]
		}}, map[int]int{19: 3, 24: 0, 65: 0, 98: 4, 105: 1}, 10, 6},
		// HP itu sendiri sedang mengunduh sesuatu: menurunkan kualitas percuma.
		{"antrean karena pemakaian lain", simNet{kbps: steady(20000), moving: between(0, 0), other: func(t time.Duration) time.Duration {
			if between(20, 60)(t) {
				return 300 * time.Millisecond
			}
			return 0
		}}, map[int]int{15: 4, 40: 4, 119: 4}, 1, 0},
		{"2% paket hilang: tidak apa-apa", simNet{kbps: steady(20000), loss: 0.02}, map[int]int{30: 4, 119: 4}, 1, 0},
		{"15% paket hilang", simNet{kbps: steady(20000), loss: 0.15}, map[int]int{10: 0, 119: 0}, 4, 0},
		{"waktu tiba tidak rata", simNet{kbps: steady(20000), jitter: 40 * time.Millisecond}, map[int]int{15: 4, 119: 4}, 1, 0},
		{"layar sederhana: tidak diburamkan percuma", simNet{kbps: steady(3000), key: 0.1, moving: between(60, 90)}, map[int]int{59: 3, 65: 2}, 1, 1},
		{"dibatasi viewer (data seluler)", simNet{kbps: steady(50000), limit: 3}, map[int]int{0: 3, 119: 3}, 0, 0},
		// Layar diam: gambar utuh jarang dikirim, jadi ukuran jaringannya sudah lama.
		{"layar diam, sinyalnya pelan-pelan membaik", simNet{moving: between(0, 0), kbps: func(t time.Duration) int {
			if t < 25*sec {
				return 2000
			}
			return 30000
		}}, map[int]int{8: 1, 24: 1, 85: 4, 119: 4}, 4, 1},
		{"layar diam, sinyalnya memburuk, lalu digulir", simNet{moving: between(70, 120), kbps: func(t time.Duration) int {
			if t < 40*sec {
				return 30000
			}
			return 2500
		}}, map[int]int{39: 4, 75: 1, 119: 1}, 4, 4},
	} {
		if c.net.delay == 0 {
			c.net.delay = 30 * time.Millisecond
		}
		c.net.buf = 2 * time.Second
		r := c.net.run(120)
		ok := r.changes <= c.changes && r.lagged() <= c.lagged
		for at, want := range c.at {
			ok = ok && r.levels[at] == want
		}
		if !ok {
			t.Errorf("%s:\n  %s\n  seharusnya %v, paling banyak %d kali ganti dan %d detik tertinggal", c.name, r, c.at, c.changes, c.lagged)
		}
	}
}

// Layar yang diam hampir tidak memakai kuota, di tingkat mana pun. Sebelumnya
// gambar utuh diulang tiap 2 detik: ±180 MB per jam di tingkat 1.
func TestStillScreenData(t *testing.T) {
	for limit, most := range map[int]float64{1: 16, 3: 45, 4: 45} {
		r := simNet{kbps: steady(50000), moving: between(0, 0), limit: limit, delay: 30 * time.Millisecond, buf: 2 * time.Second}.run(900)
		sum := 0
		for _, n := range r.sent[60:] {
			sum += n
		}
		if mb := float64(sum) / 1e6 / float64(len(r.sent)-60) * 3600; mb > most {
			t.Errorf("tingkat %d: %.0f MB per jam, seharusnya di bawah %.0f", limit, mb, most)
		}
	}
	// Terus bergerak: gambar utuh tetap tiap 2 detik, dan tidak pernah lebih sering.
	var k keyPacer
	at, keys, key := time.Now(), 0, true
	for i := uint32(0); i < 30*60; i++ {
		b := make([]byte, 1000)
		if b[0] = 1; key {
			b[0], key, keys = 5, false, keys+1
		}
		for range 9 {
			key = k.step(&rtp.Packet{Header: rtp.Header{Timestamp: i}, Payload: b}, at, false) || key
		}
		at = at.Add(sec / 30)
	}
	if keys < 28 || keys > 31 {
		t.Errorf("%d gambar utuh dalam semenit yang terus bergerak", keys)
	}
}

// Satu pengukuran yang kebetulan lambat tidak langsung menurunkan kualitas:
// diukur sekali lagi dulu.
func TestAutoQualityMeasuresTwice(t *testing.T) {
	r := simNet{moving: between(0, 0), delay: 30 * time.Millisecond, buf: 2 * time.Second, limit: 3, kbps: func(t time.Duration) int {
		if t >= 9*sec && t < 12*sec { // tepat saat gambar utuh kedua lewat
			return 6000
		}
		return 30000
	}}.run(60)
	if r.changes != 0 {
		t.Errorf("kualitasnya turun: %s", r)
	}
}

// Macet berulang tanpa sebab yang terukur: percobaan naik makin jarang.
func TestAutoQualityBacksOff(t *testing.T) {
	now := time.Now()
	a := newAutoQuality(now, 4)
	good := []netState{{Ready: true, Sent: 5000}}
	bad := []netState{{Ready: true, Sent: 5000, Queue: time.Second}}
	var waits []time.Duration
	for i := 0; i < 6; i++ {
		a.level = 3
		if now = now.Add(20 * sec); !a.step(now, bad) || a.level != 2 || a.pause != time.Second {
			t.Fatalf("macet ke-%d: tingkat %d, jeda %s", i+1, a.level, a.pause)
		}
		failed := now
		for !a.step(now, good) {
			now = now.Add(sec)
		}
		waits = append(waits, now.Sub(failed))
	}
	want := []time.Duration{20 * sec, 40 * sec, 80 * sec, 160 * sec, 300 * sec, 300 * sec}
	for i := range want {
		if d := waits[i] - want[i]; d < 0 || d > 2*sec {
			t.Fatalf("jeda %v, seharusnya ±%v", waits, want)
		}
	}
	// Pindah jaringan: langsung boleh dicoba lagi.
	a.step(now.Add(20*sec), bad)
	a.forget(now.Add(21 * sec))
	if !a.step(now.Add(28*sec), good) {
		t.Error("setelah pindah jaringan masih menunggu")
	}
}

// Gambar dipakai bersama: viewer dengan jaringan terburuk yang menentukan, dan
// yang belum terukur menahan kenaikan.
func TestAutoQualityWorstViewer(t *testing.T) {
	now := time.Now()
	fast := netState{Ready: true, Sent: 5000, Room: 80000, Burst: 40 * time.Millisecond}
	slow := netState{Ready: true, Sent: 5000, Room: 1700, Burst: 400 * time.Millisecond, Queue: 500 * time.Millisecond,
		Stand: 300 * time.Millisecond}
	a := newAutoQuality(now, 4)
	if !a.step(now, []netState{fast, slow, fast}) || a.level != 1 {
		t.Fatalf("tingkat %d", a.level)
	}
	for i := 0; i < 20; i++ {
		if a.step(now.Add(time.Duration(i)*sec), []netState{fast, {}}) {
			t.Fatal("naik padahal satu viewer belum terukur")
		}
	}
	a = newAutoQuality(now, 4)
	a.max = 1
	if !a.step(now, []netState{fast}) || a.level != 1 {
		t.Fatalf("batas viewer baru diabaikan: %d", a.level)
	}
}

func TestQualityRequest(t *testing.T) {
	for in, want := range map[string]qualityWish{
		`{"t":"q","p":"tajam"}`:                              {T: "q", P: "tajam"},
		`{"t":"q","p":"auto","max":"seimbang","moved":true}`: {T: "q", P: "auto", Max: "seimbang", Moved: true},
		`{"t":"c","s":"\"t\":\"q\""}`:                        {},
		`{"t":"q",`:                                          {},
	} {
		if got, ok := qualityRequest([]byte(in)); got != want || ok != (want.T != "") {
			t.Errorf("%s = %+v %v", in, got, ok)
		}
	}
	for name, want := range map[string]int{"ringan": 0, "hemat": 1, "seimbang": 3, "tajam": 4, "": 4, "ngawur": 4} {
		if got := autoLevelOf(name); got != want {
			t.Errorf("batas %q = %d", name, got)
		}
	}
}

// Laporan browser yang nomornya berputar, waktunya berputar, dan memuat paket
// yang sudah dilupakan tidak boleh mengacaukan ukuran.
func TestNetProbeWraps(t *testing.T) {
	p := newNetProbe()
	at := func(ms int) time.Time { return p.start.Add(time.Duration(ms) * time.Millisecond) }
	ref, seq := uint32(1<<24-20), uint16(65500) // 20 x 64 ms sebelum waktunya kembali ke nol
	for ms := 0; ms < 4000; ms += 64 {
		p.sent(seq, 1000, at(ms))
		p.sent(seq+1, 1000, at(ms))
		p.feedback(&rtcp.TransportLayerCC{BaseSequenceNumber: seq - 2, PacketStatusCount: 4, ReferenceTime: ref & (1<<24 - 1),
			PacketChunks: []rtcp.PacketStatusChunk{
				&rtcp.RunLengthChunk{PacketStatusSymbol: rtcp.TypeTCCPacketNotReceived, RunLength: 2},
				&rtcp.StatusVectorChunk{SymbolList: []uint16{1, 1, 0, 0, 0, 0, 0}}},
			RecvDeltas: []*rtcp.RecvDelta{{Delta: 1000}, {Delta: 1000}}}, at(ms+30))
		ref++
		seq += 2
	}
	n := p.state(at(4000))
	if !n.Ready || n.Queue > 5*time.Millisecond || n.Loss != 0 || n.Sent < 200 || n.Sent > 260 {
		t.Fatalf("%+v", n)
	}
	p.restart(at(4000))
	if n := p.state(at(4001)); n.Ready || n.Queue != 0 {
		t.Fatalf("setelah kualitas berganti: %+v", n)
	}
	if cap(p.ring) != probeRing {
		t.Fatal("catatan paket membengkak")
	}
}

// Ujung ke ujung lewat WebRTC sungguhan (loopback): laporan paket dari viewer
// sampai ke pengukur, kualitasnya naik sendiri, dan viewer dikabari.
func TestAutoQualityEndToEnd(t *testing.T) {
	desk := &fakeDesk{}
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}, "video", "kcgdesk")
	if err != nil {
		t.Fatal(err)
	}
	src := &videoSource{}
	capt, _ := NewCapturer(desk, track, src, 8000, 30)
	defer capt.Stop()
	loopback := func(se *webrtc.SettingEngine) {
		se.SetIncludeLoopbackCandidate(true)
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
		se.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	}
	api, probes, err := newWebRTCAPI(false, loopback)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{desk: desk, track: track, capt: capt, api: api, probes: probes,
		peers: map[string]*webrtc.PeerConnection{}, logouts: map[string]bool{}, share: &sharing{p: desk, grace: time.Second}}

	client, err := loopbackAPI().NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo,
		webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	client.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			if _, _, err := tr.ReadRTP(); err != nil {
				return
			}
		}
	})
	dc, _ := client.CreateDataChannel("input", nil)
	dc.OnOpen(func() { _ = dc.SendText(`{"t":"q","p":"auto","max":"tajam"}`) })
	got := make(chan string, 16)
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		if strings.Contains(string(m.Data), `"t":"q"`) {
			got <- string(m.Data)
		}
	})
	offer, _ := client.CreateOffer(nil)
	gathered := webrtc.GatheringCompletePromise(client)
	_ = client.SetLocalDescription(offer)
	<-gathered
	answer, id, err := s.newViewer(client.LocalDescription().SDP, nil, "uji", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`{"t":"q","p":"auto","h":360,"fps":30}`, `{"t":"q","p":"auto","h":360,"fps":60}`} {
		select {
		case msg := <-got:
			if msg != want {
				t.Fatalf("kabar %s, seharusnya %s", msg, want)
			}
		case <-time.After(15 * time.Second):
			t.Fatalf("tidak ada kabar %s; jaringan %+v", want, s.netProbes()[0].state(time.Now()))
		}
	}
	if q := src.last(); q != (encodeParams{Kbps: 10000, FPS: 60}) {
		t.Fatalf("encoder memakai %+v", q)
	}
	s.closeViewer(id, true)
	for end := time.Now().Add(3 * time.Second); len(s.netProbes()) > 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("pengukur jaringan viewer yang pergi masih tersimpan")
		}
	}
}

// videoSource: encoder tiruan, 20 paket per gambar.
type videoSource struct {
	mu sync.Mutex
	p  encodeParams
}

func (v *videoSource) Start(p encodeParams) (rtpStream, error) {
	v.mu.Lock()
	v.p = p
	v.mu.Unlock()
	return &videoStream{fakeStream: newFakeStream(rtpPayloadType, time.Second/time.Duration(p.FPS))}, nil
}

func (v *videoSource) last() encodeParams {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.p
}

type videoStream struct {
	*fakeStream
	left int
}

func (v *videoStream) Next() ([]byte, error) {
	if v.left == 0 {
		v.left = 20
		if _, err := v.fakeStream.Next(); err != nil { // menunggu gambar berikutnya
			return nil, err
		}
	}
	v.left--
	v.seq++
	p := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: v.pt, SequenceNumber: v.seq, Timestamp: v.ts, SSRC: 1234,
		Marker: v.left == 0}, Payload: make([]byte, 1000)}
	return p.Marshal()
}

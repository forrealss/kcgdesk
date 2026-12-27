package main

// Mengukur jaringan ke satu viewer, untuk kualitas otomatis (autoquality.go).
//
// Setiap paket yang dikirim diberi nomor urut (ekstensi header TWCC), dan browser
// melaporkan kapan tiap nomor tiba, ±10 kali per detik. Jam browser dan jam
// komputer ini tidak sama, tapi perubahannya berarti: kalau jarak kirim-tiba
// memanjang, paketnya sedang mengantre di jaringan.

import (
	"encoding/binary"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

const (
	probeRing  = 1 << 13          // paket yang diingat per viewer: ±8 detik di 10 Mbps
	probeBase  = 30 * time.Second // jarak kirim-tiba terpendek dicari dalam 1-2 kali waktu ini
	probeSpan  = time.Second      // antrean dinilai selama ini
	probeFall  = 300 * time.Millisecond
	probeLoss  = 2 * time.Second         // paket hilang dihitung selama ini
	probeSent  = 1900 * time.Millisecond // memuat paling banyak satu keyframe
	probeRoom  = 5 * time.Second         // kemampuan jaringan dilihat dari kiriman besar selama ini, atau yang terakhir
	fallMargin = 30 * time.Millisecond
	burstGap   = 3 * time.Millisecond // jeda kirim yang memisahkan dua kiriman
	burstPkts  = 10                   // kiriman yang lebih kecil tidak bisa dipakai mengukur
)

const (
	pktSent = iota + 1
	pktArrived
	pktLost
)

type sentPacket struct {
	at, arr time.Duration // dikirim (sejak probe dibuat); tiba (jam browser)
	size    int
	seq     uint16
	state   uint8 // 0 = kosong
}

type queueSample struct {
	at    time.Duration // laporannya diterima
	queue time.Duration
}

// netProbe: interceptor Pion untuk satu koneksi. Memorinya tetap, juga kalau
// browser tidak pernah melapor.
type netProbe struct {
	interceptor.NoOp
	start    time.Time
	onReport func(now time.Time) // dipanggil setelah setiap laporan browser; boleh nil

	mu       sync.Mutex
	ring     []sentPacket
	last     uint16 // nomor paket terakhir yang dikirim
	newest   uint16 // nomor paket terakhir yang tiba
	acked    bool
	from     time.Duration // paket sebelum ini dikirim dengan kualitas lama: tidak dinilai
	ref      int64         // waktu acuan laporan (satuan 64 ms), sudah disambung
	lastRef  uint32
	haveRef  bool
	base     [2]time.Duration // jarak terpendek: potongan sekarang dan sebelumnya
	baseAt   time.Duration
	haveBase int
	queue    []queueSample
}

func newNetProbe() *netProbe {
	return &netProbe{start: time.Now(), ring: make([]sentPacket, probeRing)}
}

// probeFactory membuat satu netProbe untuk setiap koneksi baru.
type probeFactory struct {
	mu   sync.Mutex
	last *netProbe
}

func (f *probeFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	f.last = newNetProbe()
	return f.last, nil
}

// newPeer membuat koneksi beserta pengukurnya (nil kalau api dibuat tanpa itu).
func (f *probeFactory) newPeer(api *webrtc.API, cfg webrtc.Configuration) (*webrtc.PeerConnection, *netProbe, error) {
	if f == nil {
		pc, err := api.NewPeerConnection(cfg)
		return pc, nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	pc, err := api.NewPeerConnection(cfg) // memanggil NewInterceptor
	return pc, f.last, err
}

// register memasang pengukur dan nomor urut TWCC, lalu interceptor bawaan Pion.
// Urutannya penting: yang didaftarkan lebih dulu lebih dekat ke jaringan, jadi
// paket yang dikirim ulang (NACK) juga mendapat nomor baru dan ikut tercatat.
func (f *probeFactory) register(m *webrtc.MediaEngine, r *interceptor.Registry) error {
	r.Add(f)
	if err := webrtc.ConfigureTWCCHeaderExtensionSender(m, r); err != nil {
		return err
	}
	return webrtc.RegisterDefaultInterceptors(m, r)
}

func (p *netProbe) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	id := 0
	for _, e := range info.RTPHeaderExtensions {
		if e.URI == sdp.TransportCCURI {
			id = e.ID
		}
	}
	if id == 0 { // browser tidak mendukung: tidak ada yang bisa diukur
		return w
	}
	return interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, a interceptor.Attributes) (int, error) {
		if ext := h.GetExtension(uint8(id)); len(ext) >= 2 {
			p.sent(binary.BigEndian.Uint16(ext), h.MarshalSize()+len(payload), time.Now())
		}
		return w.Write(h, payload, a)
	})
}

func (p *netProbe) BindRTCPReader(r interceptor.RTCPReader) interceptor.RTCPReader {
	return interceptor.RTCPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
		n, a, err := r.Read(b, a)
		if err != nil {
			return n, a, err
		}
		if a == nil {
			a = interceptor.Attributes{}
		}
		pkts, err := a.GetRTCPPackets(b[:n])
		if err != nil {
			return n, a, nil // biar interceptor lain yang menilai
		}
		now, got := time.Now(), false
		for _, pkt := range pkts {
			if fb, ok := pkt.(*rtcp.TransportLayerCC); ok {
				p.feedback(fb, now)
				got = true
			}
		}
		if got && p.onReport != nil {
			p.onReport(now)
		}
		return n, a, nil
	})
}

func (p *netProbe) sent(seq uint16, size int, now time.Time) {
	p.mu.Lock()
	p.ring[seq%probeRing] = sentPacket{at: now.Sub(p.start), size: size, seq: seq, state: pktSent}
	p.last = seq
	p.mu.Unlock()
}

// feedback mencatat satu laporan browser: paket mana yang tiba, dan kapan.
func (p *netProbe) feedback(fb *rtcp.TransportLayerCC, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Waktu acuannya 24 bit, jadi berulang setiap ±12 hari: ambil selisihnya.
	if p.haveRef {
		p.ref += int64(int32((fb.ReferenceTime-p.lastRef)<<8) >> 8)
	}
	p.lastRef, p.haveRef = fb.ReferenceTime, true

	arr := time.Duration(p.ref) * 64 * time.Millisecond
	seq, left, deltas := fb.BaseSequenceNumber, int(fb.PacketStatusCount), fb.RecvDeltas
	mark := func(symbol uint16) {
		e := &p.ring[seq%probeRing]
		known := e.state != 0 && e.seq == seq
		switch symbol {
		case rtcp.TypeTCCPacketReceivedSmallDelta, rtcp.TypeTCCPacketReceivedLargeDelta:
			if len(deltas) == 0 {
				break
			}
			arr += time.Duration(deltas[0].Delta) * time.Microsecond
			deltas = deltas[1:]
			if known {
				e.arr, e.state = arr, pktArrived
				p.noteDelay(arr-e.at, now.Sub(p.start))
				if !p.acked || int16(seq-p.newest) > 0 {
					p.newest, p.acked = seq, true
				}
			}
		case rtcp.TypeTCCPacketNotReceived:
			if known && e.state == pktSent {
				e.state = pktLost
			}
		}
		seq++
		left--
	}
	for _, c := range fb.PacketChunks {
		switch c := c.(type) {
		case *rtcp.RunLengthChunk:
			for i := 0; i < int(c.RunLength) && left > 0; i++ {
				mark(c.PacketStatusSymbol)
			}
		case *rtcp.StatusVectorChunk:
			for _, symbol := range c.SymbolList {
				if left > 0 {
					mark(symbol)
				}
			}
		}
	}
	if e := p.ring[p.newest%probeRing]; p.acked && e.seq == p.newest && e.state == pktArrived && e.at >= p.from {
		at := now.Sub(p.start)
		p.queue = append(p.queue, queueSample{at, e.arr - e.at - p.shortest()})
		for len(p.queue) > 1 && at-p.queue[1].at >= probeSpan { // sisakan satu yang lebih tua dari jendelanya
			p.queue = p.queue[1:]
		}
	}
}

// noteDelay memperbarui jarak kirim-tiba terpendek, yaitu jarak tanpa antrean.
// Yang lama dilupakan pelan-pelan: rute jaringan berganti, dan kedua jam tidak
// berjalan persis sama cepat.
func (p *netProbe) noteDelay(d, now time.Duration) {
	switch {
	case p.haveBase == 0:
		p.base[0], p.baseAt, p.haveBase = d, now, 1
	case now-p.baseAt >= probeBase:
		p.base[1], p.base[0], p.baseAt, p.haveBase = p.base[0], d, now, 2
	default:
		p.base[0] = min(p.base[0], d)
	}
}

func (p *netProbe) shortest() time.Duration {
	if p.haveBase == 2 {
		return min(p.base[0], p.base[1])
	}
	return p.base[0]
}

// restart: kualitas baru saja berganti; paket dari kualitas lama tidak dinilai lagi.
func (p *netProbe) restart(now time.Time) {
	p.mu.Lock()
	p.from, p.queue = now.Sub(p.start), nil
	p.mu.Unlock()
}

// netState: keadaan jaringan ke satu viewer saat ini.
type netState struct {
	Queue   time.Duration // lama paket terbaru mengantre
	Stand   time.Duration // antrean yang tidak pernah habis selama probeSpan
	Falling bool          // antreannya sedang menyusut sendiri
	Loss    float64       // bagian paket yang hilang (0-1), merata selama probeLoss
	Sent    int           // kbps yang dikirim, rata-rata selama probeSent
	Flight  int           // byte yang sudah dikirim tapi belum dilaporkan tiba
	Ready   bool          // cukup lama diukur untuk dinilai

	// Kemampuan jaringan. Satu gambar utuh (keyframe) dikirim sekaligus, jadi
	// lamanya tiba menunjukkan berapa yang sanggup dibawa jaringan. Selama layarnya
	// diam gambar utuh jarang dikirim (keyPacer), jadi ukuran terakhir dipakai
	// terus sampai ada yang baru.
	Room    int           // kbps; 0 = belum ada kiriman yang cukup besar
	Burst   time.Duration // lama kiriman terbesar itu tiba semua
	Key     int           // besar kiriman terbesar (byte)
	Arrived int           // kbps yang tiba setengah detik terakhir
	Recent  int           // kbps yang dikirim setengah detik terakhir
}

func (p *netProbe) state(now time.Time) netState {
	p.mu.Lock()
	defer p.mu.Unlock()
	var n netState
	if len(p.queue) == 0 {
		return n
	}
	at := now.Sub(p.start)
	newest := p.queue[len(p.queue)-1]
	n.Queue = newest.queue
	n.Ready = newest.at-p.queue[0].at >= probeSpan*8/10
	stand, before := newest.queue, newest.queue
	for _, q := range p.queue {
		stand = min(stand, q.queue)
		if newest.at-q.at >= probeFall {
			before = q.queue
		}
	}
	n.Falling = newest.queue < before-fallMargin
	if n.Ready {
		n.Stand = stand
	}
	p.arrivals(&n)

	bytes, recent, window := 0, 0, min(probeSent, at-p.from)
	for seq := p.last; ; seq-- {
		e := p.ring[seq%probeRing]
		if e.state == 0 || e.seq != seq || at-e.at > window {
			break
		}
		bytes += e.size
		if at-e.at <= probeSpan/2 {
			recent += e.size
		}
		if int16(seq-p.newest) > 0 {
			n.Flight += e.size
		}
	}
	n.Sent, n.Recent = kbps(bytes, window), kbps(recent, min(window, probeSpan/2))
	return n
}

// burst: paket-paket yang dikirim beruntun, biasanya satu gambar.
type burst struct {
	pkts, bytes int
	first, last time.Duration // tiba
}

// arrivals mengisi Loss, Room, dan Burst dari paket yang sudah dilaporkan.
func (p *netProbe) arrivals(n *netState) {
	last := p.ring[p.newest%probeRing]
	var lost, total [2]int
	var bursts []burst
	var b burst
	recent, first := 0, last.arr
	after := last.at // waktu kirim paket sesudahnya
	// Kiriman terbaru bisa baru tiba sebagian; yang sebelumnya masih dibutuhkan
	// sebagai pembanding.
	next := p.ring[(p.newest+1)%probeRing]
	arriving := next.state != 0 && next.seq == p.newest+1 && next.at-last.at <= burstGap
	measured := false
	for seq := p.newest; ; seq-- {
		e := p.ring[seq%probeRing]
		if e.state == 0 || e.seq != seq || e.at < p.from {
			break
		}
		if after-e.at > burstGap {
			measured = measured || (b.pkts >= burstPkts && !arriving)
			arriving = false
			bursts = append(bursts, b)
			b = burst{}
		}
		if last.at-e.at > probeRoom && measured {
			break
		}
		after = e.at
		if age := last.at - e.at; age <= probeLoss {
			half := int(2 * age / (probeLoss + 1))
			total[half]++
			if e.state == pktLost {
				lost[half]++
			}
		}
		if e.state != pktArrived {
			continue
		}
		if b.pkts == 0 {
			b.first, b.last = e.arr, e.arr
		}
		b.first, b.last = min(b.first, e.arr), max(b.last, e.arr)
		b.pkts++
		b.bytes += e.size
		if last.arr-e.arr <= probeSpan/2 {
			recent += e.size
			first = min(first, e.arr)
		}
	}
	bursts = append(bursts, b)
	if last.arr-first >= probeSpan/5 {
		n.Arrived = kbps(recent, last.arr-first)
	}

	// Paket hilang harus terjadi di kedua paruh jendelanya: sekali terputus sesaat
	// (pindah menara, naik lift) bukan tanda jaringannya penuh.
	if lost[0]+lost[1] >= 6 && total[0] > 0 && total[1] > 0 {
		n.Loss = min(float64(lost[0])/float64(total[0]), float64(lost[1])/float64(total[1]))
	}

	// Hanya kiriman besar yang bisa dipercaya: yang kecil lebih banyak terpengaruh
	// giliran di jaringan daripada kemampuannya.
	big := 0
	for _, b := range bursts {
		if b.pkts >= burstPkts {
			big = max(big, b.bytes)
		}
	}
	bytes, took := 0, time.Duration(0)
	for _, b := range bursts {
		if b.pkts >= burstPkts && b.bytes*2 >= big {
			bytes += b.bytes - b.bytes/b.pkts // yang pertama menandai awal hitungan
			took += b.last - b.first
			n.Burst = max(n.Burst, b.last-b.first)
		}
	}
	n.Room, n.Key = kbps(bytes, took), big
}

func kbps(bytes int, d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int(float64(bytes) * 8 / d.Seconds() / 1000)
}

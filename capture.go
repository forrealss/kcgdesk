package main

// Tangkap layar: satu proses encoder (GStreamer di Linux, FFmpeg di Windows)
// meng-encode layar jadi H.264 dalam paket RTP. Go tinggal meneruskan paket
// RTP itu ke semua viewer WebRTC. Encoder hanya jalan selama ada viewer.

import (
	"errors"
	"fmt"
	"io"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// rtpPayloadType: payload type H.264 yang dipakai encoder (pt=96).
const rtpPayloadType = 96

// encodeParams: pengaturan satu proses encoder.
type encodeParams struct {
	Kbps, FPS  int
	OutW, OutH int // 0,0 = resolusi asli
	MinQP      int // 0 = defaultMinQP
}

// defaultMinQP: encoder berhenti menambah bit begitu gambar sudah setajam ini.
// Tanpa batas ini, layar yang diam tetap memenuhi bitrate (NVENC: 8 Mbps penuh)
// dan keyframe-nya terus membesar.
const defaultMinQP = 20

func (p encodeParams) minQP() int {
	if p.MinQP > 0 {
		return p.MinQP
	}
	return defaultMinQP
}

// rtpStream: satu proses encoder yang sedang jalan.
type rtpStream interface {
	Next() ([]byte, error)      // paket RTP berikutnya; error kalau proses sudah selesai
	Kill()                      // hentikan proses (disengaja)
	Abort()                     // hentikan proses yang macet; dihitung sebagai kegagalan proses itu
	Wait(gotPackets bool) error // tunggu proses selesai; dipanggil sekali setelah Next gagal
	Desc() string               // keterangan untuk log
}

// keyframer: encoder yang membuat gambar utuh (keyframe) kalau diminta. Yang
// tidak bisa diminta (FFmpeg di Windows) membuatnya sendiri tiap ±2 detik.
type keyframer interface{ KeyFrame() }

// encoderStarter menyalakan proses encoder; beda per sistem operasi.
type encoderStarter interface {
	Start(p encodeParams) (rtpStream, error)
}

type Capturer struct {
	desk    desktop
	track   *webrtc.TrackLocalStaticRTP
	starter encoderStarter
	quality profile // yang sedang dipakai

	onViewers func(n int) // dipanggil saat jumlah viewer berubah (untuk status di laptop/PC)

	mu      sync.Mutex
	viewers int
	hidden  int // viewer yang sedang tidak melihat layar (mis. HP-nya jadi kamera)
	gen     int // naik setiap start/stop; pipeline lama tahu dirinya sudah usang
	proc    rtpStream
	stopped bool // agent berhenti; jangan nyalakan pipeline lagi
	noFrame int  // pipeline berturut-turut yang berakhir tanpa satu gambar pun

	// Batas tunggu sebelum encoder dianggap macet, dan jeda sebelum dinyalakan
	// ulang (lihat watch dan pump).
	firstWait, stallWait, retryWait time.Duration

	keyWanted atomic.Bool // ada viewer yang membutuhkan gambar utuh (NeedKey)

	// Kesinambungan RTP antar-pipeline. Setiap proses encoder memulai nomor
	// urut dan timestamp dari angka acak; kalau diteruskan apa adanya, browser
	// (proteksi replay SRTP) membuang paket yang nomornya "mundur", dan video
	// macet setelah ganti kualitas. Jadi nomor urut dan timestamp disambung.
	active     atomic.Int64 // gen pipeline yang boleh mengirim
	rtpMu      sync.Mutex
	rtpStarted bool
	lastSeq    uint16
	lastTS     uint32
	lastAt     time.Time
}

func NewCapturer(desk desktop, track *webrtc.TrackLocalStaticRTP, starter encoderStarter, kbps, fps int) (*Capturer, error) {
	if err := checkFPS(fps); err != nil {
		return nil, err
	}
	return &Capturer{desk: desk, track: track, starter: starter, quality: profile{Kbps: kbps, FPS: fps},
		firstWait: firstFrameWait, stallWait: 3 * time.Second, retryWait: time.Second}, nil
}

func checkFPS(fps int) error {
	if fps < 1 || fps > 240 {
		return fmt.Errorf("fps %d di luar rentang 1-240", fps)
	}
	return nil
}

// SetProfile mengganti kualitas video saat sesi berjalan. Kalau pipeline
// sedang jalan, pipeline dinyalakan ulang (gambar terhenti ±0,2 detik, lalu
// mulai lagi dengan keyframe baru), setelah jeda pause supaya gambar yang masih
// mengantre di jaringan habis dulu. changed=false kalau pengaturannya sama.
func (c *Capturer) SetProfile(q profile, pause time.Duration) (changed bool, err error) {
	if err := checkFPS(q.FPS); err != nil {
		return false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.quality == q {
		return false, nil
	}
	c.quality = q
	if c.watched() {
		c.killLocked()
		if pause > 0 {
			go c.retry(c.gen, pause)
		} else {
			c.startLocked()
		}
	}
	return true, nil
}

// outputSize: ukuran keluaran video; 0,0 = resolusi asli.
func (c *Capturer) outputSize() (int, int) {
	st := c.desk.CurrentStream()
	w, h := scaledSize(st, c.quality.MaxWidth)
	if w == int(st.Width) {
		return 0, 0
	}
	return w, h
}

// scaledSize: ukuran layar setelah diperkecil ke lebar maxWidth (0 = tidak
// diperkecil). Rasio dijaga dan tingginya dibulatkan genap (syarat encoder
// H.264 4:2:0).
func scaledSize(st Stream, maxWidth int) (int, int) {
	w, h := int(st.Width), int(st.Height)
	if maxWidth <= 0 || w <= 0 || h <= 0 || w <= maxWidth {
		return w, h
	}
	return maxWidth &^ 1, (maxWidth*h/w + 1) &^ 1
}

// watched: ada viewer yang melihat layarnya. Pipeline hanya jalan selama itu.
func (c *Capturer) watched() bool { return c.viewers > c.hidden }

// change mengubah jumlah viewer, lalu menyalakan atau menghentikan pipeline
// kalau perlu. hidden: berapa di antaranya yang tidak melihat layar.
func (c *Capturer) change(viewers, hidden int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	was := c.watched()
	c.viewers, c.hidden = max(c.viewers+viewers, 0), max(c.hidden+hidden, 0)
	switch now := c.watched(); {
	case now && !was:
		c.startLocked()
	case was && !now:
		c.stopLocked()
	}
	if viewers != 0 {
		c.notifyLocked()
	}
}

func (c *Capturer) Acquire() { c.change(1, 0) }
func (c *Capturer) Release() { c.change(-1, 0) }

// Hide dan Show: satu viewer yang tetap tersambung berhenti atau mulai lagi
// melihat layar.
func (c *Capturer) Hide() { c.change(0, 1) }
func (c *Capturer) Show() { c.change(0, -1) }

// NeedKey: ada viewer yang tidak bisa melanjutkan tanpa gambar utuh, karena baru
// mulai melihat atau ada paket yang tidak juga sampai.
func (c *Capturer) NeedKey() { c.keyWanted.Store(true) }

// Viewers: jumlah viewer yang tersambung.
func (c *Capturer) Viewers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.viewers
}

func (c *Capturer) notifyLocked() {
	if c.onViewers != nil {
		go c.onViewers(c.viewers) // di luar kunci: menulis status tidak boleh menahan pipeline
	}
}

func (c *Capturer) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopped = true
	c.viewers, c.hidden = 0, 0
	c.stopLocked()
}

func (c *Capturer) startLocked() {
	if c.stopped {
		return
	}
	c.gen++
	gen := c.gen
	outW, outH := c.outputSize()
	proc, err := c.starter.Start(encodeParams{Kbps: c.quality.Kbps, FPS: c.quality.FPS, OutW: outW, OutH: outH,
		MinQP: c.quality.MinQP})
	if err != nil {
		log.Printf("capture: %v", err)
		go c.retry(gen, c.retryWait)
		return
	}
	c.proc = proc
	res := "resolusi asli"
	if outW > 0 {
		res = fmt.Sprintf("%dx%d", outW, outH)
	}
	log.Printf("capture: pipeline jalan (%s, %d kbps, maks %d fps, %s)", proc.Desc(), c.quality.Kbps, c.quality.FPS, res)
	c.active.Store(int64(gen))
	go c.pump(gen, proc)
}

func (c *Capturer) stopLocked() {
	if c.killLocked() {
		log.Println("capture: pipeline dihentikan (tidak ada yang melihat layar)")
	}
}

// killLocked mematikan pipeline yang sedang jalan; true kalau memang ada.
func (c *Capturer) killLocked() bool {
	c.gen++
	c.noFrame = 0
	running := c.proc != nil
	if running {
		c.proc.Kill()
	}
	c.proc = nil
	return running
}

// stallWatch mencatat kapan paket video terakhir keluar dari encoder.
type stallWatch struct {
	start time.Time
	last  atomic.Int64 // jarak dari start; 0 = belum ada paket
	done  chan struct{}
	err   atomic.Pointer[error] // diisi kalau encoder dihentikan karena macet
}

func (w *stallWatch) seen() { w.last.Store(int64(time.Since(w.start)) | 1) }

// watch menghentikan encoder yang hidup tapi tidak mengirim gambar, supaya
// pump menyalakannya lagi. Encoder yang sehat selalu mengirim paket, juga saat
// layar diam (frame terakhir diulang), jadi hening = macet.
func (c *Capturer) watch(w *stallWatch, proc rtpStream) {
	t := time.NewTicker(c.stallWait / 6)
	defer t.Stop()
	for {
		select {
		case <-w.done:
			return
		case <-t.C:
		}
		last := time.Duration(w.last.Load())
		limit := c.stallWait
		if last == 0 {
			limit = c.firstWait
		}
		if time.Since(w.start)-last >= limit {
			err := fmt.Errorf("macet: tidak ada gambar selama %s", limit)
			w.err.Store(&err)
			proc.Abort()
			return
		}
	}
}

// keyPacer menentukan kapan encoder diminta membuat gambar utuh.
//
// Gambar utuh itu besar, ±115 KB di 720p untuk layar yang ramai. Kalau dibuat
// tiap 2 detik, layar yang diam saja memakai ±240 MB per jam. Jadi hanya kalau
// ada gunanya:
//   - viewer membutuhkannya (NeedKey);
//   - layarnya sudah berubah sebanyak satu gambar utuh sejak yang terakhir. Jadi
//     paling banyak separuh kiriman habis untuk gambar utuh, dan kualitas
//     otomatis tetap bisa mengukur jaringannya (network.go);
//   - sudah lama tidak ada, untuk mengukur ulang jaringannya selagi layar diam:
//     setelah 10 detik, lalu makin jarang, sampai semenit sekali.
type keyPacer struct {
	ts     uint32    // gambar yang sedang lewat
	inKey  bool      // gambar itu gambar utuh
	last   time.Time // gambar utuh terakhir
	size   int       // besarnya
	since  int       // byte yang dikirim sesudahnya
	idle   time.Duration
	asked  time.Time
	wanted bool // viewer menunggu gambar utuh
	urgent bool // yang terakhir diminta karena viewer
}

const (
	keyEvery   = 2 * time.Second // jarak terdekat antar-gambar utuh
	keyUrgent  = time.Second     // sama, kalau viewer yang membutuhkan
	keyIdle    = 10 * time.Second
	keyIdleMax = time.Minute
)

// step mencatat satu paket video; true = minta gambar utuh sekarang.
func (k *keyPacer) step(p *rtp.Packet, now time.Time, wanted bool) bool {
	k.wanted = k.wanted || wanted
	first := k.last.IsZero()
	if p.Timestamp != k.ts || first {
		k.ts, k.inKey = p.Timestamp, false
	}
	if !k.inKey && (first || h264Key(p.Payload)) { // encoder selalu mulai dengan gambar utuh
		k.inKey, k.wanted = true, false
		k.last, k.size, k.since = now, 0, 0
	}
	if k.inKey {
		k.size += len(p.Payload)
		return false
	}
	k.since += len(p.Payload)
	if k.idle == 0 {
		k.idle = keyIdle
	}
	age := min(now.Sub(k.last), now.Sub(k.asked))
	switch {
	case k.wanted && (age >= keyEvery || (age >= keyUrgent && !k.urgent)):
		k.urgent = true
	case age >= keyEvery && k.since >= k.size:
		k.urgent = false
	case age >= k.idle:
		k.urgent, k.idle = false, min(2*k.idle, keyIdleMax)
	default:
		return false
	}
	k.asked = now
	return true
}

// h264Key: paket RTP H.264 ini bagian dari gambar utuh (berisi SPS atau IDR).
func h264Key(b []byte) bool {
	const idr, sps, stapA, fuA = 5, 7, 24, 28
	if len(b) < 2 {
		return false
	}
	switch b[0] & 31 {
	case idr, sps:
		return true
	case fuA:
		return b[1]&31 == idr
	case stapA: // beberapa bagian dalam satu paket, masing-masing diawali panjangnya
		for b = b[1:]; len(b) > 2; {
			n := int(b[0])<<8 | int(b[1])
			if t := b[2] & 31; t == idr || t == sps {
				return true
			}
			b = b[min(2+n, len(b)):]
		}
	}
	return false
}

func (c *Capturer) pump(gen int, proc rtpStream) {
	var warned, gotFirst bool
	var keys keyPacer
	kf, _ := proc.(keyframer)
	var seqOff uint16
	var tsOff uint32
	w := &stallWatch{start: time.Now(), done: make(chan struct{})}
	go c.watch(w, proc)
	for {
		buf, err := proc.Next()
		if err != nil {
			break
		}
		pkt := &rtp.Packet{}
		if err := pkt.Unmarshal(buf); err != nil || pkt.PayloadType != rtpPayloadType {
			continue // bukan paket video (mis. RTCP)
		}
		w.seen()
		if c.active.Load() != int64(gen) || w.err.Load() != nil {
			continue // sisa paket pipeline lama yang sudah diganti atau dinyatakan macet
		}
		c.rtpMu.Lock()
		if !gotFirst {
			gotFirst = true
			if c.rtpStarted { // lanjutkan dari paket terakhir pipeline sebelumnya
				seqOff = c.lastSeq + 1 - pkt.SequenceNumber
				gap := uint32(time.Since(c.lastAt).Seconds()*90000) + 1 // jam RTP video 90 kHz
				tsOff = c.lastTS + gap - pkt.Timestamp
			}
			log.Println("capture: frame pertama terkirim")
		}
		if kf != nil && keys.step(pkt, time.Now(), c.keyWanted.Swap(false)) {
			kf.KeyFrame()
		}
		pkt.SequenceNumber += seqOff
		pkt.Timestamp += tsOff
		c.lastSeq, c.lastTS, c.lastAt, c.rtpStarted = pkt.SequenceNumber, pkt.Timestamp, time.Now(), true
		c.rtpMu.Unlock()
		if err := c.track.WriteRTP(pkt); err != nil && !errors.Is(err, io.ErrClosedPipe) && !warned {
			log.Printf("capture: kirim RTP gagal: %v", err)
			warned = true
		}
	}
	close(w.done)
	err := proc.Wait(gotFirst)
	if stalled := w.err.Load(); stalled != nil {
		err = *stalled
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return // sengaja dihentikan
	}
	// Terus gagal tanpa satu gambar pun: jeda makin panjang (1, 2, 4, 8 detik).
	if gotFirst {
		c.noFrame = 0
	}
	delay := c.retryWait << c.noFrame
	if !gotFirst && c.noFrame < 3 {
		c.noFrame++
	}
	log.Printf("capture: encoder berhenti (%v), mulai ulang dalam %s", err, delay)
	c.proc = nil
	go c.retry(gen, delay)
}

func (c *Capturer) retry(gen int, delay time.Duration) {
	time.Sleep(delay)
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen || !c.watched() {
		return
	}
	c.startLocked()
}

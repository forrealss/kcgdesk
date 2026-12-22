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
}

// rtpStream: satu proses encoder yang sedang jalan.
type rtpStream interface {
	Next() ([]byte, error)      // paket RTP berikutnya; error kalau proses sudah selesai
	Kill()                      // hentikan proses (disengaja)
	Abort()                     // hentikan proses yang macet; dihitung sebagai kegagalan proses itu
	Wait(gotPackets bool) error // tunggu proses selesai; dipanggil sekali setelah Next gagal
	Desc() string               // keterangan untuk log
}

// encoderStarter menyalakan proses encoder; beda per sistem operasi.
type encoderStarter interface {
	Start(p encodeParams) (rtpStream, error)
}

type Capturer struct {
	desk     desktop
	track    *webrtc.TrackLocalStaticRTP
	starter  encoderStarter
	bitrate  int // kbps
	fps      int // batas frame per detik
	maxWidth int // 0 = resolusi asli; selain itu diperkecil ke lebar ini

	onViewers func(n int) // dipanggil saat jumlah viewer berubah (untuk status di laptop/PC)

	mu      sync.Mutex
	viewers int
	gen     int // naik setiap start/stop; pipeline lama tahu dirinya sudah usang
	proc    rtpStream
	stopped bool // agent berhenti; jangan nyalakan pipeline lagi
	noFrame int  // pipeline berturut-turut yang berakhir tanpa satu gambar pun

	// Batas tunggu sebelum encoder dianggap macet, dan jeda sebelum dinyalakan
	// ulang (lihat watch dan pump).
	firstWait, stallWait, retryWait time.Duration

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
	return &Capturer{desk: desk, track: track, starter: starter, bitrate: kbps, fps: fps,
		firstWait: firstFrameWait, stallWait: 3 * time.Second, retryWait: time.Second}, nil
}

func checkFPS(fps int) error {
	if fps < 1 || fps > 240 {
		return fmt.Errorf("fps %d di luar rentang 1-240", fps)
	}
	return nil
}

// SetProfile mengganti kualitas video saat sesi berjalan. Kalau pipeline
// sedang jalan, pipeline dinyalakan ulang (gambar terhenti sesaat, lalu
// mulai lagi dengan keyframe baru). changed=false kalau pengaturannya sama.
func (c *Capturer) SetProfile(kbps, fps, maxWidth int) (changed bool, err error) {
	if err := checkFPS(fps); err != nil {
		return false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bitrate == kbps && c.fps == fps && c.maxWidth == maxWidth {
		return false, nil
	}
	c.bitrate, c.fps, c.maxWidth = kbps, fps, maxWidth
	if c.viewers > 0 {
		c.killLocked()
		c.startLocked()
	}
	return true, nil
}

// outputSize: ukuran keluaran video; 0,0 = resolusi asli. Rasio dijaga dan
// tingginya dibulatkan genap (syarat encoder H.264 4:2:0).
func (c *Capturer) outputSize() (int, int) {
	st := c.desk.CurrentStream()
	w, h := int(st.Width), int(st.Height)
	if c.maxWidth <= 0 || w <= 0 || h <= 0 || w <= c.maxWidth {
		return 0, 0
	}
	return c.maxWidth &^ 1, (c.maxWidth*h/w + 1) &^ 1
}

// Pipeline hanya jalan selama ada viewer.
func (c *Capturer) Acquire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.viewers++
	if c.viewers == 1 {
		c.startLocked()
	}
	c.notifyLocked()
}

func (c *Capturer) Release() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.viewers == 0 {
		return
	}
	c.viewers--
	if c.viewers == 0 {
		c.stopLocked()
	}
	c.notifyLocked()
}

// Viewers: jumlah viewer yang sedang menonton.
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
	c.viewers = 0
	c.stopLocked()
}

func (c *Capturer) startLocked() {
	if c.stopped {
		return
	}
	c.gen++
	gen := c.gen
	outW, outH := c.outputSize()
	proc, err := c.starter.Start(encodeParams{Kbps: c.bitrate, FPS: c.fps, OutW: outW, OutH: outH})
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
	log.Printf("capture: pipeline jalan (%s, %d kbps, maks %d fps, %s)", proc.Desc(), c.bitrate, c.fps, res)
	c.active.Store(int64(gen))
	go c.pump(gen, proc)
}

func (c *Capturer) stopLocked() {
	if c.killLocked() {
		log.Println("capture: pipeline dihentikan (tidak ada viewer)")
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

func (c *Capturer) pump(gen int, proc rtpStream) {
	var warned, gotFirst bool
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
	if gen != c.gen || c.viewers == 0 {
		return
	}
	c.startLocked()
}

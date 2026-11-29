package main

// Tangkap layar: GStreamer membaca stream PipeWire dari portal, meng-encode
// H.264, membungkusnya jadi paket RTP, lalu mengirimnya lewat pipe (fd 4).
// Go tinggal meneruskan paket RTP itu ke semua viewer WebRTC.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

type Capturer struct {
	portal   *Portal
	track    *webrtc.TrackLocalStaticRTP
	encoder  string
	bitrate  int // kbps
	fps      int // batas frame per detik
	maxWidth int // 0 = resolusi asli; selain itu diperkecil ke lebar ini

	onViewers func(n int) // dipanggil saat jumlah viewer berubah (untuk file status)

	mu      sync.Mutex
	viewers int
	gen     int // naik setiap start/stop; pipeline lama tahu dirinya sudah usang
	cmd     *exec.Cmd
	stopped bool // sesi portal sudah selesai; jangan nyalakan pipeline lagi

	// Kesinambungan RTP antar-pipeline. Setiap gst-launch memulai nomor urut
	// dan timestamp dari angka acak; kalau diteruskan apa adanya, browser
	// (proteksi replay SRTP) membuang paket yang nomornya "mundur", dan video
	// macet setelah ganti kualitas. Jadi nomor urut dan timestamp disambung.
	active     atomic.Int64 // gen pipeline yang boleh mengirim
	rtpMu      sync.Mutex
	rtpStarted bool
	lastSeq    uint16
	lastTS     uint32
	lastAt     time.Time
}

func NewCapturer(p *Portal, track *webrtc.TrackLocalStaticRTP, encoder string, kbps, fps int) (*Capturer, error) {
	if _, err := pipeline(encoder, 0, kbps, fps, 0, 0); err != nil {
		return nil, err
	}
	return &Capturer{portal: p, track: track, encoder: encoder, bitrate: kbps, fps: fps}, nil
}

// SetProfile mengganti kualitas video saat sesi berjalan. Kalau pipeline
// sedang jalan, pipeline dinyalakan ulang (gambar terhenti sesaat, lalu
// mulai lagi dengan keyframe baru). changed=false kalau pengaturannya sama.
func (c *Capturer) SetProfile(kbps, fps, maxWidth int) (changed bool, err error) {
	if _, err := pipeline(c.encoder, 0, kbps, fps, 0, 0); err != nil {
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
	st := c.portal.CurrentStream()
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

func (c *Capturer) notifyLocked() {
	if c.onViewers != nil {
		go c.onViewers(c.viewers) // di luar kunci: menulis file tidak boleh menahan pipeline
	}
}

func (c *Capturer) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopped = true
	c.viewers = 0
	c.stopLocked()
}

func pipeline(encoder string, node uint32, kbps, fps, outW, outH int) (string, error) {
	if fps < 1 || fps > 240 {
		return "", fmt.Errorf("fps %d di luar rentang 1-240", fps)
	}
	gop := fps * 2 // keyframe tiap ±2 detik: viewer baru / paket hilang cepat pulih
	// keepalive-time: kirim ulang frame terakhir tiap 50 ms saat layar diam,
	// supaya keyframe periodik tetap muncul dan viewer baru cepat dapat gambar.
	// videorate drop-only: layar 144 Hz tidak perlu dikirim 144 fps; buang
	// kelebihannya supaya hemat kuota dan encoder. Framerate keluarannya harus
	// dikunci di caps: pipewiresrc memberi framerate variabel (0/1), dan tanpa
	// itu videorate meloloskan semua frame. drop-only = tidak menduplikasi
	// frame saat layar diam.
	src := fmt.Sprintf("pipewiresrc fd=3 path=%d do-timestamp=true keepalive-time=50 "+
		"! videorate drop-only=true max-rate=%d ! video/x-raw(ANY),framerate=%d/1 "+
		"! queue max-size-buffers=1 leaky=downstream", node, fps, fps)
	size := "" // kosong = resolusi asli
	if outW > 0 && outH > 0 {
		size = fmt.Sprintf(",width=%d,height=%d", outW, outH)
	}
	var enc string
	switch encoder {
	case "va": // GPU (VA-API); vapostproc sekaligus mengubah format dan ukuran
		enc = fmt.Sprintf("vapostproc ! video/x-raw(memory:VAMemory),format=NV12%s "+
			"! vah264enc rate-control=cbr bitrate=%d key-int-max=%d b-frames=0 target-usage=7", size, kbps, gop)
	case "openh264": // CPU, cadangan kalau VA-API bermasalah
		enc = fmt.Sprintf("videoconvert n-threads=4 ! videoscale ! video/x-raw,format=I420%s "+
			"! openh264enc bitrate=%d gop-size=%d usage-type=screen complexity=low rate-control=bitrate", size, kbps*1000, gop)
	default:
		return "", fmt.Errorf("encoder %q tidak dikenal (pilih va atau openh264)", encoder)
	}
	// rtpstreampay = framing RFC 4571 (panjang 2 byte + paket), aman lewat pipe.
	sink := "video/x-h264,profile=constrained-baseline ! h264parse " +
		"! rtph264pay pt=96 mtu=1200 config-interval=-1 aggregate-mode=zero-latency " +
		"! rtpstreampay ! fdsink fd=4 sync=false"
	return src + " ! " + enc + " ! " + sink, nil
}

func (c *Capturer) startLocked() {
	if c.stopped {
		return
	}
	c.gen++
	gen := c.gen
	cmd, r, err := c.spawn()
	if err != nil {
		log.Printf("capture: %v", err)
		go c.retry(gen)
		return
	}
	c.cmd = cmd
	res := "resolusi asli"
	if w, h := c.outputSize(); w > 0 {
		res = fmt.Sprintf("%dx%d", w, h)
	}
	log.Printf("capture: pipeline jalan (encoder=%s, %d kbps, maks %d fps, %s)", c.encoder, c.bitrate, c.fps, res)
	c.active.Store(int64(gen))
	go c.pump(gen, cmd, r)
}

func (c *Capturer) stopLocked() {
	if c.killLocked() {
		log.Println("capture: pipeline dihentikan (tidak ada viewer)")
	}
}

// killLocked mematikan pipeline yang sedang jalan; true kalau memang ada.
func (c *Capturer) killLocked() bool {
	c.gen++
	running := c.cmd != nil && c.cmd.Process != nil
	if running {
		_ = c.cmd.Process.Kill()
	}
	c.cmd = nil
	return running
}

func (c *Capturer) spawn() (*exec.Cmd, *os.File, error) {
	outW, outH := c.outputSize()
	desc, err := pipeline(c.encoder, c.portal.CurrentStream().NodeID, c.bitrate, c.fps, outW, outH)
	if err != nil {
		return nil, nil, err
	}
	pw, err := c.portal.OpenPipeWire()
	if err != nil {
		return nil, nil, err
	}
	defer pw.Close()
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer w.Close()

	cmd := exec.Command("gst-launch-1.0", append([]string{"-q"}, strings.Fields(desc)...)...)
	cmd.ExtraFiles = []*os.File{pw, w} // jadi fd 3 dan fd 4 di proses anak
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} // ikut mati kalau kcgdesk mati
	if err := cmd.Start(); err != nil {
		r.Close()
		return nil, nil, fmt.Errorf("gst-launch-1.0: %w", err)
	}
	return cmd, r, nil
}

func (c *Capturer) pump(gen int, cmd *exec.Cmd, r *os.File) {
	defer r.Close()
	var hdr [2]byte
	var warned, gotFirst bool
	var seqOff uint16
	var tsOff uint32
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			break
		}
		buf := make([]byte, binary.BigEndian.Uint16(hdr[:]))
		if _, err := io.ReadFull(r, buf); err != nil {
			break
		}
		pkt := &rtp.Packet{}
		if err := pkt.Unmarshal(buf); err != nil {
			continue
		}
		if c.active.Load() != int64(gen) {
			continue // sisa paket pipeline lama yang sudah diganti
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
	err := cmd.Wait()

	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return // sengaja dihentikan
	}
	log.Printf("capture: gstreamer berhenti (%v), mulai ulang dalam 1 detik", err)
	c.cmd = nil
	go c.retry(gen)
}

func (c *Capturer) retry(gen int) {
	time.Sleep(time.Second)
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen || c.viewers == 0 {
		return
	}
	c.startLocked()
}

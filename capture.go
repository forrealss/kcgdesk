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
	"syscall"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

type Capturer struct {
	portal  *Portal
	track   *webrtc.TrackLocalStaticRTP
	encoder string
	bitrate int // kbps
	fps     int // batas frame per detik

	mu      sync.Mutex
	viewers int
	gen     int // naik setiap start/stop; pipeline lama tahu dirinya sudah usang
	cmd     *exec.Cmd
	stopped bool // sesi portal sudah selesai; jangan nyalakan pipeline lagi
}

func NewCapturer(p *Portal, track *webrtc.TrackLocalStaticRTP, encoder string, kbps, fps int) (*Capturer, error) {
	if _, err := pipeline(encoder, 0, kbps, fps); err != nil {
		return nil, err
	}
	return &Capturer{portal: p, track: track, encoder: encoder, bitrate: kbps, fps: fps}, nil
}

// Pipeline hanya jalan selama ada viewer.
func (c *Capturer) Acquire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.viewers++
	if c.viewers == 1 {
		c.startLocked()
	}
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
}

func (c *Capturer) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopped = true
	c.viewers = 0
	c.stopLocked()
}

func pipeline(encoder string, node uint32, kbps, fps int) (string, error) {
	if fps < 1 || fps > 240 {
		return "", fmt.Errorf("fps %d di luar rentang 1-240", fps)
	}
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
	var enc string
	switch encoder {
	case "va": // GPU (VA-API)
		enc = fmt.Sprintf("vapostproc ! video/x-raw(memory:VAMemory),format=NV12 "+
			"! vah264enc rate-control=cbr bitrate=%d key-int-max=60 b-frames=0 target-usage=7", kbps)
	case "openh264": // CPU, cadangan kalau VA-API bermasalah
		enc = fmt.Sprintf("videoconvert n-threads=4 ! video/x-raw,format=I420 "+
			"! openh264enc bitrate=%d gop-size=60 usage-type=screen complexity=low rate-control=bitrate", kbps*1000)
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
	log.Printf("capture: pipeline jalan (encoder=%s, %d kbps, maks %d fps)", c.encoder, c.bitrate, c.fps)
	go c.pump(gen, cmd, r)
}

func (c *Capturer) stopLocked() {
	c.gen++
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
		log.Println("capture: pipeline dihentikan (tidak ada viewer)")
	}
	c.cmd = nil
}

func (c *Capturer) spawn() (*exec.Cmd, *os.File, error) {
	desc, err := pipeline(c.encoder, c.portal.Stream.NodeID, c.bitrate, c.fps)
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
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} // ikut mati kalau desk mati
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
		if !gotFirst {
			gotFirst = true
			log.Println("capture: frame pertama terkirim")
		}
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

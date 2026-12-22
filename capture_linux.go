//go:build linux

package main

// Encoder Linux: GStreamer membaca stream PipeWire dari portal, meng-encode
// H.264, membungkusnya jadi paket RTP, lalu mengirimnya lewat pipe (fd 4).

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// firstFrameWait: gambar pertama biasanya keluar dalam ±0,2 detik.
const firstFrameWait = 4 * time.Second

type gstStarter struct {
	portal  *Portal
	encoder string // va (GPU) atau openh264 (CPU)
}

// newGstStarter: encoder "auto" memilih VA-API kalau GPU-nya bisa
// meng-encode H.264, selain itu openh264 (CPU).
func newGstStarter(p *Portal, encoder string) (*gstStarter, error) {
	if encoder == "auto" {
		var err error
		if encoder, err = pickGstEncoder(); err != nil {
			return nil, err
		}
		log.Printf("capture: encoder %s (dipilih otomatis)", encoder)
	}
	if encoder == "va" && !vaHasVBR() {
		encoder = "va-cbr"
		log.Println("capture: driver GPU ini tidak punya VBR; layar diam memakai kuota lebih banyak")
	}
	if _, err := gstPipeline(encoder, 0, encodeParams{Kbps: 1000, FPS: 30}); err != nil {
		return nil, err
	}
	return &gstStarter{portal: p, encoder: encoder}, nil
}

// pickGstEncoder: plugin va GStreamer hanya mendaftarkan vah264enc kalau
// GPU dan drivernya memang bisa meng-encode H.264 (mis. tidak ada di laptop
// yang hanya memakai driver NVIDIA), jadi cukup dicek keberadaannya.
func pickGstEncoder() (string, error) {
	for _, c := range []struct{ name, element string }{{"va", "vah264enc"}, {"openh264", "openh264enc"}} {
		if exec.Command("gst-inspect-1.0", "--exists", c.element).Run() == nil {
			return c.name, nil
		}
	}
	return "", errors.New("encoder H.264 GStreamer tidak ditemukan (vah264enc atau openh264enc); pasang gstreamer1.0-plugins-bad")
}

// vaHasVBR: mode bitrate vah264enc bergantung driver GPU.
func vaHasVBR() bool {
	out, err := exec.Command("gst-inspect-1.0", "vah264enc").Output()
	return err == nil && regexp.MustCompile(`\(\d+\): vbr\s`).Match(out)
}

// vaRateControl: VBR dengan puncak kbps. CBR memaksa encoder memenuhi bitrate
// walau layar diam: ±2 GB/jam untuk gambar yang tidak berubah. min-qp membuat
// encoder berhenti menambah bit begitu teks sudah tajam; tanpa itu keyframe
// layar diam terus membesar. Angkanya diukur di Radeon 760M: dibanding CBR,
// teks dan gerakan sama tajam, dan puncak serta keyframe-nya lebih kecil.
func vaRateControl(encoder string, kbps int) string {
	if encoder == "va-cbr" {
		return fmt.Sprintf("rate-control=cbr bitrate=%d", kbps)
	}
	return fmt.Sprintf("rate-control=vbr bitrate=%d target-percentage=80 min-qp=20", kbps*80/100)
}

func gstPipeline(encoder string, node uint32, p encodeParams) (string, error) {
	if err := checkFPS(p.FPS); err != nil {
		return "", err
	}
	fps, kbps := p.FPS, p.Kbps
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
	if p.OutW > 0 && p.OutH > 0 {
		size = fmt.Sprintf(",width=%d,height=%d", p.OutW, p.OutH)
	}
	var enc string
	switch encoder {
	case "va", "va-cbr": // GPU (VA-API); vapostproc sekaligus mengubah format dan ukuran
		enc = fmt.Sprintf("vapostproc ! video/x-raw(memory:VAMemory),format=NV12%s "+
			"! vah264enc %s key-int-max=%d b-frames=0 target-usage=7", size, vaRateControl(encoder, kbps), gop)
	case "openh264": // CPU, cadangan kalau VA-API bermasalah
		enc = fmt.Sprintf("videoconvert n-threads=4 ! videoscale ! video/x-raw,format=I420%s "+
			"! openh264enc bitrate=%d gop-size=%d usage-type=screen complexity=low rate-control=bitrate", size, kbps*1000, gop)
	default:
		return "", fmt.Errorf("encoder %q tidak dikenal (pilih va atau openh264)", encoder)
	}
	// rtpstreampay = framing RFC 4571 (panjang 2 byte + paket), aman lewat pipe.
	sink := fmt.Sprintf("video/x-h264,profile=constrained-baseline ! h264parse "+
		"! rtph264pay pt=%d mtu=1200 config-interval=-1 aggregate-mode=zero-latency "+
		"! rtpstreampay ! fdsink fd=4 sync=false", rtpPayloadType)
	return src + " ! " + enc + " ! " + sink, nil
}

func (g *gstStarter) Start(p encodeParams) (rtpStream, error) {
	desc, err := gstPipeline(g.encoder, g.portal.CurrentStream().NodeID, p)
	if err != nil {
		return nil, err
	}
	pw, err := g.portal.OpenPipeWire()
	if err != nil {
		return nil, err
	}
	defer pw.Close()
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer w.Close()

	cmd := exec.Command("gst-launch-1.0", append([]string{"-q"}, strings.Fields(desc)...)...)
	cmd.ExtraFiles = []*os.File{pw, w} // jadi fd 3 dan fd 4 di proses anak
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} // ikut mati kalau kcgdesk mati
	if err := cmd.Start(); err != nil {
		r.Close()
		return nil, fmt.Errorf("gst-launch-1.0: %w", err)
	}
	return &gstProc{cmd: cmd, r: r, encoder: g.encoder}, nil
}

// gstProc membaca paket RTP berbingkai RFC 4571 dari pipe gst-launch.
type gstProc struct {
	cmd     *exec.Cmd
	r       *os.File
	encoder string
	hdr     [2]byte
}

func (g *gstProc) Next() ([]byte, error) {
	if _, err := io.ReadFull(g.r, g.hdr[:]); err != nil {
		return nil, err
	}
	buf := make([]byte, binary.BigEndian.Uint16(g.hdr[:]))
	if _, err := io.ReadFull(g.r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func (g *gstProc) Kill()  { _ = g.cmd.Process.Kill() }
func (g *gstProc) Abort() { g.Kill() }

func (g *gstProc) Wait(bool) error {
	g.r.Close()
	return g.cmd.Wait()
}

func (g *gstProc) Desc() string { return "gstreamer, encoder=" + g.encoder }

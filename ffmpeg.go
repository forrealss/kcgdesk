package main

// FFmpeg sebagai encoder (dipakai versi Windows): tangkap layar, encode
// H.264, lalu kirim paket RTP ke 127.0.0.1 lewat UDP. Bagian ini tidak
// bergantung OS supaya bisa diuji di Linux dengan ffmpeg biasa
// (ffmpeg_test.go); yang khusus Windows ada di capture_windows.go.

import (
	"bytes"
	"fmt"
	"log"
	"net"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// ffmpegEncoder: satu pilihan encoder H.264 di FFmpeg.
type ffmpegEncoder struct {
	Name   string // nama pendek untuk flag -encoder dan log
	Codec  string // -c:v
	PixFmt string // format piksel masukan encoder
	Opts   func(p encodeParams) []string
}

// cbr: bitrate konstan dengan buffer 1 detik (keyframe layar cukup besar).
func cbr(p encodeParams) []string {
	k := strconv.Itoa(p.Kbps) + "k"
	return []string{"-b:v", k, "-maxrate", k, "-bufsize", k}
}

// vbr: puncaknya sama dengan cbr, tapi layar diam tidak dipaksa memenuhi bitrate.
func vbr(p encodeParams) []string {
	k := strconv.Itoa(p.Kbps) + "k"
	return []string{"-b:v", strconv.Itoa(p.Kbps*80/100) + "k", "-maxrate", k, "-bufsize", k, "-qmin", strconv.Itoa(p.minQP())}
}

// gop: keyframe tiap ±2 detik, supaya viewer baru / paket hilang cepat pulih.
func gop(p encodeParams) string { return strconv.Itoa(p.FPS * 2) }

// ffmpegEncoders berurutan dari yang paling disukai: encoder GPU (NVIDIA,
// Intel, AMD, Media Foundation) lalu CPU. Semua dibatasi ke profil
// constrained baseline tanpa B-frame, sesuai yang dinegosiasikan ke browser
// (profile-level-id 42e01f), dan diatur untuk latensi rendah.
var ffmpegEncoders = []ffmpegEncoder{
	{"nvenc", "h264_nvenc", "nv12", func(p encodeParams) []string {
		return append([]string{"-preset", "p1", "-tune", "ull", "-zerolatency", "1", "-delay", "0",
			"-rc", "vbr", "-profile:v", "baseline", "-bf", "0", "-g", gop(p)}, vbr(p)...)
	}},
	{"qsv", "h264_qsv", "nv12", func(p encodeParams) []string {
		return append([]string{"-preset", "veryfast", "-async_depth", "1",
			"-profile:v", "baseline", "-bf", "0", "-g", gop(p)}, cbr(p)...)
	}},
	{"amf", "h264_amf", "nv12", func(p encodeParams) []string {
		return append([]string{"-usage", "ultralowlatency", "-quality", "speed", "-rc", "cbr",
			"-profile:v", "constrained_baseline", "-bf", "0", "-g", gop(p)}, cbr(p)...)
	}},
	{"mf", "h264_mf", "nv12", func(p encodeParams) []string { // Media Foundation, encoder GPU bawaan driver
		return append([]string{"-hw_encoding", "1", "-scenario", "display_remoting", "-rate_control", "cbr",
			"-bf", "0", "-g", gop(p)}, cbr(p)...)
	}},
	{"x264", "libx264", "yuv420p", func(p encodeParams) []string {
		return append([]string{"-preset", "ultrafast", "-tune", "zerolatency", "-qmin", strconv.Itoa(p.minQP()),
			"-profile:v", "baseline", "-bf", "0", "-g", gop(p)}, cbr(p)...)
	}},
	{"mf-sw", "h264_mf", "nv12", func(p encodeParams) []string { // encoder CPU bawaan Windows
		return append([]string{"-scenario", "display_remoting", "-rate_control", "cbr",
			"-bf", "0", "-g", gop(p)}, cbr(p)...)
	}},
	{"openh264", "libopenh264", "yuv420p", func(p encodeParams) []string {
		return append([]string{"-profile:v", "constrained_baseline", "-rc_mode", "bitrate",
			"-allow_skip_frames", "1", "-g", gop(p)}, cbr(p)...)
	}},
}

func ffmpegEncoderNames() []string {
	var names []string
	for _, e := range ffmpegEncoders {
		names = append(names, e.Name)
	}
	return names
}

// ddagrabInput: layar utama lewat Desktop Duplication (DXGI) — cepat, kursor
// ikut digambar, dan frame diulang saat layar diam (keyframe tetap rutin).
func ddagrabInput(p encodeParams) []string {
	return []string{"-f", "lavfi", "-i",
		fmt.Sprintf("ddagrab=output_idx=0:framerate=%d:draw_mouse=1,hwdownload,format=bgra", p.FPS)}
}

// gdigrabInput: cadangan lewat GDI kalau ddagrab gagal (mis. VM tanpa GPU).
// w, h = ukuran layar utama, yang selalu berada di pojok kiri atas (0,0).
func gdigrabInput(p encodeParams, w, h int32) []string {
	args := []string{"-f", "gdigrab", "-framerate", strconv.Itoa(p.FPS), "-draw_mouse", "1"}
	if w > 0 && h > 0 {
		args = append(args, "-offset_x", "0", "-offset_y", "0", "-video_size", fmt.Sprintf("%dx%d", w, h))
	}
	return append(args, "-i", "desktop")
}

// ffmpegArgs menyusun perintah lengkap: input layar -> (perkecil) -> encoder
// -> RTP ke 127.0.0.1:port. Paketnya sama dengan GStreamer di Linux
// (pt=96, maks 1200 byte agar muat di MTU Tailscale), jadi diteruskan Go
// dengan cara yang sama.
func ffmpegArgs(input []string, enc ffmpegEncoder, p encodeParams, port int) []string {
	vf := "format=" + enc.PixFmt
	if p.OutW > 0 && p.OutH > 0 {
		vf = fmt.Sprintf("scale=%d:%d:flags=bilinear,%s", p.OutW, p.OutH, vf)
	}
	args := []string{"-hide_banner", "-nostdin", "-nostats", "-loglevel", "warning"}
	args = append(args, input...)
	args = append(args, "-an", "-sn", "-vf", vf, "-fps_mode", "passthrough", "-c:v", enc.Codec)
	args = append(args, enc.Opts(p)...)
	// dump_extra: SPS/PPS diulang di setiap keyframe, supaya viewer yang baru
	// masuk langsung bisa men-decode (beberapa encoder hanya mengirimnya sekali).
	return append(args, "-bsf:v", "dump_extra=freq=keyframe",
		"-f", "rtp", "-payload_type", strconv.Itoa(rtpPayloadType), "-ssrc", "1", "-rtpflags", "skip_rtcp",
		fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1200&rtcpport=%d", port, port))
}

// ffmpegProbeArgs: encode beberapa frame video uji; berhasil = encoder bisa dipakai.
func ffmpegProbeArgs(enc ffmpegEncoder) []string {
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=black:s=1280x720:r=30", "-frames:v", "5",
		"-vf", "format=" + enc.PixFmt, "-c:v", enc.Codec}
	args = append(args, enc.Opts(encodeParams{Kbps: 2000, FPS: 30})...)
	return append(args, "-f", "null", "-")
}

// probeFFmpegEncoders mencoba encoder satu per satu (want = "auto" atau satu
// nama) lewat run, yang menjalankan ffmpeg dengan argumen tertentu. Hasilnya
// encoder yang bisa dipakai (urut pilihan) dan catatan untuk yang gagal.
func probeFFmpegEncoders(run func(args []string) ([]byte, error), want string) (ok []ffmpegEncoder, notes []string) {
	list, err := run([]string{"-hide_banner", "-encoders"})
	if err != nil {
		return nil, []string{fmt.Sprintf("ffmpeg tidak bisa dijalankan: %v", err)}
	}
	for _, e := range ffmpegEncoders {
		if want != "auto" && want != "" && e.Name != want {
			continue
		}
		if !bytes.Contains(list, []byte(" "+e.Codec+" ")) {
			notes = append(notes, e.Name+": tidak ada di build ffmpeg ini")
			continue
		}
		if out, err := run(ffmpegProbeArgs(e)); err != nil {
			notes = append(notes, fmt.Sprintf("%s: tidak bisa dipakai (%s)", e.Name, ffmpegError(out, err)))
			continue
		}
		ok = append(ok, e)
	}
	return ok, notes
}

// ffmpegError: baris pertama keluaran ffmpeg biasanya penyebab aslinya
// (mis. "no CUDA-capable device"); baris sesudahnya hanya akibat.
func ffmpegError(out []byte, err error) string {
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return err.Error()
}

// listenRTP membuka port UDP di 127.0.0.1 untuk menerima paket dari ffmpeg.
func listenRTP() (*net.UDPConn, int, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, 0, err
	}
	_ = conn.SetReadBuffer(4 << 20) // paket keyframe datang beruntun
	return conn, conn.LocalAddr().(*net.UDPAddr).Port, nil
}

// udpRTP: rtpStream dari proses ffmpeg yang mengirim RTP ke conn.
type udpRTP struct {
	conn   *net.UDPConn
	cmd    *exec.Cmd
	desc   string
	done   chan struct{}
	err    error
	killed atomic.Bool
	onExit func(gotPackets bool) // proses selesai sendiri (bukan karena Kill)
}

// startUDPRTP menjalankan cmd (yang sudah diarahkan ke port conn).
// afterStart dipanggil tepat setelah proses jalan (Windows: masukkan ke job object).
func startUDPRTP(cmd *exec.Cmd, conn *net.UDPConn, desc string, afterStart func(*exec.Cmd), onExit func(bool)) (*udpRTP, error) {
	if err := cmd.Start(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("ffmpeg: %w", err)
	}
	if afterStart != nil {
		afterStart(cmd)
	}
	u := &udpRTP{conn: conn, cmd: cmd, desc: desc, done: make(chan struct{}), onExit: onExit}
	go func() {
		u.err = cmd.Wait()
		close(u.done)
		conn.Close() // Next berhenti begitu ffmpeg selesai
	}()
	return u, nil
}

func (u *udpRTP) Next() ([]byte, error) {
	buf := make([]byte, 1600)
	n, err := u.conn.Read(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

func (u *udpRTP) Kill() {
	u.killed.Store(true)
	_ = u.cmd.Process.Kill()
}

// Abort: tidak ditandai disengaja, jadi onExit tetap dipanggil dan encoder yang
// macet terus akan diganti (lihat ffmpegStarter.exited).
func (u *udpRTP) Abort() { _ = u.cmd.Process.Kill() }

func (u *udpRTP) Wait(gotPackets bool) error {
	<-u.done
	if !u.killed.Load() && u.onExit != nil {
		u.onExit(gotPackets)
	}
	return u.err
}

func (u *udpRTP) Desc() string { return u.desc }

// logLines meneruskan keluaran proses (mis. stderr ffmpeg) ke log, per baris.
type logLines struct {
	prefix string
	skip   []string // baris yang memuat salah satu teks ini (huruf kecil) tidak dicatat: pesan rutin yang tidak berguna
	mu     sync.Mutex
	buf    []byte
	errMsg string // error pertama (gst-launch "ERROR:", pipewire "[E]"), untuk ditampilkan ke pengguna
	// hold: catatan rinci GStreamer (GST_DEBUG) disimpan dulu. Yang terakhir baru
	// dicatat kalau prosesnya berhenti sendiri (release), untuk mengetahui sebabnya.
	hold bool
	held []string
	seen func(line string) // dipanggil untuk setiap baris yang dicatat
}

// gstDetail: "0:00:03.1 12 34 ERROR kategori berkas.c:1800:fungsi:<elemen> pesan".
var gstDetail = regexp.MustCompile(`^\d+:\d\d:\d\d\.\d+ +\d+ +\S+ +(?:ERROR|WARN) +(\S+) +[^ :]+:\d+:[^:]*:(.*)$`)

// keep menyimpan line kalau itu catatan rinci; yang sama hanya sekali.
func (l *logLines) keep(line string) bool {
	m := gstDetail.FindStringSubmatch(line)
	if !l.hold || m == nil {
		return false
	}
	if s := m[1] + ": " + strings.TrimSpace(m[2]); !slices.Contains(l.held, s) {
		l.held = append(l.held, s)
		l.held = l.held[max(0, len(l.held)-6):]
	}
	return true
}

func (l *logLines) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.held {
		log.Print(l.prefix + s)
	}
	l.held = nil
}

// gstErrorText: "ERROR: from element /GstPipeline:pipeline0/GstX:x0: pesan" -> "pesan".
func gstErrorText(line string) string {
	s := strings.TrimSpace(strings.TrimPrefix(line, "ERROR:"))
	if rest, ok := strings.CutPrefix(s, "from element "); ok {
		if i := strings.Index(rest, ": "); i >= 0 {
			return strings.TrimSpace(rest[i+2:])
		}
	}
	return s
}

// pwErrorText: "[E][01:02:03.456] mod.x | [file.c: 12 fn()] pesan" -> "pesan".
func pwErrorText(line string) string {
	if i := strings.LastIndex(line, "] "); i >= 0 {
		return strings.TrimSpace(line[i+2:])
	}
	return line
}

// firstError: pesan error pertama dari proses, kalau ada.
func (l *logLines) firstError() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.errMsg
}

func (l *logLines) skipped(line string) bool {
	line = strings.ToLower(line)
	return slices.ContainsFunc(l.skip, func(s string) bool { return strings.Contains(line, s) })
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			break
		}
		if line := strings.TrimSpace(string(l.buf[:i])); line != "" && !l.skipped(line) && !l.keep(line) {
			log.Print(l.prefix + line)
			if l.seen != nil {
				l.seen(line)
			}
			if l.errMsg == "" && strings.HasPrefix(line, "ERROR:") {
				l.errMsg = gstErrorText(line)
			}
			if l.errMsg == "" && strings.HasPrefix(line, "[E]") {
				l.errMsg = pwErrorText(line)
			}
		}
		l.buf = l.buf[i+1:]
	}
	if len(l.buf) > 4096 { // baris tanpa akhir: jangan menumpuk
		log.Print(l.prefix + string(l.buf))
		l.buf = nil
	}
	return len(p), nil
}

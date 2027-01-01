//go:build linux

package main

// Suara dan mic di Linux lewat PipeWire:
//   - Suara: GStreamer (gst-launch-1.0) merekam "monitor" speaker default,
//     yaitu suara yang sedang diputar laptop, dan ikut pindah kalau speaker
//     default berganti (mis. headset dicolok). Opus 96 kbps stereo, lewat pipe.
//   - Mic: sumber suara (mic) baru bernama "Mic HP (kcgdesk)". Paket Opus dari
//     HP dikirim lewat UDP 127.0.0.1 ke module-rtp-source PipeWire, yang
//     menyesuaikan kecepatan putar dengan jam HP (jam HP dan laptop tidak
//     pernah persis sama; tanpa penyesuaian, suara putus sesaat secara
//     berkala). Saat HP diam, mic ini berisi hening. priority.session rendah
//     supaya tidak pernah dipilih otomatis jadi mic default. Kalau module itu
//     tidak ada (PipeWire lama), dipakai pipeline GStreamer sebagai cadangan.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
)

type gstAudio struct {
	audio  bool // penangkap suara (GStreamer)
	pwMic  bool // mic virtual lewat module-rtp-source PipeWire
	gstMic bool // mic virtual lewat GStreamer (cadangan)
}

func newAudioBackend() audioBackend { return newGstAudio() }

// newGstAudio memeriksa plugin GStreamer dan module PipeWire yang dibutuhkan.
func newGstAudio() *gstAudio {
	has := func(elements ...string) bool {
		for _, e := range elements {
			if exec.Command("gst-inspect-1.0", "--exists", e).Run() != nil {
				log.Printf("audio: elemen GStreamer %s tidak ada", e)
				return false
			}
		}
		return true
	}
	g := &gstAudio{audio: has("pipewiresrc", "opusenc", "rtpopuspay", "rtpstreampay"), pwMic: pipewireRTPOpus()}
	if !g.pwMic {
		g.gstMic = has("pipewiresink", "udpsrc", "rtpjitterbuffer", "rtpopusdepay", "opusdec", "audiomixer", "audiotestsrc")
	}
	return g
}

func (g *gstAudio) Caps() (bool, bool) { return g.audio, g.pwMic || g.gstMic }

// pipewireRTPOpus: PipeWire 1.x dengan module-rtp-source (mendukung Opus).
func pipewireRTPOpus() bool {
	if _, err := exec.LookPath("pipewire"); err != nil {
		return false
	}
	var mods []string
	for _, pat := range []string{"/usr/lib*/pipewire-0.3/libpipewire-module-rtp-source.so",
		"/usr/lib/*/pipewire-0.3/libpipewire-module-rtp-source.so"} {
		m, _ := filepath.Glob(pat)
		mods = append(mods, m...)
	}
	if len(mods) == 0 {
		return false
	}
	out, err := exec.Command("pipewire", "--version").Output()
	if err != nil {
		return false
	}
	// "Linked with libpipewire 1.6.2"
	m := regexp.MustCompile(`libpipewire (\d+)\.`).FindSubmatch(out)
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(string(m[1]))
	return major >= 1
}

// captureClass: jenis stream penangkap suara. Dengan "Stream/Input/Audio" biasa,
// GNOME menganggapnya aplikasi yang memakai mic: ikon dan slider mic muncul
// setiap Suara dinyalakan, lalu hilang saat dimatikan, padahal tidak ada mic yang
// dipakai. Yang berakhiran /Internal tidak ditampilkan ke GNOME.
const captureClass = "Stream/Input/Audio/Internal"

// gstCaptureArgs: suara laptop -> Opus RTP berbingkai RFC 4571 ke fd 3.
// Caps stereo tepat setelah pipewiresrc, supaya stream PipeWire-nya stereo
// (tanpa itu PipeWire memberi mono). dont-reconnect=false: ikut pindah kalau
// speaker default berganti (mis. headset Bluetooth tersambung); bawaan
// pipewiresrc tetap di speaker lama, jadi HP hanya mendengar hening.
//
// lite: mono 32 kbps, 60 ms per paket. Setiap paket membawa ±120 byte tambahan
// (RTP, SRTP, dan Tailscale), jadi paket 20 ms menghabiskan 48 kbps hanya untuk
// pembungkusnya, lebih banyak daripada suaranya sendiri.
func gstCaptureArgs(lite bool) []string {
	channels, bitrate, frame := 2, 96000, 20
	if lite {
		channels, bitrate, frame = 1, 32000, 60
	}
	return []string{"-q",
		"pipewiresrc", `stream-properties="props,media.class=` + captureClass + `,stream.capture.sink=true,node.dont-reconnect=false,node.name=kcgdesk-audio,node.description=\"kcgdesk: suara ke HP\""`,
		"!", "audio/x-raw,channels=2,rate=48000",
		"!", "audioconvert", "!", "audioresample",
		"!", fmt.Sprintf("audio/x-raw,rate=48000,channels=%d", channels),
		"!", "opusenc", fmt.Sprintf("bitrate=%d", bitrate), fmt.Sprintf("frame-size=%d", frame),
		"!", "rtpopuspay", fmt.Sprintf("pt=%d", opusPayloadType),
		"!", "rtpstreampay", "!", "fdsink", "fd=3", "sync=false",
	}
}

func (g *gstAudio) StartCapture(lite bool) (rtpStream, error) {
	if !g.audio {
		return nil, errNoAudio
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer w.Close()
	lines := &logLines{prefix: "audio: "}
	cmd := exec.Command("gst-launch-1.0", gstCaptureArgs(lite)...)
	cmd.ExtraFiles = []*os.File{w} // jadi fd 3 di proses anak
	cmd.Stdout = lines
	cmd.Stderr = lines
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		r.Close()
		return nil, fmt.Errorf("gst-launch-1.0: %w", err)
	}
	return &gstAudioProc{gstProc: gstProc{cmd: cmd, r: r, encoder: "opus"}, lines: lines, lite: lite}, nil
}

// gstAudioProc: seperti gstProc, tapi error-nya berisi pesan GStreamer.
type gstAudioProc struct {
	gstProc
	lines *logLines
	lite  bool
}

func (g *gstAudioProc) Wait(got bool) error {
	err := g.gstProc.Wait(got)
	if msg := g.lines.firstError(); msg != "" {
		return errors.New(msg)
	}
	return err
}

func (g *gstAudioProc) Desc() string {
	if g.lite {
		return "gstreamer, opus 32 kbps mono"
	}
	return "gstreamer, opus 96 kbps stereo"
}

func (g *gstAudio) StartMic() (micSink, error) {
	switch {
	case g.pwMic:
		return startPipeWireMic()
	case g.gstMic:
		return startGstMic()
	}
	return nil, errNoAudio
}

// KeepMic: module-rtp-source tidur selama tidak ada yang merekam. Pipeline
// GStreamer cadangannya bekerja terus, jadi baru dinyalakan kalau diperlukan.
func (g *gstAudio) KeepMic() bool { return g.pwMic }

// HoldMic merekam mic virtual ke /dev/null selama Mic HP nyala.
//
// GNOME menampilkan slider mic (di bawah slider volume) dan ikon mic hanya selama
// ada aplikasi yang merekam. Tanpa ini slidernya hilang-muncul mengikuti
// aplikasinya, dan mic HP yang sedang nyala tidak terlihat di laptop.
//
// dont-fallback dan linger: kalau mic virtualnya belum atau sudah tidak ada, yang
// ini menunggu; tanpa itu WirePlumber memberinya mic bawaan laptop.
func (g *gstAudio) HoldMic() (func(), error) {
	cmd := exec.Command("pw-record", holdMicArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	return func() { _ = cmd.Process.Kill(); <-done }, nil
}

var holdMicArgs = []string{"--target", "kcgdesk-mic", "--raw", "--rate", "48000", "--channels", "1", "--latency", "1024",
	"--properties", `{ node.name = kcgdesk-mic-on, node.description = "kcgdesk: Mic HP nyala", application.name = kcgdesk,` +
		` node.dont-fallback = true, node.dont-move = true, node.linger = true }`, "-"}

// pwMicConf: konfigurasi proses "pipewire -c" (klien, bukan daemon kedua)
// yang memuat module-rtp-source sebagai mic virtual. Paket diterima di
// 127.0.0.1:port dan hanya dari 127.0.0.1:port.
func pwMicConf(port int) string {
	return fmt.Sprintf(`context.properties = { log.level = 2 }
context.spa-libs = {
    audio.convert.* = audioconvert/libspa-audioconvert
    support.*       = support/libspa-support
}
context.modules = [
    { name = libpipewire-module-rt, args = { }, flags = [ ifexists nofail ] }
    { name = libpipewire-module-protocol-native }
    { name = libpipewire-module-client-node }
    { name = libpipewire-module-adapter }
    { name = libpipewire-module-rtp-source
      args = {
        source.ip = 127.0.0.1
        source.port = %d
        sess.media = opus
        sess.latency.msec = 60
        node.always-process = true
        audio.rate = 48000
        audio.channels = 1
        audio.position = [ MONO ]
        stream.props = {
          media.class = Audio/Source
          node.name = kcgdesk-mic
          node.description = "Mic HP (kcgdesk)"
          priority.session = 0
          rtp.ptime = 20
        }
      }
    }
]
`, port)
}

// reuseAddr: SO_REUSEADDR, supaya pengirim bisa memakai port yang juga
// dipakai module-rtp-source (module itu hanya menerima dari port yang sama).
func reuseAddr(_, _ string, c syscall.RawConn) error {
	var serr error
	if err := c.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	}); err != nil {
		return err
	}
	return serr
}

func startPipeWireMic() (micSink, error) {
	// Pengirim bind duluan; module-rtp-source lalu bind ke port yang sama dan
	// "connect" ke 127.0.0.1:port, jadi paket ke port itu sampai ke module.
	lc := net.ListenConfig{Control: reuseAddr}
	pc, err := lc.ListenPacket(context.Background(), "udp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	conn := pc.(*net.UDPConn)
	port := conn.LocalAddr().(*net.UDPAddr).Port
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	f, err := os.CreateTemp(dir, "kcgdesk-mic-*.conf")
	if err != nil {
		conn.Close()
		return nil, err
	}
	conf := f.Name()
	_, err = f.WriteString(pwMicConf(port))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(conf)
		conn.Close()
		return nil, err
	}
	cmd := exec.Command("pipewire", "-c", conf)
	// igmp: selama mic diam, module mencoba bergabung ulang ke grup multicast
	// setiap 35 detik (padahal alamatnya unicast) dan gagal; tidak berguna.
	// underrun: wajar setiap Mic dimatikan. Selama nyala tidak terjadi, karena
	// micPacer selalu memberi sesuatu; suara yang telat ada di ringkasannya.
	lines := &logLines{prefix: "mic: ", skip: []string{"igmp", "underrun"}, seen: func(line string) {
		// PipeWire dimulai ulang: mic virtualnya sudah hilang, tapi proses ini
		// tetap jalan. Dihentikan, supaya micRouter menyalakannya lagi.
		if strings.Contains(line, "on_core_error()") {
			_ = cmd.Process.Kill()
		}
	}}
	cmd.Env = append(os.Environ(), "PIPEWIRE_LOG_SYSTEMD=false") // kalau tidak, juga menulis langsung ke journal tanpa disaring
	cmd.Stdout = lines
	cmd.Stderr = lines
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} // mic virtual ikut hilang kalau kcgdesk mati
	if err := cmd.Start(); err != nil {
		os.Remove(conf)
		conn.Close()
		return nil, fmt.Errorf("pipewire: %w", err)
	}
	return newProcMic(cmd, conn, port, lines, func() { os.Remove(conf) }), nil
}

// gstMicArgs: Opus RTP dari port UDP -> mic virtual "Mic HP (kcgdesk)"
// (cadangan tanpa module-rtp-source; tidak menyesuaikan jam HP).
func gstMicArgs(port int) []string {
	const mono = "audio/x-raw,format=S16LE,rate=48000,channels=1"
	return []string{"-q",
		"audiomixer", "name=mix", "latency=40000000", "!", mono,
		"!", "pipewiresink", "mode=provide",
		`stream-properties="props,media.class=Audio/Source,node.name=kcgdesk-mic,node.description=\"Mic HP (kcgdesk)\",priority.session=0"`,
		// dasar hening: mic virtual tetap mengalir saat HP diam
		"audiotestsrc", "is-live=true", "wave=silence", "samplesperbuffer=480", "!", mono, "!", "mix.",
		"udpsrc", "address=127.0.0.1", fmt.Sprintf("port=%d", port),
		fmt.Sprintf("caps=application/x-rtp,media=audio,clock-rate=48000,encoding-name=OPUS,payload=%d", opusPayloadType),
		"!", "rtpjitterbuffer", "latency=60", "drop-on-latency=true",
		"!", "rtpopusdepay", "!", "opusdec", "plc=true", "use-inband-fec=true",
		"!", "audioconvert", "!", "audioresample", "!", mono, "!", "mix.",
	}
}

func startGstMic() (micSink, error) {
	return startGstUDP("mic: ", func(port int) ([]string, error) { return gstMicArgs(port), nil }, nil)
}

// procMic: proses mic atau kamera virtual (pipewire atau gst-launch) yang
// menerima paket RTP di 127.0.0.1:port.
type procMic struct {
	cmd   *exec.Cmd
	conn  *net.UDPConn
	dst   *net.UDPAddr
	lines *logLines
	done  chan struct{}
	ended atomic.Bool // ditutup oleh kita, bukan berhenti sendiri
	err   error
}

func newProcMic(cmd *exec.Cmd, conn *net.UDPConn, port int, lines *logLines, cleanup func()) *procMic {
	m := &procMic{cmd: cmd, conn: conn, dst: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port},
		lines: lines, done: make(chan struct{})}
	go func() {
		m.err = cmd.Wait()
		if !m.ended.Load() {
			lines.release()
		}
		if cleanup != nil {
			cleanup()
		}
		conn.Close()
		close(m.done)
	}()
	return m
}

func (m *procMic) Write(b []byte) error {
	_, err := m.conn.WriteToUDP(b, m.dst) // gagal sesaat (proses belum siap) tidak apa-apa
	return err
}

func (m *procMic) Close() {
	m.ended.Store(true)
	_ = m.cmd.Process.Kill()
	<-m.done
}

func (m *procMic) Done() <-chan struct{} { return m.done }

func (m *procMic) Err() string {
	if msg := m.lines.firstError(); msg != "" {
		return msg
	}
	if m.err != nil {
		return m.err.Error()
	}
	return ""
}

//go:build linux

package main

// Kamera virtual di Linux. Modul kernel v4l2loopback (sudah ikut di Ubuntu,
// diaktifkan sekali oleh linux/siapkan-kamera.sh) membuat /dev/videoN yang bagi
// aplikasi tampak seperti kamera biasa. GStreamer menerima gambar dari HP,
// memperbesar dan mempertajamnya di kartu grafis, lalu mengisinya ke sana. Selama
// tidak ada gambar dari HP, isinya gambar tunggu, jadi aplikasi yang sedang
// memakainya tidak kehilangan kameranya.
//
// Kamera virtual ini hanya bisa dibaca satu aplikasi dalam satu waktu. Karena itu
// jendela Kamera HP di aplikasi kcgdesk (untuk Share Screen) mendapat gambarnya
// lewat socket sendiri; kalau tidak, jendela yang terbuka menghalangi Zoom.

import (
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/unix"
)

var (
	//go:embed camera.vert
	cameraVertex string
	//go:embed camera.frag
	cameraFragment string
)

// Ukuran kamera virtual. Tetap, apa pun yang dikirim HP: aplikasi seperti Zoom
// tidak bisa mengikuti ukuran yang berubah-ubah.
const cameraW, cameraH = 1920, 1080

// cameraFormat: format gambar kamera virtual. BT.601, karena begitulah webcam
// biasa: Chrome membaca YUY2 sebagai BT.601 apa pun keterangannya.
const cameraFormat = "format=YUY2,colorimetry=(string)bt601"

type v4l2Camera struct {
	once   sync.Once
	gl     bool // kartu grafis bisa dipakai untuk memperbesar gambar
	window bool // GStreamer-nya bisa mengirim gambar ke jendela Kamera HP
	av1    func() bool
}

func newCameraBackend() cameraBackend {
	v := &v4l2Camera{av1: sync.OnceValue(func() bool {
		for _, e := range []string{"rtpgstdepay", "av1dec"} {
			if exec.Command("gst-inspect-1.0", "--exists", e).Run() != nil {
				log.Printf("kamera: elemen GStreamer %s tidak ada; HP mengirim VP9, yang lebih boros kuota", e)
				return false
			}
		}
		return true
	})}
	go v.av1() // diperiksa sekarang, supaya HP pertama tidak menunggu
	return v
}

func (v *v4l2Camera) AV1() bool { return v.av1() }

// findCamera: perangkat kamera virtual kcgdesk; "" = belum disiapkan.
func findCamera() string {
	names, _ := filepath.Glob("/sys/class/video4linux/*/name")
	for _, f := range names {
		if b, err := os.ReadFile(f); err == nil && strings.TrimSpace(string(b)) == cameraLabel {
			return "/dev/" + filepath.Base(filepath.Dir(f))
		}
	}
	return ""
}

func (v *v4l2Camera) State() (bool, string) {
	dev := findCamera()
	switch {
	case dev != "" && unix.Access(dev, unix.W_OK) == nil:
		return true, ""
	case dev != "":
		return false, "Kamera virtual di laptop tidak boleh dipakai akun ini."
	case exec.Command("modinfo", "-n", "v4l2loopback").Run() != nil:
		return false, "Ubuntu di laptop ini belum menyertakan kamera virtual (modul v4l2loopback)."
	}
	return false, "Kamera HP belum disiapkan di laptop. Di laptop, buka aplikasi kcgdesk lalu klik Siapkan… di baris Kamera HP."
}

func (v *v4l2Camera) Start(mime string, onUse func(used bool, app string)) (micSink, error) {
	dev := findCamera()
	if dev == "" {
		return nil, errors.New("kamera virtual tidak ditemukan")
	}
	v.once.Do(v.probe)
	dir := ""
	if v.window {
		dir = cameraSocketDir()
	}
	// drop-allocation: v4l2sink dan v4l2loopback tidak cocok soal pembagian memori.
	p, socket, err := startCamera(mime, v.gl, dir, "identity", "drop-allocation=true", "!", "v4l2sink", "device="+dev, "sync=false")
	if err != nil {
		return nil, err
	}
	go watchCamera(dev, socket, p.cmd.Process.Pid, p.Done(), onUse)
	if strings.EqualFold(mime, webrtc.MimeTypeAV1) {
		return &av1Sink{micSink: p}, nil
	}
	return p, nil
}

// cameraSocketDir: folder untuk socket jendela Kamera HP, hanya bisa dibuka akun
// ini; "" = tidak ada. Socket yang tertinggal (kcgdesk dimatikan paksa) dibuang.
func cameraSocketDir() string {
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		return ""
	}
	dir := filepath.Join(rt, "kcgdesk")
	if os.MkdirAll(dir, 0o700) != nil {
		return ""
	}
	old, _ := filepath.Glob(filepath.Join(dir, "kamera-*.sock"))
	for _, f := range old {
		if listening, _ := unixSocket(f); !listening {
			os.Remove(f)
		}
	}
	return dir
}

// unixSocket: apakah ada yang melayani socket di path, dan ada yang tersambung.
func unixSocket(path string) (listening, connected bool) {
	b, _ := os.ReadFile("/proc/net/unix")
	for _, line := range strings.Split(string(b), "\n") {
		// Num RefCount Protocol Flags Type St Inode Path
		if f := strings.Fields(line); len(f) == 8 && f[7] == path {
			listening = listening || f[5] == "01"
			connected = connected || f[5] == "03"
		}
	}
	return listening, connected
}

// probe memeriksa sekali apa yang bisa dipakai. Tanpa kartu grafis, gambar
// diperbesar prosesor, tanpa penajam.
func (v *v4l2Camera) probe() {
	v.window = exec.Command("gst-inspect-1.0", "--exists", "unixfdsink").Run() == nil
	args := append([]string{"-q", "videotestsrc", "num-buffers=2", "!", "video/x-raw,width=64,height=36", "!"}, cameraScaler(true)...)
	cmd := exec.Command("gst-launch-1.0", append(args, "!", "fakesink")...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	t := time.AfterFunc(6*time.Second, func() { _ = cmd.Process.Kill() })
	defer t.Stop()
	if v.gl = cmd.Run() == nil; !v.gl {
		log.Println("kamera: kartu grafis tidak bisa dipakai; gambar diperbesar prosesor, tanpa penajam")
	}
}

// cameraScaler: gambar ukuran berapa pun -> cameraW x cameraH, rasio dijaga.
// Hasilnya langsung YUY2, format kamera virtualnya: mengubah format setiap
// gambar sesudahnya, 30 kali per detik, adalah bagian yang paling berat.
func cameraScaler(gl bool) []string {
	if !gl {
		return []string{"videoscale", "method=lanczos", "add-borders=true",
			"!", fmt.Sprintf("video/x-raw,width=%d,height=%d,pixel-aspect-ratio=1/1", cameraW, cameraH),
			"!", "videoconvert", "!", "video/x-raw," + cameraFormat}
	}
	return []string{"videoconvert", "!", "glupload", "!", "glcolorconvert",
		"!", "glshader", `vertex="` + cameraVertex + `"`, `fragment="` + cameraFragment + `"`,
		"!", fmt.Sprintf("video/x-raw(memory:GLMemory),width=%d,height=%d", cameraW, cameraH),
		"!", "glcolorconvert", "!", "video/x-raw(memory:GLMemory)," + cameraFormat, "!", "gldownload"}
}

// cameraDecoders: pembuka untuk tiap format yang bisa dikirim browser. Jangan ada
// av1parse atau h264parse di sini. Setelah jaringan HP tersendat, dua gambar bisa
// mendapat waktu yang sama; keduanya lalu mengosongkan waktu gambar yang kedua, dan
// satu gambar tanpa waktu menghentikan seluruh kamera (TestCameraStall).
var cameraDecoders = map[string][]string{
	strings.ToLower(webrtc.MimeTypeAV1): {"rtpgstdepay", "!", "av1dec"}, // dibungkus ulang av1Sink
	strings.ToLower(webrtc.MimeTypeVP9): {"rtpvp9depay", "!", "vp9dec"},
	strings.ToLower(webrtc.MimeTypeVP8): {"rtpvp8depay", "!", "vp8dec"},
	strings.ToLower(webrtc.MimeTypeH264): {"rtph264depay", "!", "video/x-h264,stream-format=byte-stream,alignment=au",
		"!", "capssetter", "caps=video/x-h264,profile=(string)constrained-baseline", "!", "openh264dec"}, // openh264dec menolak tanpa profile, lalu membacanya sendiri
}

// cameraCaps: keterangan paket yang masuk ke pipeline.
func cameraCaps(mime string) string {
	media, name, more := "video", strings.ToUpper(strings.TrimPrefix(mime, "video/")), ""
	if strings.EqualFold(mime, webrtc.MimeTypeAV1) {
		media, name = "application", "X-GST"
		inner := base64.StdEncoding.EncodeToString([]byte("video/x-av1,stream-format=(string)obu-stream,alignment=(string)tu"))
		more = `,capsversion=(string)0,caps=(string)"` + inner + `"`
	}
	return fmt.Sprintf("caps=application/x-rtp,media=%s,clock-rate=90000,encoding-name=%s,payload=%d%s", media, name, cameraPayloadType, more)
}

// cameraArgs: paket RTP di 127.0.0.1:port -> sink, 30 gambar per detik, dan ke
// socket untuk jendela Kamera HP ("" = tidak ada).
func cameraArgs(port int, mime string, gl bool, socket string, sink ...string) ([]string, error) {
	mime = strings.ToLower(mime)
	dec := cameraDecoders[mime]
	if dec == nil {
		return nil, fmt.Errorf("format kamera %s belum didukung", mime)
	}
	frame := fmt.Sprintf("width=%d,height=%d", cameraW, cameraH)
	args := []string{"-q",
		// max-last-buffer-repeat: gambar terakhir ditahan 6 detik (HP yang dijeda
		// mengirim satu gambar tiap beberapa detik), lalu diganti gambar tunggu.
		"compositor", "name=mix", "background=black", "ignore-inactive-pads=true",
		"sink_0::zorder=1", "sink_1::zorder=2", "sink_1::max-last-buffer-repeat=6000000000",
		"!", "video/x-raw," + cameraFormat + "," + frame + ",framerate=30/1",
		// clocksync: jarak antar-gambar dibuat rata. Tanpa ini gambarnya keluar
		// berpasangan, dan Chrome membuang yang kedua.
		"!", "clocksync", "!"}
	// Masing-masing penerima punya antrean yang boleh membuang gambar, supaya yang
	// macet tidak menahan yang lain.
	queue := []string{"queue", "leaky=downstream", "max-size-buffers=3", "max-size-bytes=0", "max-size-time=0", "!"}
	if socket != "" {
		args = append(append(append(args, "tee", "name=out"), "out.", "!"), queue...)
		args = append(args, "unixfdsink", "socket-path="+socket, "sync=false", "async=false", "out.", "!")
	}
	args = append(append(args, queue...), sink...)
	args = append(args,
		// Satu gambar tunggu yang diulang. Kalau dibuat terus-menerus (mis. 5 kali
		// per detik), kamera HP ikut tertahan menunggunya dan geraknya patah-patah.
		"videotestsrc", "num-buffers=1", "pattern=solid-color", "foreground-color=0xff15171a",
		"!", "video/x-raw,"+frame,
		"!", "textoverlay", `text="Kamera HP: menunggu gambar dari HP"`, "valignment=center", "halignment=center", `font-desc="Sans 18"`,
		"!", "videoconvert", "!", "video/x-raw,"+cameraFormat, "!", "imagefreeze", "!", "mix.sink_0",
		"udpsrc", "address=127.0.0.1", fmt.Sprintf("port=%d", port), cameraCaps(mime),
		"!", "rtpjitterbuffer", "latency=100", "!")
	args = append(args, dec...)
	// Browser mengirim warna BT.601 tanpa menandainya; tanpa ini warnanya bergeser.
	args = append(args, "!", "capssetter", "caps=video/x-raw,colorimetry=(string)bt601", "!")
	args = append(args, cameraScaler(gl)...)
	return append(args, "!", "mix.sink_1"), nil
}

// startCamera: socketDir = folder socket untuk jendela Kamera HP; "" = tidak ada.
func startCamera(mime string, gl bool, socketDir string, sink ...string) (p *procMic, socket string, err error) {
	p, err = startGstUDP("kamera: ", func(port int) ([]string, error) {
		if socketDir != "" { // nama yang berbeda tiap kali: proses lama bisa belum selesai menutup miliknya
			socket = filepath.Join(socketDir, fmt.Sprintf("kamera-%d.sock", port))
			os.Remove(socket)
		}
		return cameraArgs(port, mime, gl, socket, sink...)
	}, func() {
		if socket != "" {
			os.Remove(socket)
		}
	})
	return p, socket, err
}

// startGstUDP menjalankan gst-launch yang menerima paket RTP di 127.0.0.1:port.
// cleanup (boleh nil) dipanggil setelah prosesnya berakhir.
func startGstUDP(prefix string, args func(port int) ([]string, error), cleanup func()) (*procMic, error) {
	// Port bebas di 127.0.0.1 untuk udpsrc.
	probe, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	defer probe.Close()
	port := probe.LocalAddr().(*net.UDPAddr).Port
	argv, err := args(port)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	// Sebagian kesalahan GStreamer hanya ada di catatan rincinya.
	lines := &logLines{prefix: prefix, hold: true}
	cmd := exec.Command("gst-launch-1.0", argv...)
	cmd.Env = append(os.Environ(), "GST_DEBUG=2", "GST_DEBUG_NO_COLOR=1")
	cmd.Stdout = lines
	cmd.Stderr = lines
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	probe.Close() // selambat mungkin, supaya portnya tidak keburu dipakai yang lain
	if err := cmd.Start(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("gst-launch-1.0: %w", err)
	}
	return newProcMic(cmd, conn, port, lines, cleanup), nil
}

// ---------- siapa yang memakai kamera ----------

// Kabar dari v4l2loopback: ada (count=1) atau tidak ada (0) aplikasi yang sedang
// mengambil gambar. Nilainya dari v4l2loopback.h; struct-nya dari videodev2.h.
const (
	vidiocDqevent        = 0x80885659
	vidiocSubscribeEvent = 0x4020565a
	eventClientUsage     = 0x10e00001
	eventSendInitial     = 1
)

// cameraIdle: kamera baru dianggap tidak dipakai setelah selama ini, karena
// aplikasi sering menutup lalu membukanya lagi saat berganti pengaturan.
const cameraIdle = 2 * time.Second

func ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), req, uintptr(arg)); e != 0 {
		return e
	}
	return nil
}

func subscribeUsage(dev string) (int, error) {
	fd, err := unix.Open(dev, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	sub := [8]uint32{eventClientUsage, 0, eventSendInitial} // struct v4l2_event_subscription
	if err := ioctl(fd, vidiocSubscribeEvent, unsafe.Pointer(&sub)); err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

// readUsage membaca kabar yang sudah menunggu; ok=false kalau tidak ada.
func readUsage(fd int) (used, ok bool) {
	for {
		var ev [136]byte // struct v4l2_event: type di 0, isi di 8
		if ioctl(fd, vidiocDqevent, unsafe.Pointer(&ev)) != nil {
			return used, ok
		}
		if binary.NativeEndian.Uint32(ev[:]) == eventClientUsage {
			used, ok = binary.NativeEndian.Uint32(ev[8:]) > 0, true
		}
	}
}

// watchCamera memberi tahu setiap ada yang mulai atau berhenti memakai kamera:
// aplikasi lewat dev, atau jendela Kamera HP lewat socket. Berjalan sampai done.
// feeder: proses kita sendiri yang mengisinya.
func watchCamera(dev, socket string, feeder int, done <-chan struct{}, onUse func(used bool, app string)) {
	fd, err := subscribeUsage(dev)
	if err != nil {
		log.Printf("kamera: modulnya tidak memberi kabar pemakaian (%v); diperiksa berkala", err)
	} else {
		defer unix.Close(fd)
	}
	var using bool      // ada aplikasi yang memakai dev menurut pemeriksaan terakhir
	var since time.Time // sejak kapan tidak dipakai
	var told bool       // yang terakhir dikabarkan
	var app string
	var named time.Time // kapan nama aplikasinya terakhir diperiksa
	for {
		select {
		case <-done:
			return
		default:
		}
		if fd >= 0 {
			_, _ = unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLPRI}}, 500)
			if used, ok := readUsage(fd); ok {
				using = used
			}
		} else {
			time.Sleep(time.Second)
			using = len(cameraUsers(dev, feeder)) > 0
		}
		window := false
		if socket != "" {
			_, window = unixSocket(socket)
		}
		switch {
		case using || window:
			since = time.Time{}
			// Aplikasinya bisa berganti tanpa kabar (mis. Zoom dibuka selagi jendela
			// Kamera HP terbuka), dan namanya bisa baru diketahui sesaat kemudian.
			if !told || time.Since(named) > 2*time.Second {
				name := cameraWindow
				if using {
					name = appName(cameraUsers(dev, feeder))
				}
				named = time.Now()
				if !told || name != app {
					told, app = true, name
					onUse(true, app)
				}
			}
		case told && since.IsZero():
			since = time.Now()
		case told && time.Since(since) >= cameraIdle:
			told, app = false, ""
			onUse(false, "")
		}
	}
}

// cameraUsers: PID proses milik user ini yang sedang mengambil gambar dari dev.
// Yang hanya membuka perangkatnya (mis. untuk menampilkan daftar kamera) tidak
// dihitung: yang mengambil gambar memetakan memorinya.
func cameraUsers(dev string, feeder int) []int {
	procs, _ := filepath.Glob("/proc/[0-9]*")
	var users []int
	for _, dir := range procs {
		pid, _ := strconv.Atoi(filepath.Base(dir))
		if pid == feeder || pid == os.Getpid() || !hasOpen(dir, dev) {
			continue
		}
		if maps, err := os.ReadFile(dir + "/maps"); err == nil && strings.Contains(string(maps), dev+"\n") {
			users = append(users, pid)
		}
	}
	return users
}

func hasOpen(dir, dev string) bool {
	fds, err := os.ReadDir(dir + "/fd") // gagal untuk proses milik user lain
	if err != nil {
		return false
	}
	for _, fd := range fds {
		if to, err := os.Readlink(dir + "/fd/" + fd.Name()); err == nil && to == dev {
			return true
		}
	}
	return false
}

// appName: nama aplikasi untuk ditampilkan di HP; "" = tidak dikenal.
func appName(pids []int) string {
	names := map[string]string{"zoom": "Zoom", "discord": "Discord", "chrome": "Chrome", "firefox": "Firefox",
		"obs": "OBS", "teams": "Teams", "snapshot": "Kamera"}
	for _, pid := range pids {
		comm, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
		if n := names[strings.ToLower(strings.TrimSpace(string(comm)))]; n != "" {
			return n
		}
	}
	return ""
}

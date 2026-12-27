//go:build linux

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/unix"
)

func TestGstPipelineBitrate(t *testing.T) {
	cases := []struct{ encoder, want, not string }{
		{"va", "rate-control=vbr bitrate=6400 target-percentage=80 min-qp=20", "cbr"},
		{"va-cbr", "rate-control=cbr bitrate=8000", "vbr"},
		{"openh264", "bitrate=8000000", "vah264enc"},
	}
	for _, c := range cases {
		got, err := gstPipeline(c.encoder, 42, encodeParams{Kbps: 8000, FPS: 30})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, c.want) || strings.Contains(got, c.not) || !strings.Contains(got, "path=42") {
			t.Errorf("%s: %s", c.encoder, got)
		}
	}
	if _, err := gstPipeline("x265", 0, encodeParams{Kbps: 1, FPS: 30}); err == nil {
		t.Error("encoder tidak dikenal seharusnya ditolak")
	}
}

// Encoder sungguhan: layar yang diam tidak mengulang gambar utuh, dan yang
// diminta langsung datang.
func TestKeyFrameOnRequest(t *testing.T) {
	needGst(t, "rtpsession", "rtpstreamdepay", "rtph264pay", "h264parse")
	for _, c := range []struct{ encoder, element string }{{"va", "vah264enc"}, {"openh264", "openh264enc"}} {
		t.Run(c.encoder, func(t *testing.T) {
			t.Parallel()
			needGst(t, c.element)
			desc, err := gstPipeline(c.encoder, 0, encodeParams{Kbps: 1500, FPS: 15, OutW: 640, OutH: 360, MinQP: 28})
			if err != nil {
				t.Fatal(err)
			}
			_, rest, _ := strings.Cut(desc, "! videorate")
			g, err := startGst("videotestsrc is-live=true pattern=smpte75 ! video/x-raw,width=1280,height=720,framerate=30/1 ! videorate"+rest, nil, c.encoder)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { g.Kill(); _ = g.Wait(true) }()
			var keys []time.Time
			var k keyPacer
			start, asked := time.Now(), time.Time{}
			for time.Since(start) < 5*time.Second {
				b, err := g.Next()
				if err != nil {
					t.Fatal(err)
				}
				var p rtp.Packet
				if err := p.Unmarshal(b); err != nil || p.SSRC != screenSSRC {
					t.Fatalf("paket %v, SSRC %x", err, p.SSRC)
				}
				if was := k.last; k.step(&p, time.Now(), false) {
					t.Fatal("layar diam: gambar utuh diminta padahal tidak perlu")
				} else if k.last != was {
					keys = append(keys, k.last)
				}
				if asked.IsZero() && len(keys) > 0 && time.Since(keys[0]) > 3*time.Second {
					asked = time.Now()
					g.KeyFrame()
				}
			}
			if len(keys) != 2 || keys[1].Before(asked) || keys[1].Sub(asked) > time.Second {
				t.Fatalf("gambar utuh di %v, diminta di %v", keys, asked)
			}
		})
	}
}

func TestServiceUnit(t *testing.T) {
	cases := map[string]string{
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/kcgdesk.service\n":                          "kcgdesk.service",
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-org.gnome.Terminal.slice/vte-1.scope\n": "",
		"0::/user.slice/user-1000.slice/session-3.scope":                                                        "",
		"": "",
	}
	for in, want := range cases {
		if got := serviceUnit(in); got != want {
			t.Errorf("serviceUnit(%q) = %q, mau %q", in, got, want)
		}
	}
}

func TestUPowerBattery(t *testing.T) {
	v := dbus.MakeVariant
	dev := func(state uint32, left int64) map[string]dbus.Variant {
		return map[string]dbus.Variant{"Type": v(uint32(2)), "IsPresent": v(true), "Percentage": v(76.6),
			"State": v(state), "TimeToEmpty": v(left)}
	}
	desktop := dev(0, 0)
	desktop["Type"], desktop["IsPresent"] = v(uint32(0)), v(false)
	for name, c := range map[string]struct {
		dev  map[string]dbus.Variant
		on   bool
		want batteryInfo
		ok   bool
	}{
		"dipakai tanpa charger":         {dev(2, 7800), true, batteryInfo{Pct: 77, Minutes: 130}, true},
		"diisi":                         {dev(1, 0), false, batteryInfo{Pct: 77, Plugged: true, Charging: true}, true},
		"dicolok tapi tidak diisi lagi": {dev(5, 0), false, batteryInfo{Pct: 77, Plugged: true}, true},
		"PC tanpa baterai":              {desktop, false, batteryInfo{}, false},
		"UPower tidak lengkap":          {map[string]dbus.Variant{}, false, batteryInfo{}, false},
	} {
		if got, ok := upowerBattery(c.dev, v(c.on)); got != c.want || ok != c.ok {
			t.Errorf("%s: %+v %v", name, got, ok)
		}
	}
}

// Nama aplikasi yang ditampilkan di HP.
func TestAppName(t *testing.T) {
	run := func(name string) int {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nread x\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(path)
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { in.Close(); _ = cmd.Wait() })
		return cmd.Process.Pid
	}
	zoom, other := run("zoom"), run("entah")
	for _, c := range []struct {
		pids []int
		want string
	}{{nil, ""}, {[]int{other}, ""}, {[]int{other, zoom}, "Zoom"}} {
		if got := appName(c.pids); got != c.want {
			t.Errorf("appName(%v) = %q, mau %q", c.pids, got, c.want)
		}
	}
}

// Jendela Kamera HP dianggap memakai kamera selama tersambung ke socket-nya.
func TestCameraSocket(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	dir := cameraSocketDir()
	path := filepath.Join(dir, "kamera-1.sock")
	state := func() [2]bool { l, c := unixSocket(path); return [2]bool{l, c} }
	if got := state(); got != [2]bool{} {
		t.Fatalf("belum ada socket: %v", got)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if got := state(); got != [2]bool{true, false} {
		t.Fatalf("belum ada yang tersambung: %v", got)
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if got := state(); got != [2]bool{true, true} {
		t.Fatalf("jendela tersambung: %v", got)
	}
	conn.Close()
	peer.Close()
	if got := state(); got != [2]bool{true, false} {
		t.Fatalf("jendela ditutup: %v", got)
	}
	cameraSocketDir() // masih dilayani: tidak dibuang
	if _, err := os.Stat(path); err != nil {
		t.Error("socket yang masih dipakai ikut dibuang")
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	cameraSocketDir()
	if _, err := os.Stat(path); err == nil {
		t.Error("socket yang tertinggal tidak dibuang")
	}
}

func needGst(t *testing.T, elements ...string) {
	t.Helper()
	for _, e := range elements {
		if exec.Command("gst-inspect-1.0", "--exists", e).Run() != nil {
			t.Skipf("elemen GStreamer %s tidak ada", e)
		}
	}
}

// sendAV1 mengirim contoh AV1 berulang-ulang, 15 gambar per detik, dengan
// sebagian paket hilang atau tertukar seperti di data seluler.
func sendAV1(t *testing.T, p *procMic) {
	t.Helper()
	units := av1Sample(t)
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		sink := &av1Sink{micSink: p}
		var seq uint16
		for n := uint32(0); ; n++ {
			pkts := av1Packets(units[n%uint32(len(units)):][:1], 100)
			for i, pkt := range pkts {
				pkt.SequenceNumber, pkt.Timestamp = seq+uint16(i), 1000+n*6000
			}
			seq += uint16(len(pkts))
			if len(pkts) > 2 {
				pkts[0], pkts[1] = pkts[1], pkts[0]
			}
			for _, pkt := range pkts {
				if n%uint32(len(units)) > 3 && n%7 == 0 {
					continue // hilang
				}
				b, _ := pkt.Marshal()
				_ = sink.Write(b)
			}
			select {
			case <-stop:
				return
			case <-time.After(time.Second / 15):
			}
		}
	}()
}

// Gambar dari HP sampai di kamera virtual dengan ukuran penuh, tidak terbalik,
// dan warnanya benar; juga lewat socket untuk jendela Kamera HP.
func TestCameraPicture(t *testing.T) {
	needGst(t, "vp9enc", "rtpvp9pay", "rtpvp9depay", "vp9dec", "rtpgstdepay", "av1dec", "rawvideoparse", "compositor", "textoverlay",
		"unixfdsink", "unixfdsrc")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	var v v4l2Camera
	v.probe()
	// Gambar dari HP: 640x360, tiap seperempatnya satu warna.
	const w, h = 640, 360
	quarters := [4][3]byte{{200, 30, 30}, {30, 160, 40}, {40, 50, 200}, {210, 200, 40}}
	raw := make([]byte, 0, w*h*3)
	for y := range h {
		for x := range w {
			q := quarters[y/(h/2)*2+x/(w/2)]
			raw = append(raw, q[:]...)
		}
	}
	src := filepath.Join(t.TempDir(), "hp.rgb")
	if err := os.WriteFile(src, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	phone := []string{"multifilesrc", "location=" + src, "loop=true",
		"!", "rawvideoparse", "format=rgb", fmt.Sprintf("width=%d", w), fmt.Sprintf("height=%d", h), "framerate=15/1", "!", "videoconvert"}
	check := func(t *testing.T, name string, frame []byte) {
		for i, want := range quarters {
			x, y := cameraW/4+i%2*cameraW/2, cameraH/4+i/2*cameraH/2
			got := frame[(y*cameraW+x)*3:][:3]
			for c := range 3 {
				if d := int(got[c]) - int(want[c]); d < -14 || d > 14 {
					t.Errorf("%s, seperempat ke-%d: warna %v, seharusnya %v", name, i+1, got, want)
					break
				}
			}
		}
	}
	const size = cameraW * cameraH * 3
	rgb := []string{"videoconvert", "!", "video/x-raw,format=RGB", "!", "filesink"}
	for _, c := range []struct {
		mime string
		gl   bool
	}{{webrtc.MimeTypeVP9, true}, {webrtc.MimeTypeVP9, false}, {webrtc.MimeTypeAV1, true}} {
		gl := c.gl
		t.Run(fmt.Sprintf("%s gpu=%v", strings.TrimPrefix(c.mime, "video/"), gl), func(t *testing.T) {
			if gl && !v.gl {
				t.Skip("kartu grafis tidak bisa dipakai")
			}
			t.Parallel()
			dir := t.TempDir()
			out, window := filepath.Join(dir, "kamera.rgb"), filepath.Join(dir, "jendela.rgb")
			p, socket, err := startCamera(c.mime, gl, cameraSocketDir(), append(append([]string{"videorate", "!", "video/x-raw,framerate=2/1", "!"}, rgb...), "location="+out)...)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			if c.mime == webrtc.MimeTypeAV1 {
				sendAV1(t, p)
			} else {
				sendPhone(t, p, phone...)
			}
			time.Sleep(3 * time.Second)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			view := exec.CommandContext(ctx, "gst-launch-1.0", append(append([]string{"-q", "unixfdsrc", "socket-path=" + socket, "num-buffers=2", "!"}, rgb...), "location="+window)...)
			if msg, err := view.CombinedOutput(); err != nil {
				t.Errorf("jendela: %v %s", err, msg)
			}
			time.Sleep(700 * time.Millisecond)
			for name, file := range map[string]string{"kamera virtual": out, "jendela": window} {
				b, _ := os.ReadFile(file)
				if n := len(b) / size; n == 0 {
					t.Errorf("%s: tidak ada gambar utuh (%d byte)", name, len(b))
				} else {
					check(t, name, b[(n-1)*size:n*size])
				}
			}
		})
	}
}

// sendPhone mengirim gambar dari sumber GStreamer seperti HP, sampai tes selesai.
func sendPhone(t *testing.T, p *procMic, source ...string) {
	t.Helper()
	sendTo(t, p.dst.Port, webrtc.MimeTypeVP9, source...)
}

func sendTo(t *testing.T, port int, mime string, source ...string) {
	t.Helper()
	enc := map[string][]string{
		webrtc.MimeTypeVP9:  {"vp9enc", "deadline=1", "cpu-used=8", "lag-in-frames=0", "keyframe-max-dist=15", "!", "rtpvp9pay"},
		webrtc.MimeTypeH264: {"openh264enc", "gop-size=15", "!", "rtph264pay", "config-interval=-1"},
	}[mime]
	cmd := exec.Command("gst-launch-1.0", append(append(append([]string{"-q"}, source...),
		"!", "video/x-raw,format=I420,colorimetry=(string)bt601", "!"), append(enc, fmt.Sprintf("pt=%d", cameraPayloadType),
		"!", "udpsink", "host=127.0.0.1", fmt.Sprintf("port=%d", port), "sync=true")...)...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
}

// Jaringan seluler sering tertahan sesaat, lalu semuanya datang sekaligus. Kamera
// harus tetap hidup, dan gambarnya jalan lagi.
func TestCameraStall(t *testing.T) {
	needGst(t, "rtpgstdepay", "av1dec", "vp9enc", "rtpvp9pay", "rtpvp9depay", "vp9dec", "openh264enc", "rtph264pay", "rtph264depay", "openh264dec",
		"compositor", "textoverlay", "imagefreeze", "clocksync")
	const calm, stall, after = 1500 * time.Millisecond, 900 * time.Millisecond, 3 * time.Second
	for _, mime := range []string{webrtc.MimeTypeAV1, webrtc.MimeTypeVP9, webrtc.MimeTypeH264} {
		t.Run(strings.TrimPrefix(mime, "video/"), func(t *testing.T) {
			t.Parallel()
			const w, h = 32, 18
			out := filepath.Join(t.TempDir(), "kamera.rgb")
			p, _, err := startCamera(mime, false, "", "videoscale", "!", fmt.Sprintf("video/x-raw,width=%d,height=%d", w, h),
				"!", "videoconvert", "!", "video/x-raw,format=RGB", "!", "filesink", "location="+out, "buffer-mode=unbuffered", "sync=false")
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			var start time.Time
			var held [][]byte
			pass := func(b []byte, write func([]byte) error) {
				if start.IsZero() {
					start = time.Now()
				}
				held = append(held, bytes.Clone(b))
				if at := time.Since(start); at >= calm && at < calm+stall {
					return
				}
				for _, b := range held {
					_ = write(b)
				}
				held = nil
			}
			end := time.After(calm + stall + after)
			if mime == webrtc.MimeTypeAV1 {
				units, sink := av1Sample(t), &av1Sink{micSink: p}
				tick := time.NewTicker(time.Second / 30)
				defer tick.Stop()
				var seq uint16
				for n, run := 0, true; run; n++ {
					for _, pkt := range av1Packets(units[n%len(units):][:1], 1100) {
						seq++
						pkt.SequenceNumber, pkt.Timestamp = seq, uint32(n)*3000
						b, _ := pkt.Marshal()
						pass(b, sink.Write)
					}
					select {
					case <-tick.C:
					case <-p.Done():
						run = false
					case <-end:
						run = false
					}
				}
			} else {
				conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				sendTo(t, conn.LocalAddr().(*net.UDPAddr).Port, mime, "videotestsrc", "is-live=true", "pattern=solid-color", "foreground-color=0xffc83c1e",
					"!", "video/x-raw,width=640,height=360,framerate=30/1", "!", "videoconvert")
				go func() {
					buf := make([]byte, 65536)
					for {
						n, _, err := conn.ReadFromUDP(buf)
						if err != nil {
							return
						}
						pass(buf[:n], p.Write)
					}
				}()
				select {
				case <-p.Done():
				case <-end:
				}
			}
			select {
			case <-p.Done():
				t.Fatalf("kamera mati setelah jaringan tertahan %v: %s", stall, p.Err())
			default:
			}
			b, _ := os.ReadFile(out)
			const size = w * h * 3
			if len(b) < 60*size {
				t.Fatalf("hanya %d gambar yang keluar", len(b)/size)
			}
			last := b[(len(b)/size-1)*size:]
			if c := last[(3*w+5)*3:][:3]; int(c[0])-int(c[2]) < 60 { // kiri atas merah; gambar tunggunya abu-abu gelap
				t.Errorf("gambar dari HP tidak jalan lagi: warna %v", c)
			}
		})
	}
}

// Gambar keluar dengan jarak yang rata, juga kalau HP mengirim lebih jarang
// daripada kamera virtualnya. Kalau bergerombol, geraknya patah-patah.
func TestCameraPace(t *testing.T) {
	needGst(t, "vp9enc", "rtpvp9pay", "rtpvp9depay", "vp9dec", "compositor", "textoverlay", "imagefreeze", "clocksync")
	t.Parallel()
	fifo := filepath.Join(t.TempDir(), "gambar")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	p, _, err := startCamera("video/VP9", false, "", "videoscale", "method=nearest-neighbour", "!", "video/x-raw,width=16,height=16", "!",
		"filesink", "location="+fifo, "buffer-mode=unbuffered", "sync=false")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	sendPhone(t, p, "videotestsrc", "is-live=true", "pattern=ball", "!", "video/x-raw,width=640,height=360,framerate=15/1", "!", "videoconvert")
	f, err := os.Open(fifo)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	_ = f.SetReadDeadline(time.Now().Add(8 * time.Second))
	start, frame := time.Now(), make([]byte, 16*16*2)
	var last time.Time
	var n, close int
	for time.Since(start) < 4*time.Second {
		if _, err := io.ReadFull(f, frame); err != nil {
			t.Fatalf("setelah %d gambar: %v", n, err)
		}
		if now := time.Now(); time.Since(start) > 1500*time.Millisecond { // sesudah gambar HP pertama
			if n++; !last.IsZero() && now.Sub(last) < 10*time.Millisecond {
				close++
			}
			last = now
		}
	}
	if n < 65 || n > 85 {
		t.Errorf("%d gambar dalam 2,5 detik, seharusnya sekitar 75", n)
	}
	if close > n/10 {
		t.Errorf("%d dari %d gambar keluar bergerombol", close, n)
	}
}

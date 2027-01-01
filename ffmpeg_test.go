package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func x264Encoder() ffmpegEncoder {
	return ffmpegEncoders[slices.IndexFunc(ffmpegEncoders, func(e ffmpegEncoder) bool { return e.Name == "x264" })]
}

func TestFFmpegArgs(t *testing.T) {
	args := strings.Join(ffmpegArgs(ddagrabInput(encodeParams{FPS: 30}), x264Encoder(),
		encodeParams{Kbps: 4000, FPS: 30, OutW: 1280, OutH: 720}, 5004), " ")
	for _, want := range []string{
		"-f lavfi -i ddagrab=output_idx=0:framerate=30:draw_mouse=1,hwdownload,format=bgra",
		"-vf scale=1280:720:flags=bilinear,format=yuv420p",
		"-c:v libx264", "-profile:v baseline", "-bf 0", "-g 60", "-b:v 4000k", "-qmin 20",
		"-payload_type 96", "rtp://127.0.0.1:5004?pkt_size=1200&rtcpport=5004",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("argumen ffmpeg tidak memuat %q:\n%s", want, args)
		}
	}
	if gdi := strings.Join(gdigrabInput(encodeParams{FPS: 15}, 1920, 1080), " "); gdi !=
		"-f gdigrab -framerate 15 -draw_mouse 1 -offset_x 0 -offset_y 0 -video_size 1920x1080 -i desktop" {
		t.Errorf("gdigrab: %s", gdi)
	}
}

func needFFmpeg(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg tidak terpasang")
	}
	out, _ := exec.Command(path, "-hide_banner", "-encoders").Output()
	if !strings.Contains(string(out), " libx264 ") {
		t.Skip("ffmpeg tanpa libx264")
	}
	return path
}

func runFFmpeg(path string) func([]string) ([]byte, error) {
	return func(args []string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, path, args...).CombinedOutput()
	}
}

func TestProbeFFmpegEncoders(t *testing.T) {
	path := needFFmpeg(t)
	ok, notes := probeFFmpegEncoders(runFFmpeg(path), "auto")
	var names []string
	for _, e := range ok {
		names = append(names, e.Name)
	}
	t.Logf("bisa dipakai: %v; catatan: %v", names, notes)
	if !slices.Contains(names, "x264") {
		t.Fatalf("x264 seharusnya lolos uji (%v)", notes)
	}
	if only, _ := probeFFmpegEncoders(runFFmpeg(path), "x264"); len(only) != 1 || only[0].Name != "x264" {
		t.Fatalf("pilihan -encoder x264 tidak dihormati: %v", only)
	}
}

// testSource: ffmpeg dengan video uji (pengganti ddagrab) untuk test di Linux.
type testSource struct {
	path string
	mu   sync.Mutex
	runs int
}

func (s *testSource) Start(p encodeParams) (rtpStream, error) {
	conn, port, err := listenRTP()
	if err != nil {
		return nil, err
	}
	w, h := p.OutW, p.OutH
	if w == 0 {
		w, h = 640, 360
	}
	input := []string{"-re", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=%d", w, h, p.FPS)}
	cmd := exec.Command(s.path, ffmpegArgs(input, x264Encoder(), p, port)...)
	s.mu.Lock()
	s.runs++
	s.mu.Unlock()
	return startUDPRTP(cmd, conn, "ffmpeg testsrc2", nil, nil)
}

// h264Types mengumpulkan jenis NAL H.264 di satu paket RTP (single, STAP-A, FU-A).
func h264Types(payload []byte) []byte {
	if len(payload) == 0 {
		return nil
	}
	switch typ := payload[0] & 0x1f; typ {
	case 24: // STAP-A
		var out []byte
		for b := payload[1:]; len(b) > 2; {
			n := int(b[0])<<8 | int(b[1])
			if n == 0 || len(b) < 2+n {
				break
			}
			out = append(out, b[2]&0x1f)
			b = b[2+n:]
		}
		return out
	case 28: // FU-A: jenis asli di header FU, hanya hitung fragmen pertama
		if len(payload) > 1 && payload[1]&0x80 != 0 {
			return []byte{payload[1] & 0x1f}
		}
		return nil
	default:
		return []byte{typ}
	}
}

func TestFFmpegRTPOutput(t *testing.T) {
	path := needFFmpeg(t)
	src := &testSource{path: path}
	proc, err := src.Start(encodeParams{Kbps: 2000, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[byte]bool{}
	markers, packets := 0, 0
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !(seen[5] && seen[7] && seen[8] && markers > 3) {
		buf, err := proc.Next()
		if err != nil {
			t.Fatalf("baca RTP: %v", err)
		}
		var pkt rtp.Packet
		if err := pkt.Unmarshal(buf); err != nil {
			t.Fatalf("paket bukan RTP: %v", err)
		}
		if pkt.PayloadType != rtpPayloadType {
			t.Fatalf("payload type %d, seharusnya %d", pkt.PayloadType, rtpPayloadType)
		}
		if len(buf) > 1200 {
			t.Fatalf("paket %d byte, melebihi 1200", len(buf))
		}
		packets++
		if pkt.Marker {
			markers++
		}
		for _, typ := range h264Types(pkt.Payload) {
			seen[typ] = true
		}
	}
	proc.Kill()
	_ = proc.Wait(true)
	if !seen[7] || !seen[8] || !seen[5] {
		t.Fatalf("SPS/PPS/IDR tidak lengkap dalam %d paket: %v", packets, seen)
	}
	t.Logf("%d paket, %d frame, jenis NAL %v", packets, markers, seen)
}

// fakeDesk: desktop palsu untuk test (input diabaikan).
type fakeDesk struct {
	mu           sync.Mutex
	open         bool
	opens, close int
}

func (f *fakeDesk) Open(time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.open {
		f.open, f.opens = true, f.opens+1
	}
	return nil
}
func (f *fakeDesk) CloseSession() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open {
		f.open, f.close = false, f.close+1
	}
}
func (f *fakeDesk) isOpen() bool                             { f.mu.Lock(); defer f.mu.Unlock(); return f.open }
func (f *fakeDesk) CurrentStream() Stream                    { return Stream{Width: 640, Height: 360} }
func (f *fakeDesk) PointerMotion(nx, ny float64) error       { return nil }
func (f *fakeDesk) PointerButton(int32, bool) error          { return nil }
func (f *fakeDesk) PointerAxis(float64, float64, bool) error { return nil }
func (f *fakeDesk) PointerAxisDiscrete(uint32, int32) error  { return nil }
func (f *fakeDesk) KeyboardKeycode(int32, bool) error        { return nil }
func (f *fakeDesk) TypeRune(rune) error                      { return nil }

func loopbackAPI() *webrtc.API {
	api, _, err := newWebRTCAPI(false, func(se *webrtc.SettingEngine) {
		se.SetIncludeLoopbackCandidate(true)
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
		se.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	})
	if err != nil {
		panic(err)
	}
	return api
}

// Ujung ke ujung: klien WebRTC (seperti browser) tersambung ke server
// kcgdesk yang encodernya ffmpeg, menerima keyframe H.264, lalu pergi;
// berbagi layar harus ikut ditutup.
func TestEndToEndFFmpegViewer(t *testing.T) {
	path := needFFmpeg(t)
	desk := &fakeDesk{}
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}, "video", "kcgdesk")
	if err != nil {
		t.Fatal(err)
	}
	src := &testSource{path: path}
	capt, _ := NewCapturer(desk, track, src, 2000, 30)
	access, _ := newAuth("rahasia", "")
	connected := make(chan string, 1)
	s := &server{auth: access, desk: desk, track: track, capt: capt, api: loopbackAPI(),
		peers: map[string]*webrtc.PeerConnection{}, logouts: map[string]bool{},
		share: &sharing{p: desk, grace: 200 * time.Millisecond}, onConnect: func(r string) { connected <- r }}
	defer capt.Stop()

	client, err := loopbackAPI().NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo,
		webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	dc, _ := client.CreateDataChannel("input", nil)
	sizeMsg := make(chan map[string]any, 1)
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		var v map[string]any
		if json.Unmarshal(m.Data, &v) == nil && v["t"] == "size" {
			sizeMsg <- v
		}
	})
	gotIDR := make(chan struct{})
	client.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		var once sync.Once
		for {
			pkt, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			if slices.Contains(h264Types(pkt.Payload), 5) {
				once.Do(func() { close(gotIDR) })
			}
		}
	})
	offer, _ := client.CreateOffer(nil)
	gathered := webrtc.GatheringCompletePromise(client)
	_ = client.SetLocalDescription(offer)
	<-gathered

	answer, id, err := s.newViewer(client.LocalDescription().SDP, nil, "127.0.0.1:5555", false)
	if err != nil {
		t.Fatalf("newViewer: %v", err)
	}
	if !desk.isOpen() {
		t.Fatal("berbagi layar seharusnya dibuka saat viewer datang")
	}
	if err := client.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gotIDR:
	case <-time.After(15 * time.Second):
		t.Fatal("tidak ada keyframe H.264 yang sampai ke klien dalam 15 detik")
	}
	select {
	case who := <-connected:
		if who != "127.0.0.1" {
			t.Errorf("onConnect: %q, seharusnya alamat IP saja", who)
		}
	case <-time.After(2 * time.Second):
		t.Error("onConnect tidak dipanggil")
	}
	select {
	case m := <-sizeMsg:
		if m["os"] == "" || m["w"] != float64(640) {
			t.Errorf("pesan size tidak lengkap: %v", m)
		}
	case <-time.After(2 * time.Second):
		t.Error("pesan size tidak diterima")
	}

	// Keluar (seperti tombol Keluar): sesi langsung ditutup, encoder berhenti.
	s.closeViewer(id, true)
	_ = client.Close()
	deadline := time.Now().Add(5 * time.Second)
	for desk.isOpen() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if desk.isOpen() {
		t.Fatal("berbagi layar masih terbuka setelah viewer keluar")
	}
	capt.mu.Lock()
	running := capt.proc != nil
	capt.mu.Unlock()
	if running {
		t.Fatal("encoder masih jalan setelah viewer terakhir pergi")
	}
}

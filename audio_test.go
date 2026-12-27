package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// fakeStream: proses palsu yang mengirim paket RTP (payload type pt) setiap
// interval sampai dimatikan; interval 0 = langsung mati tanpa paket.
type fakeStream struct {
	pt       uint8
	interval time.Duration
	killed   chan struct{}
	once     sync.Once
	seq      uint16
	ts       uint32
}

func newFakeStream(pt uint8, interval time.Duration) *fakeStream {
	return &fakeStream{pt: pt, interval: interval, killed: make(chan struct{}), seq: 40000, ts: 123456}
}

func (s *fakeStream) Next() ([]byte, error) {
	if s.interval == 0 {
		return nil, io.EOF
	}
	select {
	case <-s.killed:
		return nil, io.EOF
	case <-time.After(s.interval):
	}
	s.seq++
	s.ts += 960
	p := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: s.pt, SequenceNumber: s.seq, Timestamp: s.ts, SSRC: 1234},
		Payload: []byte{0xfc, 0xff, 0xfe}}
	return p.Marshal()
}

func (s *fakeStream) Kill()  { s.once.Do(func() { close(s.killed) }) }
func (s *fakeStream) Abort() { s.Kill() }

func (s *fakeStream) Wait(bool) error {
	if s.interval == 0 {
		return errors.New("proses mati")
	}
	return nil
}

func (s *fakeStream) Desc() string { return "palsu" }

func (s *fakeStream) isKilled() bool {
	select {
	case <-s.killed:
		return true
	default:
		return false
	}
}

type starterFunc func(encodeParams) (rtpStream, error)

func (f starterFunc) Start(p encodeParams) (rtpStream, error) { return f(p) }

// fakeAudio: backend suara palsu; proses penangkap mengirim paket Opus
// setiap 20 ms (atau langsung mati kalau failFast).
type fakeAudio struct {
	mu       sync.Mutex
	failFast bool
	streams  []*fakeStream
	lite     []bool // permintaan setiap StartCapture
	mics     []*fakeMic
}

func (f *fakeAudio) Caps() (bool, bool) { return true, true }

func (f *fakeAudio) StartCapture(lite bool) (rtpStream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lite = append(f.lite, lite)
	interval := 20 * time.Millisecond
	if f.failFast {
		interval = 0
	}
	s := newFakeStream(opusPayloadType, interval)
	f.streams = append(f.streams, s)
	return s, nil
}

func (f *fakeAudio) StartMic() (micSink, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := &fakeMic{done: make(chan struct{})}
	f.mics = append(f.mics, m)
	return m, nil
}

func (f *fakeAudio) starts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.streams)
}

func (f *fakeAudio) stream(i int) *fakeStream {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.streams[i]
}

func (f *fakeAudio) mic(i int) *fakeMic {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.mics) {
		return nil
	}
	return f.mics[i]
}

type fakeMic struct {
	mu   sync.Mutex
	pkts []*rtp.Packet
	done chan struct{}
	once sync.Once
	why  string // sebab berhenti sendiri
}

func (m *fakeMic) Write(b []byte) error {
	p := &rtp.Packet{}
	if err := p.Unmarshal(b); err != nil {
		return err
	}
	m.mu.Lock()
	m.pkts = append(m.pkts, p)
	m.mu.Unlock()
	return nil
}

func (m *fakeMic) Close()                { m.once.Do(func() { close(m.done) }) }
func (m *fakeMic) Done() <-chan struct{} { return m.done }

func (m *fakeMic) Err() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.why
}

// fail: prosesnya berhenti sendiri.
func (m *fakeMic) fail(why string) {
	m.mu.Lock()
	m.why = why
	m.mu.Unlock()
	m.Close()
}

func (m *fakeMic) packets() []*rtp.Packet {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*rtp.Packet(nil), m.pkts...)
}

func (m *fakeMic) closed() bool {
	select {
	case <-m.done:
		return true
	default:
		return false
	}
}

func opusTrack(t *testing.T, id, stream string) *webrtc.TrackLocalStaticRTP {
	t.Helper()
	tr, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus,
		ClockRate: 48000, Channels: 2}, id, stream)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// eventually menunggu cond benar (maks. 5 detik).
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("tidak terjadi: %s", what)
		}
	}
}

func TestAVRequest(t *testing.T) {
	cases := []struct {
		in       string
		kind     string
		on, isAV bool
	}{
		{`{"t":"audio","on":true}`, "audio", true, true},
		{`{"t":"mic","on":false}`, "mic", false, true},
		{`{"t":"mic"}`, "mic", false, true},
		{`{"t":"k","c":"KeyA","x":{"t":"mic"}}`, "", false, false}, // "t":"mic" di dalam pesan lain
		{`{"t":"q","p":"tajam"}`, "", false, false},
		{`{"t":"audio",`, "", false, false},
	}
	for _, c := range cases {
		kind, on, _, ok := avRequest([]byte(c.in))
		if kind != c.kind || on != c.on || ok != c.isAV {
			t.Errorf("avRequest(%s) = %q %v %v; mau %q %v %v", c.in, kind, on, ok, c.kind, c.on, c.isAV)
		}
	}
	if got := avReply("mic", false, "Mic dipakai HP lain"); got != `{"t":"mic","on":false,"err":"Mic dipakai HP lain"}` {
		t.Errorf("avReply = %s", got)
	}
	if got := avReply("audio", true, ""); got != `{"t":"audio","on":true}` {
		t.Errorf("avReply = %s", got)
	}
}

func TestMonoMic(t *testing.T) {
	in := "v=0\r\na=fmtp:111 minptime=10;useinbandfec=1;stereo=1\r\n" +
		"a=fmtp:102 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f\r\n" +
		"a=fmtp:63 stereo=1\r\na=rtpmap:111 opus/48000/2\r\n"
	want := "v=0\r\na=fmtp:111 minptime=10;useinbandfec=1\r\n" +
		"a=fmtp:102 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f\r\n" +
		"a=rtpmap:111 opus/48000/2\r\n"
	if got := monoMic(in); got != want {
		t.Errorf("monoMic:\n%q\nmau\n%q", got, want)
	}
}

func TestMicRouterRewritesAndSwitches(t *testing.T) {
	b := &fakeAudio{}
	m := newMicRouter(b)
	defer m.Stop()
	pkt := func(ssrc uint32, seq uint16, ts uint32) *rtp.Packet {
		p := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 109, SequenceNumber: seq, Timestamp: ts, SSRC: ssrc},
			Payload: []byte{1, 2, 3}}
		_ = p.SetExtension(1, []byte{0x30})
		return p
	}

	m.Write("a", pkt(111, 1, 1)) // Mic belum nyala: diabaikan
	if b.mic(0) != nil {
		t.Fatal("mic virtual dibuat sebelum Mic dinyalakan")
	}
	if prev, err := m.Set("a", true); err != nil || prev != "" {
		t.Fatalf("Set a: %q %v", prev, err)
	}
	m.Write("a", pkt(111, 500, 10000))
	pad := pkt(111, 501, 10000)
	pad.Payload = nil // padding Chrome: tanpa suara, harus dibuang
	m.Write("a", pad)
	m.Write("a", pkt(111, 502, 10960))
	m.Write("b", pkt(222, 9, 9)) // bukan viewer yang didengar
	if prev, _ := m.Set("b", true); prev != "a" {
		t.Fatalf("viewer yang digantikan = %q, mau a", prev)
	}
	time.Sleep(30 * time.Millisecond)
	m.Write("b", pkt(222, 7, 999))
	m.Write("a", pkt(111, 503, 11920)) // a sudah digantikan
	if m.Active() != "b" {
		t.Fatalf("Active = %q", m.Active())
	}
	_, _ = m.Set("b", false)
	m.Write("b", pkt(222, 8, 1959))
	if m.Active() != "" {
		t.Fatalf("Active setelah mati = %q", m.Active())
	}

	got := b.mic(0).packets()
	if len(got) != 3 {
		t.Fatalf("%d paket sampai di mic virtual, mau 3", len(got))
	}
	for i, p := range got {
		if p.SSRC != micSSRC || p.PayloadType != opusPayloadType || p.Extension || len(p.Extensions) != 0 {
			t.Errorf("paket %d: ssrc=%x pt=%d ext=%v", i, p.SSRC, p.PayloadType, p.Extension)
		}
		if p.SequenceNumber != uint16(500+i) {
			t.Errorf("paket %d: seq=%d, mau %d", i, p.SequenceNumber, 500+i)
		}
	}
	// Sumber baru: timestamp lanjut maju sesuai jeda (>= 30 ms = 1440 tick).
	if d := got[2].Timestamp - got[1].Timestamp; d < 1440 || d > 48000 {
		t.Errorf("lompatan timestamp antar-sumber = %d", d)
	}
	if b.mic(0).closed() {
		t.Error("mic virtual ditutup saat Mic dimatikan; harus tetap ada")
	}
}

func TestAudioCapturerRefcount(t *testing.T) {
	b := &fakeAudio{}
	a := newAudioCapturer(b, opusTrack(t, "audio", "kcgdesk-audio"))
	defer a.Stop()
	for _, id := range []string{"x", "y", "x"} {
		if err := a.Set(id, true, false); err != nil {
			t.Fatal(err)
		}
	}
	if b.starts() != 1 || a.Listeners() != 2 {
		t.Fatalf("starts=%d listeners=%d, mau 1 dan 2", b.starts(), a.Listeners())
	}
	_ = a.Set("x", false, false)
	if b.stream(0).isKilled() || a.Listeners() != 1 {
		t.Fatal("penangkap berhenti padahal masih ada pendengar")
	}
	_ = a.Set("y", false, false)
	if !b.stream(0).isKilled() || a.Listeners() != 0 {
		t.Fatal("penangkap tidak berhenti setelah pendengar terakhir pergi")
	}
	_ = a.Set("x", true, false)
	if b.starts() != 2 {
		t.Fatalf("starts=%d, mau 2", b.starts())
	}
}

// Suaranya dipakai bersama: irit hanya selama semua pendengar memintanya.
func TestAudioCapturerLite(t *testing.T) {
	b := &fakeAudio{}
	a := newAudioCapturer(b, opusTrack(t, "audio", "kcgdesk-audio"))
	defer a.Stop()
	_ = a.Set("hp", true, true)
	_ = a.Set("hp", true, true)   // diminta dua kali: tidak mulai ulang
	_ = a.Set("pc", true, false)  // PC di Wi-Fi ikut mendengarkan
	_ = a.Set("hp", true, true)   // tidak mengubah apa pun
	_ = a.Set("pc", false, false) // PC pergi: kembali irit
	_ = a.Set("hp", true, false)  // HP pindah ke Wi-Fi
	_ = a.Set("hp", false, false)
	if want := []bool{true, false, true, false}; !reflect.DeepEqual(b.lite, want) {
		t.Fatalf("mulai = %v, seharusnya %v", b.lite, want)
	}
	for i := range b.lite {
		if !b.stream(i).isKilled() {
			t.Errorf("proses ke-%d masih jalan", i+1)
		}
	}
}

func TestAudioCapturerGivesUp(t *testing.T) {
	b := &fakeAudio{failFast: true}
	a := newAudioCapturer(b, opusTrack(t, "audio", "kcgdesk-audio"))
	a.retryBase = time.Millisecond
	defer a.Stop()
	failed := make(chan []string, 1)
	a.onFail = func(ids []string, msg string) { failed <- ids }
	if err := a.Set("x", true, false); err != nil {
		t.Fatal(err)
	}
	select {
	case ids := <-failed:
		if len(ids) != 1 || ids[0] != "x" {
			t.Fatalf("viewer yang dikabari = %v", ids)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("tidak menyerah")
	}
	if b.starts() != 4 || a.Listeners() != 0 {
		t.Fatalf("starts=%d listeners=%d, mau 4 dan 0", b.starts(), a.Listeners())
	}
}

func TestSplitTLSServesBoth(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cfg, err := selfSignedTLS(t.TempDir(), net.IPv4(127, 0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	plain, secure := splitTLS(ln)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "tls=%v", r.TLS != nil)
	})}
	defer srv.Close()
	go srv.Serve(plain)
	go srv.Serve(tls.NewListener(secure, cfg))

	// Koneksi yang diam tidak boleh menahan koneksi lain.
	idle, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()

	leaf, _ := x509.ParseCertificate(cfg.Certificates[0].Certificate[0])
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	port := ln.Addr().(*net.TCPAddr).Port
	for scheme, want := range map[string]string{"http": "tls=false", "https": "tls=true"} {
		resp, err := client.Get(fmt.Sprintf("%s://127.0.0.1:%d/", scheme, port))
		if err != nil {
			t.Fatalf("%s: %v", scheme, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(body) != want {
			t.Errorf("%s: %q, mau %q", scheme, body, want)
		}
	}
}

func TestSelfSignedTLSReuseAndRegenerate(t *testing.T) {
	dir := t.TempDir()
	ipA, ipB := net.ParseIP("100.64.1.2"), net.ParseIP("100.64.1.3")
	der := func(c *tls.Config) []byte { return c.Certificates[0].Certificate[0] }
	c1, err := selfSignedTLS(dir, ipA)
	if err != nil {
		t.Fatal(err)
	}
	c2, _ := selfSignedTLS(dir, ipA)
	if !bytes.Equal(der(c1), der(c2)) {
		t.Error("sertifikat dibuat ulang padahal masih cocok")
	}
	c3, _ := selfSignedTLS(dir, ipB)
	if bytes.Equal(der(c1), der(c3)) {
		t.Fatal("alamat berubah tapi sertifikat tidak dibuat ulang")
	}
	leaf, _ := x509.ParseCertificate(der(c3))
	if err := leaf.VerifyHostname(ipB.String()); err != nil {
		t.Errorf("sertifikat baru: %v", err)
	}
	for _, f := range []string{"tls-key.pem", "tls-cert.pem"} {
		st, err := os.Stat(filepath.Join(dir, f))
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", f, st.Mode().Perm(), err)
		}
	}
}

// Ujung ke ujung: klien WebRTC (seperti viewer) menyalakan Suara dan
// menerima paket Opus, menyalakan Mic dan paketnya sampai ke mic virtual,
// lalu pergi; Suara dan Mic ikut mati, mic virtual tetap ada.
func TestViewerAudioMicEndToEnd(t *testing.T) {
	desk := &fakeDesk{}
	vtrack, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}, "video", "kcgdesk")
	if err != nil {
		t.Fatal(err)
	}
	capt, _ := NewCapturer(desk, vtrack, starterFunc(func(encodeParams) (rtpStream, error) {
		return newFakeStream(rtpPayloadType, time.Hour), nil
	}), 2000, 30)
	access, _ := newAuth("rahasia", "")
	var avMu sync.Mutex
	var listeners int
	var micOn bool
	s := &server{auth: access, desk: desk, track: vtrack, capt: capt, api: loopbackAPI(),
		peers: map[string]*webrtc.PeerConnection{}, logouts: map[string]bool{},
		share: &sharing{p: desk, grace: 100 * time.Millisecond},
		onAV:  func(n int, mic bool) { avMu.Lock(); listeners, micOn = n, mic; avMu.Unlock() }}
	av := func() (int, bool) { avMu.Lock(); defer avMu.Unlock(); return listeners, micOn }
	backend := &fakeAudio{}
	if err := s.setupAudio(backend); err != nil {
		t.Fatal(err)
	}
	defer capt.Stop()
	defer s.stopAudio()

	client, err := loopbackAPI().NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo,
		webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	micTrack := opusTrack(t, "mic", "hp")
	if _, err := client.AddTransceiverFromTrack(micTrack,
		webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendrecv}); err != nil {
		t.Fatal(err)
	}
	audioIn := make(chan struct{}, 1)
	client.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if tr.Kind() != webrtc.RTPCodecTypeAudio {
			return
		}
		for {
			if _, _, err := tr.ReadRTP(); err != nil {
				return
			}
			select {
			case audioIn <- struct{}{}:
			default:
			}
		}
	})
	msgs := make(chan string, 32)
	dc, _ := client.CreateDataChannel("input", nil)
	dc.OnMessage(func(m webrtc.DataChannelMessage) { msgs <- string(m.Data) })
	waitMsg := func(want string) string {
		t.Helper()
		timeout := time.After(5 * time.Second)
		for {
			select {
			case m := <-msgs:
				if strings.Contains(m, want) {
					return m
				}
			case <-timeout:
				t.Fatalf("pesan %s tidak datang", want)
			}
		}
	}

	offer, err := client.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(client)
	if err := client.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gathered
	// seperti viewer: minta suara komputer dalam stereo (Pion menolak SDP
	// lokal yang diubah, jadi hanya salinan untuk server yang diubah)
	munged := strings.Replace(client.LocalDescription().SDP, "useinbandfec=1", "useinbandfec=1;stereo=1", 1)
	if !strings.Contains(munged, "stereo=1") {
		t.Fatal("offer tanpa fmtp opus")
	}
	answer, _, err := s.newViewer(munged, nil, "127.0.0.1:5000", false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(answer, "stereo=1") {
		t.Error("answer masih berisi stereo=1 (mic HP akan dikirim stereo)")
	}
	if err := client.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}

	if m := waitMsg(`"t":"size"`); !strings.Contains(m, `"audio":true,"mic":true`) {
		t.Fatalf("size tanpa fitur suara: %s", m)
	}

	// Suara nyala: paket Opus sampai ke klien.
	_ = dc.SendText(`{"t":"audio","on":true}`)
	waitMsg(`{"t":"audio","on":true}`)
	select {
	case <-audioIn:
	case <-time.After(5 * time.Second):
		t.Fatal("suara komputer tidak sampai ke klien")
	}
	if n, _ := av(); n != 1 {
		t.Errorf("pendengar = %d, mau 1", n)
	}

	// Mic nyala: paket dari klien sampai ke mic virtual dengan SSRC tetap.
	_ = dc.SendText(`{"t":"mic","on":true}`)
	waitMsg(`{"t":"mic","on":true}`)
	go func() {
		for i := 0; i < 100; i++ {
			_ = micTrack.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: uint16(i), Timestamp: uint32(i * 960)},
				Payload: []byte{0xf8, 0xff, 0xfe}})
			time.Sleep(20 * time.Millisecond)
		}
	}()
	eventually(t, "paket mic sampai ke mic virtual", func() bool {
		return backend.mic(0) != nil && len(backend.mic(0).packets()) >= 5
	})
	for _, p := range backend.mic(0).packets() {
		if p.SSRC != micSSRC || p.PayloadType != opusPayloadType {
			t.Fatalf("paket mic: ssrc=%x pt=%d", p.SSRC, p.PayloadType)
		}
	}
	if _, mic := av(); !mic {
		t.Error("status: mic belum tercatat nyala")
	}

	// Suara mati: proses penangkap berhenti.
	_ = dc.SendText(`{"t":"audio","on":false}`)
	waitMsg(`{"t":"audio","on":false}`)
	if !backend.stream(0).isKilled() {
		t.Error("penangkap suara masih jalan setelah Suara dimatikan")
	}

	// Klien pergi: Mic ikut mati, tapi mic virtual tetap ada.
	_ = client.Close()
	eventually(t, "Mic mati setelah klien pergi", func() bool { return s.mic.Active() == "" })
	eventually(t, "status diperbarui", func() bool { n, mic := av(); return n == 0 && !mic })
	if backend.mic(0).closed() {
		t.Error("mic virtual ditutup saat viewer pergi; harus tetap ada sampai agent berhenti")
	}
}

// Pesan error proses suara/mic sampai ke pengguna; pesan rutin tidak dicatat.
func TestLogLinesErrors(t *testing.T) {
	pw := &logLines{prefix: "mic: ", skip: []string{"igmp", "underrun"}}
	io.WriteString(pw, "[W][01:29:26.350615] mod.rtp-source | [module-rtp-sourc:  406 rejoin_igmp_group()] failed to re-join IPv4 multicast group: Invalid argument\n")
	io.WriteString(pw, "[E][01:29:27.000001] mod.rtp-source | [module-rtp-sourc:  410 rejoin_igmp_group()] IGMP gagal\n")
	if got := pw.firstError(); got != "" {
		t.Fatalf("baris igmp ikut tercatat: %q", got)
	}
	io.WriteString(pw, "[E][01:02:03.456] mod.rtp-source | [module-rtp-sourc:  123 setup()] cannot bind: Address in use\n")
	io.WriteString(pw, "[E][01:02:03.457] mod.rtp-source | [x.c: 1 y()] kedua\n")
	if got := pw.firstError(); got != "cannot bind: Address in use" {
		t.Fatalf("firstError pipewire = %q", got)
	}

	gst := &logLines{prefix: "audio: "}
	io.WriteString(gst, "Setting pipeline to PLAYING ...\nERROR: from element /GstPipeline:pipeline0/GstPipeWireSrc:pipewiresrc0: target not found\n")
	if got := gst.firstError(); got != "target not found" {
		t.Fatalf("firstError gst = %q", got)
	}
}

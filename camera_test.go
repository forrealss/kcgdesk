package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media/ivfreader"
)

// fakeCamera: kamera virtual palsu.
type fakeCamera struct {
	mu    sync.Mutex
	why   string // belum bisa dipakai
	mimes []string
	sinks []*fakeMic
	use   func(used bool, app string)
}

func (f *fakeCamera) State() (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.why == "", f.why
}

func (f *fakeCamera) Start(mime string, onUse func(bool, string)) (micSink, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := &fakeMic{done: make(chan struct{})}
	f.mimes, f.sinks, f.use = append(f.mimes, mime), append(f.sinks, s), onUse
	return s, nil
}

func (f *fakeCamera) sink(i int) *fakeMic {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sinks[i]
}

func (f *fakeCamera) starts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.mimes...)
}

func (f *fakeCamera) usedBy(app string) {
	f.mu.Lock()
	use := f.use
	f.mu.Unlock()
	use(app != "", app)
}

func isDone(m *fakeMic) bool {
	select {
	case <-m.Done():
		return true
	case <-time.After(300 * time.Millisecond):
		return false
	}
}

func camPacket(ssrc uint32, seq uint16, ts uint32) *rtp.Packet {
	return &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 98, SSRC: ssrc, SequenceNumber: seq, Timestamp: ts}, Payload: []byte{1, 2, 3}}
}

func TestCamRequest(t *testing.T) {
	for in, want := range map[string]struct {
		kind   string
		on, ok bool
	}{
		`{"t":"cam","on":true}`:         {"cam", true, true},
		`{"t":"cam"}`:                   {"cam", false, true},
		`{"t":"view","on":false}`:       {"view", false, true},
		`{"t":"mic","on":true}`:         {},
		`{"t":"c","s":"\"t\":\"cam\""}`: {},
		`{"t":"cam",`:                   {},
	} {
		if kind, on, ok := camRequest([]byte(in)); kind != want.kind || on != want.on || ok != want.ok {
			t.Errorf("%s = %q %v %v", in, kind, on, ok)
		}
	}
}

func TestCameraTakeoverAndLinger(t *testing.T) {
	b := &fakeCamera{}
	c := newCameraRouter(b)
	c.linger = 60 * time.Millisecond
	defer c.Stop()
	hp := func(id, mime string) cameraFeed { return cameraFeed{id: id, mime: mime} }
	if _, _, _, err := c.On(hp("a", "")); err == nil {
		t.Error("browser tanpa kamera harus ditolak")
	}
	b.why = "belum disiapkan"
	if _, _, _, err := c.On(hp("a", "video/VP9")); err == nil || err.Error() != "belum disiapkan" {
		t.Errorf("alasannya harus sampai ke HP: %v", err)
	}
	b.why = ""
	if prev, _, _, err := c.On(hp("a", "video/VP9")); err != nil || prev != "" {
		t.Fatalf("%q %v", prev, err)
	}
	if prev, _, _, _ := c.On(hp("b", "video/VP9")); prev != "a" || len(b.sinks) != 1 {
		t.Fatalf("HP kedua harus mengambil alih tanpa kamera baru: prev=%q kamera=%d", prev, len(b.sinks))
	}
	c.Off("a") // yang lama pergi: tidak berpengaruh
	c.Write("a", camPacket(1, 10, 0))
	c.Write("b", camPacket(2, 20, 0))
	if n := len(b.sink(0).packets()); n != 1 {
		t.Fatalf("%d paket sampai, seharusnya hanya dari HP yang dipakai", n)
	}
	// HP ketiga memakai format lain: kamera virtualnya diganti.
	if prev, _, _, _ := c.On(hp("c", "video/H264")); prev != "b" || !reflect.DeepEqual(b.mimes, []string{"video/VP9", "video/H264"}) || !isDone(b.sink(0)) {
		t.Fatalf("prev=%q format=%v", prev, b.mimes)
	}
	// Terputus sebentar lalu kembali: kameranya masih yang sama.
	c.Off("c")
	time.Sleep(20 * time.Millisecond)
	_, _, _, _ = c.On(hp("c", "video/H264"))
	time.Sleep(100 * time.Millisecond)
	if len(b.sinks) != 2 || isDone(b.sink(1)) {
		t.Fatal("kamera ditutup padahal HP sudah kembali")
	}
	// Pergi lama, tapi Zoom masih membukanya: ditahan sampai Zoom selesai.
	b.use(true, "Zoom")
	c.Off("c")
	if isDone(b.sink(1)) {
		t.Fatal("kamera ditutup selagi dipakai Zoom")
	}
	// Tinggal jendela Kamera HP yang terbuka: tidak menahannya.
	b.use(true, cameraWindow)
	if !isDone(b.sink(1)) {
		t.Fatal("kamera tidak ditutup setelah lama tidak dipakai aplikasi")
	}
}

func TestCameraUsageReachesPhone(t *testing.T) {
	b := &fakeCamera{}
	c := newCameraRouter(b)
	defer c.Stop()
	var got []string
	c.onUse = func(id string, used bool, app string) { got = append(got, id+" "+camMessage(true, used, app, "")) }
	if _, used, _, _ := c.On(cameraFeed{id: "a", mime: "video/VP9"}); used {
		t.Fatal("belum ada yang memakai")
	}
	b.use(true, "Zoom")
	b.use(true, "Zoom") // tidak berubah
	if _, used, app, _ := c.On(cameraFeed{id: "a", mime: "video/VP9"}); !used || app != "Zoom" {
		t.Fatalf("setelah sambung ulang: %v %q", used, app)
	}
	old := b.use
	b.use(false, "")
	c.Off("a")
	b.use(true, "Zoom") // tidak ada HP: tidak ada yang dikabari
	if want := []string{`a {"t":"cam","on":true,"used":true,"app":"Zoom"}`, `a {"t":"cam","on":true,"used":false}`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kabar = %v", got)
	}
	_, _, _, _ = c.On(cameraFeed{id: "a", mime: "video/VP8"}) // kamera baru
	old(true, "Discord")
	if len(got) != 2 {
		t.Fatalf("kabar dari kamera lama diteruskan: %v", got)
	}
}

// Kamera virtual yang berhenti sendiri dinyalakan lagi tanpa mengganggu HP; baru
// kalau terus-menerus berhenti, HP dikabari.
func TestCameraLost(t *testing.T) {
	b := &fakeCamera{}
	c := newCameraRouter(b)
	defer c.Stop()
	lost, use, keys := make(chan string, 1), make(chan string, 9), make(chan bool, 9)
	c.onLost = func(id, msg string) { lost <- id + ": " + msg }
	c.onUse = func(id string, used bool, app string) { use <- fmt.Sprint(id, used, app) }
	feed := cameraFeed{id: "a", mime: "video/AV1", keyframe: func() { keys <- true }}
	_, _, _, _ = c.On(feed)
	b.usedBy("Zoom")
	<-use
	started := func(n int) bool {
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if len(b.starts()) == n {
				return true
			}
		}
		return false
	}
	c.Write("a", camPacket(1, 1, 0))
	b.sink(0).fail("perangkat sibuk")
	if !started(2) || b.starts()[1] != "video/AV1" {
		t.Fatalf("tidak dinyalakan lagi: %v", b.starts())
	}
	time.Sleep(20 * time.Millisecond)
	c.Write("a", camPacket(1, 2, 3000))
	c.Write("a", camPacket(1, 3, 6000))
	select {
	case <-keys:
	case <-time.After(time.Second):
		t.Error("gambar utuh tidak diminta untuk kamera yang baru")
	}
	if n := len(b.sink(1).packets()); n != 2 {
		t.Errorf("%d paket sampai ke kamera yang baru, seharusnya 2", n)
	}
	select {
	case msg := <-lost:
		t.Fatalf("HP dikabari padahal kameranya pulih: %s", msg)
	case got := <-use: // aplikasinya tidak kembali
		if got != "afalse" {
			t.Errorf("kabar ke HP: %s", got)
		}
	case <-time.After(cameraReturn + time.Second):
		t.Error("tidak ada yang memakai kamera yang baru, tapi HP tidak disuruh berhenti mengirim")
	}
	for i := 1; i <= cameraCrashes; i++ {
		if !started(i + 1) {
			t.Fatalf("setelah berhenti %d kali: %v", i, b.starts())
		}
		b.sink(i).fail("perangkat sibuk")
	}
	select {
	case msg := <-lost:
		if msg != "a: Kamera gagal: perangkat sibuk" {
			t.Fatal(msg)
		}
	case <-time.After(time.Second):
		t.Fatal("HP tidak dikabari")
	}
	if _, _, _, err := c.On(feed); err != nil || len(b.starts()) != cameraCrashes+2 {
		t.Fatalf("harus bisa dinyalakan lagi: %v", err)
	}
}

// Selagi menunggu dinyalakan lagi, HP mematikan kameranya: tidak usah dinyalakan.
func TestCameraLostThenOff(t *testing.T) {
	t.Parallel()
	b := &fakeCamera{}
	c := newCameraRouter(b)
	defer c.Stop()
	_, _, _, _ = c.On(cameraFeed{id: "a", mime: "video/VP9"})
	b.sink(0).fail("perangkat sibuk")
	time.Sleep(cameraRetry / 3)
	c.Off("a")
	time.Sleep(2 * cameraRetry)
	if n := len(b.starts()); n != 1 {
		t.Fatalf("kamera dinyalakan %d kali", n)
	}
}

// Paket diteruskan dengan SSRC tetap dan nomor yang menyambung, juga saat paket
// datang terlambat dan saat HP berganti.
func TestCameraWrite(t *testing.T) {
	b := &fakeCamera{}
	c := newCameraRouter(b)
	defer c.Stop()
	_, _, _, _ = c.On(cameraFeed{id: "a", mime: "video/VP9"})
	for _, seq := range []uint16{65534, 65535, 1, 0, 2} { // 0 dikirim ulang, datang belakangan
		p := camPacket(7, seq, 1000)
		p.Extension, p.ExtensionProfile = true, 0xbede
		_ = p.SetExtension(3, []byte{1})
		c.Write("a", p)
	}
	c.Write("a", &rtp.Packet{Header: rtp.Header{Version: 2, SSRC: 7, SequenceNumber: 3}}) // padding
	_, _, _, _ = c.On(cameraFeed{id: "b", mime: "video/VP9"})
	c.Write("b", camPacket(9, 40000, 5))
	c.Write("b", camPacket(9, 40001, 5))
	var seqs []uint16
	for _, p := range b.sink(0).packets() {
		if p.SSRC != cameraSSRC || p.PayloadType != cameraPayloadType || p.Extension {
			t.Fatalf("header: %+v", p.Header)
		}
		seqs = append(seqs, p.SequenceNumber)
	}
	if want := []uint16{65534, 65535, 1, 0, 2, 3, 4}; !reflect.DeepEqual(seqs, want) {
		t.Fatalf("nomor = %v, seharusnya %v", seqs, want)
	}
}

func TestGapWatch(t *testing.T) {
	t0 := time.Now()
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	var g gapWatch
	lost := 0
	for _, s := range []struct {
		seq  uint16
		ms   int
		want bool
	}{
		{65535, 0, false}, {1, 10, false}, // 0 belum datang
		{0, 100, false}, {2, 400, false}, // datang setelah diminta ulang
		{4, 410, false}, {5, 600, false}, {6, 700, true}, // 3 tidak pernah datang
		{8, 710, false}, {9, 1000, false}, // 7 juga, tapi baru saja diminta
		{11, 1010, false}, {12, 1800, true},
		{5000, 1810, false}, {5001, 3000, false}, // nomornya melompat: mulai baru
	} {
		got, n := g.seen(s.seq, at(s.ms))
		if got != s.want {
			t.Fatalf("paket %d pada %d ms: %v", s.seq, s.ms, got)
		}
		lost += n
	}
	if lost != 3 {
		t.Errorf("%d paket dianggap hilang, seharusnya 3 (nomor 3, 7, dan 10)", lost)
	}
}

// Catatan di log setiap kamera selesai dipakai.
func TestCameraTally(t *testing.T) {
	b := &fakeCamera{}
	c := newCameraRouter(b)
	defer c.Stop()
	tally := func() cameraTally { c.mu.Lock(); defer c.mu.Unlock(); return c.tally }
	_, _, _, _ = c.On(cameraFeed{id: "a", mime: "video/VP9"})
	b.use(true, "Zoom")
	for i := range uint16(4) {
		p := camPacket(1, i, uint32(i/2)*3000)
		p.Marker = i%2 == 1 // dua paket per gambar
		c.Write("a", p)
	}
	if got := tally(); got.packets != 4 || got.frame != 2 || got.lost != 0 || got.bytes != 4*(12+3+wrap) {
		t.Errorf("hitungan: %+v", got)
	}
	b.use(true, "Discord") // aplikasinya berganti: masih sesi yang sama
	if got := tally(); got.packets != 4 {
		t.Errorf("hitungan mulai dari nol padahal masih dipakai: %+v", got)
	}
	b.use(false, "")
	if got := tally(); got.packets != 0 {
		t.Errorf("hitungan tidak dimulai lagi setelah selesai dipakai: %+v", got)
	}
	want := "60 detik, 1.5 MB dari HP (±90 MB/jam), 15 gambar/detik, 10 dari 1000 paket hilang"
	if got := (cameraTally{since: time.Now().Add(-time.Minute), bytes: 1_500_000, packets: 990, lost: 10, frame: 900}).String(); got != want {
		t.Errorf("catatan: %q", got)
	}
}

func TestSetCameraReplies(t *testing.T) {
	var got []string
	reply := func(m string) { got = append(got, m) }
	s := &server{}
	s.setCamera("uji", cameraFeed{id: "a", mime: "video/VP9"}, true, reply)
	b := &fakeCamera{why: "belum disiapkan"}
	s.setupCamera(b, nil)
	defer s.cam.Stop()
	s.setCamera("uji", cameraFeed{id: "a", mime: "video/VP9"}, true, reply)
	b.why = ""
	s.setCamera("uji", cameraFeed{id: "a", mime: "video/VP9"}, true, reply)
	s.setCamera("uji", cameraFeed{id: "a"}, false, reply)
	for i, want := range []string{"belum bisa", `"err":"belum disiapkan"`, `{"t":"cam","on":true,"used":false}`, `{"t":"cam","on":false,"used":false}`} {
		if !strings.Contains(got[i], want) {
			t.Errorf("jawaban ke-%d: %s", i+1, got[i])
		}
	}
	if s.setCamera("uji", cameraFeed{id: "a", mime: "video/VP9"}, true, reply); len(b.sinks) != 1 {
		t.Errorf("kameranya masih ada, tidak perlu yang baru: %d", len(b.sinks))
	}
}

// Ujung ke ujung lewat WebRTC sungguhan: HP mengirim kamera di baris video kedua,
// gambarnya sampai ke kamera virtual, dan layar berhenti dikirim selama diminta.
func TestCameraEndToEnd(t *testing.T) {
	desk := &fakeDesk{}
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}, "video", "kcgdesk")
	if err != nil {
		t.Fatal(err)
	}
	src := &videoSource{}
	capt, _ := NewCapturer(desk, track, src, 8000, 30)
	defer capt.Stop()
	cam := &fakeCamera{}
	s := &server{desk: desk, track: track, capt: capt, api: loopbackAPI(), peers: map[string]*webrtc.PeerConnection{},
		logouts: map[string]bool{}, share: &sharing{p: desk, grace: time.Second}}
	s.setupCamera(cam, nil)
	defer s.cam.Stop()

	client, err := loopbackAPI().NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	phone, _ := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP9, ClockRate: 90000}, "kamera", "hp")
	tr, err := client.AddTransceiverFromTrack(phone, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
	if err != nil {
		t.Fatal(err)
	}
	keyframes := make(chan struct{}, 8)
	go func() {
		for {
			pkts, _, err := tr.Sender().ReadRTCP()
			if err != nil {
				return
			}
			for _, p := range pkts {
				if _, ok := p.(*rtcp.PictureLossIndication); ok {
					keyframes <- struct{}{}
				}
			}
		}
	}()
	var screenAt sync.Map
	client.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			if _, _, err := tr.ReadRTP(); err != nil {
				return
			}
			screenAt.Store("t", time.Now())
		}
	})
	screenFlows := func() bool {
		at, ok := screenAt.Load("t")
		return ok && time.Since(at.(time.Time)) < 150*time.Millisecond
	}
	dc, _ := client.CreateDataChannel("input", nil)
	msgs := make(chan map[string]any, 32)
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		var v map[string]any
		if json.Unmarshal(m.Data, &v) == nil && v["t"] == "cam" {
			msgs <- v
		}
	})
	offer, _ := client.CreateOffer(nil)
	gathered := webrtc.GatheringCompletePromise(client)
	_ = client.SetLocalDescription(offer)
	<-gathered
	answer, id, err := s.newViewer(client.LocalDescription().SDP, nil, "uji", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	next := func() map[string]any {
		select {
		case m := <-msgs:
			return m
		case <-time.After(8 * time.Second):
			t.Fatal("tidak ada pesan dari agent")
			return nil
		}
	}
	eventually := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	eventually("layar tidak terkirim", screenFlows)
	_ = dc.SendText(`{"t":"view","on":false}`)
	_ = dc.SendText(`{"t":"cam","on":true}`)
	if m := next(); m["on"] != true || m["used"] != false {
		t.Fatalf("cam: %v", m)
	}
	eventually("layar masih terkirim", func() bool { return !screenFlows() })
	if capt.Viewers() != 1 {
		t.Fatalf("viewer = %d, HP masih tersambung", capt.Viewers())
	}
	cam.usedBy("Zoom")
	if m := next(); m["used"] != true || m["app"] != "Zoom" {
		t.Fatalf("cam: %v", m)
	}
	seq := uint16(100)
	eventually("gambar kamera tidak sampai", func() bool {
		seq++
		_ = phone.WriteRTP(camPacket(0, seq, uint32(seq)*3000))
		return len(cam.sink(len(cam.starts())-1).packets()) > 3
	})
	// Format pertama yang disepakati VP8, tapi yang dikirim ternyata VP9.
	if got := cam.starts(); !reflect.DeepEqual(got, []string{webrtc.MimeTypeVP8, webrtc.MimeTypeVP9}) {
		t.Fatalf("format %v", got)
	}
	select {
	case <-keyframes:
	case <-time.After(3 * time.Second):
		t.Fatal("gambar utuh tidak diminta")
	}
	_ = dc.SendText(`{"t":"view","on":true}`)
	eventually("layar tidak kembali", screenFlows)
	s.closeViewer(id, true)
	eventually("kamera masih dianggap menyala", func() bool {
		s.cam.mu.Lock()
		defer s.cam.mu.Unlock()
		return s.cam.feed.id == ""
	})
	eventually("pengambil layar masih jalan", func() bool { capt.mu.Lock(); defer capt.mu.Unlock(); return capt.proc == nil && capt.hidden == 0 })
}

// av1Sample: gambar AV1 (temporal unit) dari testdata: 640x360, tiap seperempatnya
// satu warna, 30 gambar.
func av1Sample(t *testing.T) (units [][]byte) {
	t.Helper()
	f, err := os.Open("testdata/kamera-av1.ivf")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, _, err := ivfreader.NewWith(f)
	if err != nil {
		t.Fatal(err)
	}
	for {
		b, _, err := r.ParseNextFrame()
		if err != nil {
			return units
		}
		units = append(units, b)
	}
}

// av1Packets: paket RTP seperti yang dikirim browser, dengan isi paling besar mtu.
func av1Packets(units [][]byte, mtu uint16) (list []*rtp.Packet) {
	var pay codecs.AV1Payloader
	for i, u := range units {
		parts := pay.Payload(mtu, u)
		for j, b := range parts {
			list = append(list, &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: uint16(65530 + len(list)),
				Timestamp: uint32(i+1) * 6000, Marker: j == len(parts)-1}, Payload: b})
		}
	}
	return list
}

func TestAV1Frames(t *testing.T) {
	units := av1Sample(t)
	pkts := av1Packets(units, 60)
	if len(units) != 30 || len(pkts) < 35 {
		t.Fatalf("%d gambar, %d paket", len(units), len(pkts))
	}
	now := time.Now()
	run := func(list []*rtp.Packet) (out []av1Frame) {
		var a av1Frames
		for i, p := range list {
			out = append(out, a.push(p, now.Add(time.Duration(i)*20*time.Millisecond))...)
		}
		return out
	}
	swapped := slices.Clone(pkts)
	for i := 1; i+1 < len(swapped); i += 2 {
		swapped[i], swapped[i+1] = swapped[i+1], swapped[i]
	}
	var twice []*rtp.Packet
	for _, p := range pkts {
		twice = append(twice, p, p)
	}
	for name, list := range map[string][]*rtp.Packet{"berurutan": pkts, "tertukar": swapped, "dobel": twice} {
		got := run(list)
		if len(got) != len(units) {
			t.Fatalf("%s: %d gambar, seharusnya %d", name, len(got), len(units))
		}
		for i, f := range got {
			if !bytes.Equal(f.data, units[i]) || f.ts != uint32(i+1)*6000 {
				t.Fatalf("%s: gambar ke-%d berubah", name, i+1)
			}
		}
	}
	// Satu paket di tengah gambar pertama hilang: hanya gambar itu yang dibuang.
	got := run(slices.Delete(slices.Clone(pkts), 2, 3))
	if len(got) != len(units)-1 || !bytes.Equal(got[0].data, units[1]) {
		t.Fatalf("satu paket hilang: %d gambar", len(got))
	}
	// HP baru terdengar di tengah gambar: menunggu gambar berikutnya.
	if got = run(pkts[3:]); len(got) != len(units)-1 || !bytes.Equal(got[0].data, units[1]) {
		t.Fatalf("mulai di tengah gambar: %d gambar", len(got))
	}
}

// fakeAV1: kamera tiruan di komputer yang bisa membuka AV1.
type fakeAV1 struct{ *fakeCamera }

func (fakeAV1) AV1() bool { return true }

// HP hanya mengirim AV1 kalau komputernya bilang bisa.
func TestAV1Offered(t *testing.T) {
	for _, c := range []struct {
		b    cameraBackend
		want bool
	}{{nil, false}, {&fakeCamera{}, false}, {fakeAV1{&fakeCamera{}}, true}} {
		s := &server{}
		s.setupCamera(c.b, nil)
		b, _ := json.Marshal(s.viewerConfig())
		if strings.Contains(string(b), `"av1":true`) != c.want {
			t.Errorf("%T: %s", c.b, b)
		}
	}
}

package main

import (
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

// stuckStream: encoder yang hidup tapi berhenti mengirim gambar setelah n paket.
type stuckStream struct {
	*fakeStream
	n       int
	aborted atomic.Bool
	got     atomic.Bool // argumen Wait
}

func (s *stuckStream) Next() ([]byte, error) {
	if s.n == 0 {
		<-s.killed
		return nil, errors.New("dimatikan")
	}
	s.n--
	return s.fakeStream.Next()
}
func (s *stuckStream) Abort()              { s.aborted.Store(true); s.Kill() }
func (s *stuckStream) Wait(got bool) error { s.got.Store(got); return errors.New("signal: killed") }

// startList memberi stream secara berurutan; yang terakhir dipakai terus.
type startList struct {
	mu      sync.Mutex
	streams []rtpStream
	starts  int
}

func (l *startList) Start(encodeParams) (rtpStream, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.streams[min(l.starts, len(l.streams)-1)]
	l.starts++
	return s, nil
}

func (l *startList) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.starts
}

// lockedLog: penampung log yang aman dibaca selagi goroutine lain menulis.
type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func testCapturer(t *testing.T, streams ...rtpStream) (*Capturer, *startList) {
	t.Helper()
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}, "video", "uji")
	if err != nil {
		t.Fatal(err)
	}
	l := &startList{streams: streams}
	c, err := NewCapturer(&fakeDesk{}, track, l, 1000, 30)
	if err != nil {
		t.Fatal(err)
	}
	c.firstWait, c.stallWait, c.retryWait = 400*time.Millisecond, 300*time.Millisecond, 5*time.Millisecond
	t.Cleanup(c.Stop)
	return c, l
}

func (c *Capturer) sentRTP() bool {
	c.rtpMu.Lock()
	defer c.rtpMu.Unlock()
	return c.rtpStarted
}

// Kejadian nyata: pipeline jalan tapi tidak pernah mengeluarkan gambar.
func TestEncoderWithoutPictureRestarts(t *testing.T) {
	dead := &stuckStream{fakeStream: newFakeStream(rtpPayloadType, time.Millisecond)}
	good := newFakeStream(rtpPayloadType, 5*time.Millisecond)
	c, l := testCapturer(t, dead, good)
	c.Acquire()
	eventually(t, "encoder kedua mengirim gambar", func() bool { return l.count() == 2 && c.sentRTP() })
	if !dead.aborted.Load() || dead.got.Load() {
		t.Errorf("encoder macet: aborted=%v, gotPackets=%v; mau true, false", dead.aborted.Load(), dead.got.Load())
	}
	time.Sleep(500 * time.Millisecond)
	if l.count() != 2 || good.isKilled() {
		t.Errorf("encoder sehat ikut dimatikan (dinyalakan %d kali)", l.count())
	}
}

func TestEncoderStallRestarts(t *testing.T) {
	stuck := &stuckStream{fakeStream: newFakeStream(rtpPayloadType, 5*time.Millisecond), n: 4}
	c, l := testCapturer(t, stuck, newFakeStream(rtpPayloadType, 5*time.Millisecond))
	c.Acquire()
	eventually(t, "encoder diganti setelah macet", func() bool { return l.count() == 2 })
	if !stuck.aborted.Load() || !stuck.got.Load() {
		t.Errorf("aborted=%v, gotPackets=%v; mau true, true", stuck.aborted.Load(), stuck.got.Load())
	}
}

// Viewer pergi sebelum gambar pertama: berhenti biasa, bukan macet.
func TestStopIsNotStall(t *testing.T) {
	s := &stuckStream{fakeStream: newFakeStream(rtpPayloadType, time.Millisecond)}
	c, l := testCapturer(t, s)
	c.Acquire()
	c.Release()
	time.Sleep(600 * time.Millisecond)
	if s.aborted.Load() || l.count() != 1 {
		t.Errorf("aborted=%v, dinyalakan %d kali; mau false, 1", s.aborted.Load(), l.count())
	}
}

// Terus gagal: jeda makin panjang, dan kembali pendek untuk viewer berikutnya.
func TestRetryBacksOff(t *testing.T) {
	var out lockedLog
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	c, l := testCapturer(t, newFakeStream(rtpPayloadType, 0)) // langsung mati tanpa gambar
	c.Acquire()
	eventually(t, "5 kali percobaan", func() bool { return l.count() >= 5 })
	c.Release()
	for _, want := range []string{"dalam 5ms", "dalam 10ms", "dalam 20ms", "dalam 40ms"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("jeda %q tidak ada di log:\n%s", want, out.String())
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.noFrame != 0 {
		t.Errorf("hitungan gagal tidak direset: %d", c.noFrame)
	}
}

// keyStream: encoder tiruan yang bisa diminta membuat gambar utuh.
type keyStream struct {
	*fakeStream
	asked chan time.Time
}

func (k *keyStream) KeyFrame() { k.asked <- time.Now() }

// Browser yang kehilangan paket meminta gambar utuh; encodernya langsung diminta,
// tapi tidak bertubi-tubi walau browser terus meminta.
func TestPictureLossAsksForKeyFrame(t *testing.T) {
	desk := &fakeDesk{}
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}, "video", "kcgdesk")
	if err != nil {
		t.Fatal(err)
	}
	enc := &keyStream{newFakeStream(rtpPayloadType, 20*time.Millisecond), make(chan time.Time, 64)}
	capt, _ := NewCapturer(desk, track, &startList{streams: []rtpStream{enc}}, 1000, 30)
	defer capt.Stop()
	s := &server{desk: desk, track: track, capt: capt, api: loopbackAPI(), peers: map[string]*webrtc.PeerConnection{},
		logouts: map[string]bool{}, share: &sharing{p: desk, grace: time.Second}}
	client, err := loopbackAPI().NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _ = client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	first := make(chan uint32, 1)
	client.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		first <- uint32(tr.SSRC())
		for {
			if _, _, err := tr.ReadRTP(); err != nil {
				return
			}
		}
	})
	offer, _ := client.CreateOffer(nil)
	gathered := webrtc.GatheringCompletePromise(client)
	_ = client.SetLocalDescription(offer)
	<-gathered
	answer, _, err := s.newViewer(client.LocalDescription().SDP, nil, "uji", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	ssrc, start := <-first, time.Now()
	for len(enc.asked) > 0 { // viewer baru juga meminta
		<-enc.asked
	}
	var at []time.Duration
	for time.Since(start) < 3500*time.Millisecond {
		_ = client.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: ssrc}})
		select {
		case a := <-enc.asked:
			at = append(at, a.Sub(start))
		case <-time.After(50 * time.Millisecond):
		}
	}
	if len(at) < 2 || len(at) > 3 || at[0] > 1500*time.Millisecond || at[1]-at[0] < keyEvery-50*time.Millisecond {
		t.Fatalf("gambar utuh diminta pada %v", at)
	}
}

func TestH264Key(t *testing.T) {
	for want, list := range map[bool][][]byte{
		true:  {{0x65, 1}, {0x67, 1}, {0x7c, 0x85}, {0x7c, 0x05}, {0x78, 0, 2, 0x67, 1, 0, 2, 0x68, 1}, {0x78, 0, 2, 0x09, 1, 0, 2, 0x65, 1}},
		false: {{0x41, 1}, {0x7c, 0x81}, {0x78, 0, 2, 0x09, 1, 0, 2, 0x41, 1}, {0x78, 0, 200, 0x41}, {0x78}, {}},
	} {
		for _, b := range list {
			if h264Key(b) != want {
				t.Errorf("% x: gambar utuh = %v", b, !want)
			}
		}
	}
}

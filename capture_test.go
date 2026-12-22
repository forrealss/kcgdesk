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

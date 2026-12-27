package main

// Suara komputer ke viewer, dan mic HP ke komputer. Keduanya opsional dan
// dinyalakan/dimatikan dari viewer (tombol Suara dan Mic):
//   - Suara: satu proses (GStreamer di Linux) menangkap suara yang sedang
//     diputar komputer, meng-encode Opus, lalu mengirim paket RTP; Go
//     meneruskannya ke track audio semua viewer. Proses hanya jalan selama
//     ada viewer yang menyalakan Suara.
//   - Mic: paket Opus RTP dari mic HP diteruskan ke proses yang memutarnya ke
//     mic virtual "Mic HP (kcgdesk)", jadi aplikasi di komputer (Meet, Zoom,
//     perekam suara) bisa memakai mic HP. Hanya satu HP yang didengar.
//
// Track audio memakai stream id sendiri (bukan stream video), supaya browser
// tidak menunda video demi menyamakannya dengan suara (lip-sync): untuk
// remote desktop, kursor yang responsif lebih penting.

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// opusPayloadType: payload type Opus antara agent dan proses suara/mic.
const opusPayloadType = 111

// micSSRC: SSRC tetap untuk paket yang diteruskan ke mic virtual, apa pun
// HP pengirimnya.
const micSSRC = 0x6b636764 // "kcgd"

var errNoAudio = errors.New("belum tersedia di komputer ini")

// audioBackend: penangkap suara dan mic virtual; beda per sistem operasi.
type audioBackend interface {
	Caps() (audio, mic bool) // fitur yang tersedia di komputer ini
	// StartCapture: suara komputer -> paket Opus RTP (pt 111). lite: seirit
	// mungkin, untuk HP yang memakai data seluler.
	StartCapture(lite bool) (rtpStream, error)
	StartMic() (micSink, error) // mic virtual yang menerima paket Opus RTP
}

// micSink: proses mic virtual yang sedang jalan.
type micSink interface {
	Write(pkt []byte) error // satu paket RTP Opus
	Close()
	Done() <-chan struct{} // tertutup begitu proses berhenti (sendiri atau karena Close)
	Err() string           // penyebab berhenti, kalau ada
}

// noAudio: komputer tanpa fitur suara dan mic.
type noAudio struct{}

func (noAudio) Caps() (bool, bool)                   { return false, false }
func (noAudio) StartCapture(bool) (rtpStream, error) { return nil, errNoAudio }
func (noAudio) StartMic() (micSink, error)           { return nil, errNoAudio }

// avRequest mengenali {"t":"audio","on":true,"lite":true} dan
// {"t":"mic","on":false} dari data channel.
func avRequest(data []byte) (kind string, on, lite, ok bool) {
	if !bytes.Contains(data, []byte(`"t":"audio"`)) && !bytes.Contains(data, []byte(`"t":"mic"`)) {
		return "", false, false, false
	}
	var m struct {
		T    string `json:"t"`
		On   bool   `json:"on"`
		Lite bool   `json:"lite"`
	}
	if err := json.Unmarshal(data, &m); err != nil || (m.T != "audio" && m.T != "mic") {
		return "", false, false, false
	}
	return m.T, m.On, m.Lite, true
}

// avReply: kabar ke viewer, mis. {"t":"mic","on":false,"err":"..."}.
func avReply(kind string, on bool, err string) string {
	b, _ := json.Marshal(struct {
		T   string `json:"t"`
		On  bool   `json:"on"`
		Err string `json:"err,omitempty"`
	}{kind, on, err})
	return string(b)
}

// rtpSplice menyambung nomor urut dan timestamp paket RTP antar-sumber.
// Setiap proses (atau HP) mulai dari angka acak; kalau diteruskan apa adanya,
// penerima (proteksi replay SRTP di browser, jitter buffer mic virtual)
// membuang paket yang nomornya "mundur".
type rtpSplice struct {
	clock   float64 // jam RTP (Hz)
	mu      sync.Mutex
	started bool
	lastSeq uint16
	lastTS  uint32
	lastAt  time.Time
}

// begin: offset untuk sumber baru yang paket pertamanya p, supaya nomor urut
// lanjut dari paket terakhir dan timestamp maju sesuai waktu yang berlalu.
func (s *rtpSplice) begin(p *rtp.Packet) (seqOff uint16, tsOff uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started {
		return 0, 0
	}
	gap := uint32(time.Since(s.lastAt).Seconds()*s.clock) + 1
	return s.lastSeq + 1 - p.SequenceNumber, s.lastTS + gap - p.Timestamp
}

// note mencatat paket yang baru diteruskan (sesudah offset diterapkan).
func (s *rtpSplice) note(p *rtp.Packet) {
	s.mu.Lock()
	s.lastSeq, s.lastTS, s.lastAt, s.started = p.SequenceNumber, p.Timestamp, time.Now(), true
	s.mu.Unlock()
}

// ---------- suara komputer -> viewer ----------

type audioCapturer struct {
	backend audioBackend
	track   *webrtc.TrackLocalStaticRTP
	// onFail: proses gagal terus, jadi Suara dimatikan untuk viewer-viewer ini.
	onFail    func(ids []string, msg string)
	retryBase time.Duration // jeda mulai ulang pertama (lalu 2x, 4x)

	mu      sync.Mutex
	want    map[string]bool // id viewer yang menyalakan Suara -> meminta yang irit
	lite    bool            // proses yang sedang jalan versi irit
	gen     int             // naik setiap start/stop; proses lama tahu dirinya usang
	proc    rtpStream
	stopped bool
	fails   int // berapa kali berturut-turut proses mati sebelum sempat mengirim suara

	active atomic.Int64 // gen proses yang boleh mengirim
	splice rtpSplice
}

func newAudioCapturer(b audioBackend, track *webrtc.TrackLocalStaticRTP) *audioCapturer {
	return &audioCapturer{backend: b, track: track, want: map[string]bool{}, retryBase: time.Second,
		splice: rtpSplice{clock: 48000}}
}

// Set menyalakan/mematikan Suara untuk satu viewer. Suaranya dipakai bersama,
// jadi baru irit kalau semua pendengarnya memintanya (lite). Error kalau proses
// penangkap suara tidak bisa dijalankan.
func (a *audioCapturer) Set(id string, on, lite bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped {
		return errStopping
	}
	_, listening := a.want[id]
	if !on {
		if listening {
			delete(a.want, id)
			if len(a.want) == 0 && a.killLocked() {
				log.Println("audio: penangkap suara dihentikan (tidak ada yang mendengarkan)")
			}
		}
		a.adjustLocked()
		return nil
	}
	a.want[id] = lite
	if a.proc == nil && !listening {
		a.fails = 0
		if err := a.startLocked(); err != nil {
			delete(a.want, id)
			return err
		}
	}
	a.adjustLocked()
	return nil
}

func (a *audioCapturer) wantLite() bool {
	for _, lite := range a.want {
		if !lite {
			return false
		}
	}
	return len(a.want) > 0
}

// adjustLocked mengganti proses kalau kebutuhannya berubah dari irit ke biasa
// atau sebaliknya.
func (a *audioCapturer) adjustLocked() {
	if a.proc == nil || a.lite == a.wantLite() {
		return
	}
	a.killLocked()
	if err := a.startLocked(); err != nil {
		a.failedLocked(a.gen, false, err)
	}
}

// Listeners: jumlah viewer yang menyalakan Suara.
func (a *audioCapturer) Listeners() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.want)
}

func (a *audioCapturer) Stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopped = true
	a.want = map[string]bool{}
	a.killLocked()
}

func (a *audioCapturer) startLocked() error {
	a.gen++
	gen := a.gen
	lite := a.wantLite()
	proc, err := a.backend.StartCapture(lite)
	if err != nil {
		return err
	}
	a.proc, a.lite = proc, lite
	a.active.Store(int64(gen))
	log.Printf("audio: penangkap suara jalan (%s)", proc.Desc())
	go a.pump(gen, proc)
	return nil
}

// killLocked mematikan proses yang sedang jalan; true kalau memang ada.
func (a *audioCapturer) killLocked() bool {
	a.gen++
	a.active.Store(0) // sisa paket proses ini tidak diteruskan lagi
	running := a.proc != nil
	if running {
		a.proc.Kill()
	}
	a.proc = nil
	return running
}

func (a *audioCapturer) pump(gen int, proc rtpStream) {
	var got bool
	var seqOff uint16
	var tsOff uint32
	for {
		buf, err := proc.Next()
		if err != nil {
			break
		}
		pkt := &rtp.Packet{}
		if err := pkt.Unmarshal(buf); err != nil || pkt.PayloadType != opusPayloadType {
			continue
		}
		if a.active.Load() != int64(gen) {
			continue // sisa paket proses lama
		}
		if !got {
			got = true
			seqOff, tsOff = a.splice.begin(pkt)
		}
		pkt.SequenceNumber += seqOff
		pkt.Timestamp += tsOff
		a.splice.note(pkt)
		_ = a.track.WriteRTP(pkt) // gagal kalau belum ada viewer yang tersambung; tidak apa-apa
	}
	err := proc.Wait(got)

	a.mu.Lock()
	defer a.mu.Unlock()
	if gen != a.gen {
		return // sengaja dihentikan
	}
	a.proc = nil
	a.failedLocked(gen, got, err)
}

// failedLocked: proses berhenti sendiri (atau gagal dinyalakan ulang). Coba
// lagi dengan jeda yang makin panjang; setelah tiga kali gagal sebelum sempat
// mengirim suara, menyerah dan kabari viewer.
func (a *audioCapturer) failedLocked(gen int, got bool, err error) {
	if got {
		a.fails = 0
	}
	a.fails++
	if a.fails > 3 {
		ids := make([]string, 0, len(a.want))
		for id := range a.want {
			ids = append(ids, id)
		}
		a.want = map[string]bool{}
		msg := "penangkap suara berhenti"
		if err != nil {
			msg = err.Error()
		}
		log.Printf("audio: penangkap suara gagal terus (%s); Suara dimatikan", msg)
		if a.onFail != nil {
			go a.onFail(ids, "Suara gagal: "+msg)
		}
		return
	}
	delay := a.retryBase << (a.fails - 1)
	log.Printf("audio: penangkap suara berhenti (%v), mulai ulang dalam %v", err, delay)
	go func() {
		time.Sleep(delay)
		a.mu.Lock()
		defer a.mu.Unlock()
		if gen != a.gen || a.stopped || a.proc != nil || len(a.want) == 0 {
			return
		}
		if err := a.startLocked(); err != nil {
			a.failedLocked(a.gen, false, err)
		}
	}()
}

// ---------- mic HP -> mic virtual komputer ----------

// micRouter meneruskan suara mic dari satu viewer ke mic virtual. Proses mic
// virtual dinyalakan saat Mic pertama kali dinyalakan, lalu dibiarkan jalan
// (berisi hening) sampai agent berhenti: kalau perangkatnya hilang setiap Mic
// dimatikan atau HP terputus, aplikasi di komputer (mis. Meet) akan pindah
// sendiri ke mic bawaan komputer, padahal pengguna mengira mic-nya mati.
type micRouter struct {
	backend audioBackend
	// onLost: mic virtual berhenti sendiri; Mic viewer ini dimatikan.
	onLost func(id string, msg string)

	mu      sync.Mutex
	sink    micSink
	active  string // id viewer yang mic-nya didengar ("" = tidak ada)
	src     uint32 // SSRC sumber yang sedang diteruskan
	haveSrc bool
	seqOff  uint16
	tsOff   uint32
	stopped bool
	splice  rtpSplice
}

func newMicRouter(b audioBackend) *micRouter {
	return &micRouter{backend: b, splice: rtpSplice{clock: 48000}}
}

// Set menyalakan/mematikan Mic untuk satu viewer. Kalau mic sedang dipakai
// viewer lain, viewer itu digantikan (prev = id-nya).
func (m *micRouter) Set(id string, on bool) (prev string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return "", errStopping
	}
	if !on {
		if m.active == id {
			m.active = ""
		}
		return "", nil
	}
	if m.sink == nil {
		sink, err := m.backend.StartMic()
		if err != nil {
			return "", err
		}
		m.sink = sink
		log.Println(`mic: mic virtual "Mic HP (kcgdesk)" siap`)
		go m.watch(sink)
	}
	if m.active != id {
		prev = m.active
		m.active = id
		m.haveSrc = false // offset dihitung ulang dari paket pertama sumber ini
	}
	return prev, nil
}

// Active: id viewer yang mic-nya sedang didengar.
func (m *micRouter) Active() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

func (m *micRouter) watch(sink micSink) {
	<-sink.Done()
	m.mu.Lock()
	if m.sink != sink || m.stopped {
		m.mu.Unlock()
		return
	}
	m.sink = nil
	id := m.active
	m.active = ""
	m.mu.Unlock()
	msg := sink.Err()
	if msg == "" {
		msg = "proses mic virtual berhenti"
	}
	log.Printf("mic: mic virtual berhenti (%s)", msg)
	if id != "" && m.onLost != nil {
		m.onLost(id, "Mic gagal: "+msg)
	}
}

// Write meneruskan satu paket mic dari viewer id (diabaikan kalau bukan
// viewer yang sedang didengar).
func (m *micRouter) Write(id string, p *rtp.Packet) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id != m.active || m.sink == nil {
		return
	}
	if !m.haveSrc || p.SSRC != m.src {
		m.src, m.haveSrc = p.SSRC, true
		m.seqOff, m.tsOff = m.splice.begin(p)
	}
	if len(p.Payload) == 0 {
		// Paket padding tanpa suara (Chrome memakainya untuk mengukur
		// bandwidth, karena audio ikut transport-cc). Dibuang, dan nomor urut
		// sesudahnya digeser supaya penerima tidak mengira ada paket hilang
		// (penerima jadi bingung dan suara putus sesaat).
		m.seqOff--
		return
	}
	p.SSRC = micSSRC
	p.PayloadType = opusPayloadType
	p.SequenceNumber += m.seqOff
	p.Timestamp += m.tsOff
	p.Extension, p.Extensions = false, nil // ekstensi WebRTC tidak dibutuhkan penerima
	p.Padding, p.Header.PaddingSize = false, 0
	m.splice.note(p)
	if b, err := p.Marshal(); err == nil {
		_ = m.sink.Write(b)
	}
}

func (m *micRouter) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopped = true
	m.active = ""
	if m.sink != nil {
		m.sink.Close()
		m.sink = nil
	}
}

// ---------- sambungan ke server (viewer.go) ----------

// setupAudio menyiapkan track suara dan mic virtual sesuai kemampuan backend.
func (s *server) setupAudio(b audioBackend) error {
	if b == nil {
		return nil
	}
	audio, mic := b.Caps()
	if audio {
		t, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus,
			ClockRate: 48000, Channels: 2}, "audio", "kcgdesk-audio")
		if err != nil {
			return err
		}
		s.acap = newAudioCapturer(b, t)
		s.acap.onFail = func(ids []string, msg string) {
			for _, id := range ids {
				s.notify(id, avReply("audio", false, msg))
			}
			s.avChanged()
		}
	}
	if mic {
		s.mic = newMicRouter(b)
		s.mic.onLost = func(id, msg string) {
			s.notify(id, avReply("mic", false, msg))
			s.avChanged()
		}
	}
	return nil
}

func (s *server) stopAudio() {
	if s.acap != nil {
		s.acap.Stop()
	}
	if s.mic != nil {
		s.mic.Stop()
	}
}

// setAV menjalankan permintaan Suara/Mic dari viewer id, lalu membalas lewat
// data channel-nya dengan keadaan yang berlaku.
func (s *server) setAV(id, who, kind string, on, lite bool, dc *webrtc.DataChannel) {
	var err error
	switch {
	case kind == "audio" && s.acap != nil:
		err = s.acap.Set(id, on, lite)
	case kind == "mic" && s.mic != nil:
		var prev string
		prev, err = s.mic.Set(id, on)
		if prev != "" {
			log.Printf("mic: viewer lain mengambil alih mic")
			s.notify(prev, avReply("mic", false, "Mic dipakai HP lain"))
		}
	default:
		err = errNoAudio
	}
	name := map[string]string{"audio": "Suara", "mic": "Mic"}[kind]
	if err != nil {
		log.Printf("viewer %s: %s gagal: %v", who, name, err)
		_ = dc.SendText(avReply(kind, false, name+" gagal: "+err.Error()))
	} else {
		log.Printf("viewer %s: %s %s", who, name, map[bool]string{true: "nyala", false: "mati"}[on])
		_ = dc.SendText(avReply(kind, on, ""))
	}
	s.avChanged()
}

// dropAV: viewer id terputus; Suara dan Mic-nya ikut mati.
func (s *server) dropAV(id string) {
	s.mu.Lock()
	delete(s.chans, id)
	s.mu.Unlock()
	if s.acap != nil {
		_ = s.acap.Set(id, false, false)
	}
	if s.mic != nil {
		_, _ = s.mic.Set(id, false)
	}
	s.avChanged()
}

// notify mengirim pesan ke data channel viewer id (kalau masih tersambung).
func (s *server) notify(id, msg string) {
	s.mu.Lock()
	dc := s.chans[id]
	s.mu.Unlock()
	if dc != nil {
		_ = dc.SendText(msg)
	}
}

func (s *server) avChanged() {
	if s.onAV == nil {
		return
	}
	n := 0
	if s.acap != nil {
		n = s.acap.Listeners()
	}
	s.onAV(n, s.mic != nil && s.mic.Active() != "")
}

// monoMic menghapus stereo=1 dari answer. Viewer menambahkan stereo=1 di
// offer-nya supaya browser menerima suara komputer dalam stereo; Pion
// menyalinnya ke answer, padahal itu membuat browser mengirim mic dalam
// stereo juga (dua kali bitrate untuk mic HP yang mono).
func monoMic(sdp string) string {
	lines := strings.Split(sdp, "\r\n")
	out := lines[:0]
	for _, l := range lines {
		if rest, ok := strings.CutPrefix(l, "a=fmtp:"); ok {
			if pt, params, ok := strings.Cut(rest, " "); ok {
				var kept []string
				for _, p := range strings.Split(params, ";") {
					if strings.TrimSpace(p) != "stereo=1" {
						kept = append(kept, p)
					}
				}
				if len(kept) == 0 {
					continue
				}
				l = "a=fmtp:" + pt + " " + strings.Join(kept, ";")
			}
		}
		out = append(out, l)
	}
	return strings.Join(out, "\r\n")
}

// drainRTCP membaca RTCP (NACK, laporan) dari RTPSender/RTPReceiver; harus
// dibaca supaya interceptor jalan.
func drainRTCP[A any](read func([]byte) (int, A, error)) {
	buf := make([]byte, 1500)
	for {
		if _, _, err := read(buf); err != nil {
			return
		}
	}
}

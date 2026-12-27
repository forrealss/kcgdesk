package main

// Kamera HP jadi kamera komputer: gambar kamera dari satu HP diteruskan ke
// kamera virtual "Kamera HP (kcgdesk)", jadi bisa dipilih di Zoom, Meet,
// Discord, atau OBS seperti kamera biasa.
//
// Yang mahal adalah kuota HP, bukan Wi-Fi komputernya. Karena itu:
//   - HP mengirim gambar kecil; komputer yang memperbesar dan mempertajamnya
//     (camera_linux.go);
//   - HP hanya mengirim selama ada aplikasi yang memakai kameranya. Agent
//     mengabari HP setiap pemakaiannya mulai atau berhenti.
//
// Pesan di data channel "input":
//   - HP -> komputer: {"t":"cam","on":true}
//   - komputer -> HP: {"t":"cam","on":true,"used":true,"app":"Zoom"}, atau
//     {"t":"cam","on":false,"err":"..."}
//   - HP -> komputer: {"t":"view","on":false} = jangan kirim layar komputer ke
//     HP ini (selama HP menampilkan kameranya sendiri)

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

const (
	// cameraLabel: nama kamera virtualnya di aplikasi komputer. Sama dengan
	// card_label di linux/siapkan-kamera.sh.
	cameraLabel = "Kamera HP (kcgdesk)"
	// cameraPayloadType dan cameraSSRC: tetap untuk paket yang diteruskan ke
	// kamera virtual, apa pun HP pengirimnya.
	cameraPayloadType = 96
	cameraSSRC        = 0x6b636763 // "kcgc"
	// cameraLinger: kamera virtual dibiarkan ada selama ini setelah HP pergi.
	// Kalau langsung hilang, aplikasi yang memilihnya pindah ke kamera lain.
	cameraLinger = 10 * time.Minute
	// cameraWindow: jendela Kamera HP di aplikasi kcgdesk, sebagai pemakai kamera.
	cameraWindow = "jendela Kamera HP"
	// Kamera virtual yang berhenti sendiri dinyalakan lagi setelah cameraRetry,
	// paling banyak cameraCrashes kali per menit; setelah itu HP dikabari.
	cameraRetry   = 300 * time.Millisecond
	cameraCrashes = 3
	// cameraReturn: batas menunggu aplikasinya memakai kamera lagi sesudahnya.
	cameraReturn = 3 * time.Second
)

// cameraBackend: kamera virtual; beda per sistem operasi.
type cameraBackend interface {
	// State: bisa dipakai, atau alasannya belum (untuk ditampilkan di HP).
	State() (ok bool, why string)
	// Start menyalakan kamera virtual yang menerima paket RTP berformat mime.
	// onUse dipanggil setiap ada aplikasi yang mulai atau berhenti memakainya.
	Start(mime string, onUse func(used bool, app string)) (micSink, error)
}

func camMessage(on, used bool, app, err string) string {
	b, _ := json.Marshal(struct {
		T    string `json:"t"`
		On   bool   `json:"on"`
		Used bool   `json:"used"`
		App  string `json:"app,omitempty"`
		Err  string `json:"err,omitempty"`
	}{"cam", on, used, app, err})
	return string(b)
}

// camRequest mengenali {"t":"cam","on":true} dan {"t":"view","on":false}.
func camRequest(data []byte) (kind string, on bool, ok bool) {
	if !bytes.Contains(data, []byte(`"t":"cam"`)) && !bytes.Contains(data, []byte(`"t":"view"`)) {
		return "", false, false
	}
	var m struct {
		T  string `json:"t"`
		On bool   `json:"on"`
	}
	if err := json.Unmarshal(data, &m); err != nil || (m.T != "cam" && m.T != "view") {
		return "", false, false
	}
	return m.T, m.On, true
}

// cameraFeed: kamera satu HP.
type cameraFeed struct {
	id       string
	mime     string // format yang dinegosiasikan; "" = browsernya tidak menawarkan kamera
	keyframe func() // minta gambar utuh dari HP
}

// cameraRouter meneruskan kamera dari satu HP ke kamera virtual.
type cameraRouter struct {
	backend cameraBackend
	linger  time.Duration
	// onUse: pemakaian kamera berubah; kabari HP yang kameranya sedang dipakai.
	onUse func(id string, used bool, app string)
	// onLost: kamera virtual berhenti sendiri; kamera HP ini dimatikan.
	onLost func(id, msg string)
	// onChange: keadaan untuk aplikasi kcgdesk di laptop berubah.
	onChange func(phone bool, app string)

	mu      sync.Mutex
	feed    cameraFeed // HP yang kameranya diteruskan; id "" = tidak ada
	gen     int        // naik setiap kamera virtual dinyalakan; kabar dari yang lama diabaikan
	sink    micSink
	mime    string // format yang diterima sink
	used    bool
	app     string
	timer   *time.Timer
	stopped bool
	crashes []time.Time // kapan saja kamera virtual berhenti sendiri
	keys    int         // berapa kali lagi gambar utuh perlu diminta untuk kamera virtual yang baru
	keyAt   time.Time   // terakhir diminta

	splice  rtpSplice
	src     uint32
	haveSrc bool
	seqOff  uint16
	tsOff   uint32
	newest  uint16
	gaps    gapWatch
	tally   cameraTally
}

// cameraTally: yang diterima dari HP selama kamera dipakai, untuk log.
type cameraTally struct {
	since                       time.Time
	bytes, packets, lost, frame int
}

// wrap: tambahan per paket yang ikut dihitung kuota HP: tanda tangan SRTP (10),
// IP dan UDP (28), serta pembungkus Tailscale (60).
const wrap = 10 + 28 + 60

func (t cameraTally) String() string {
	sec := max(time.Since(t.since).Seconds(), 1)
	mb := float64(t.bytes) / 1e6
	return fmt.Sprintf("%.0f detik, %.1f MB dari HP (±%.0f MB/jam), %.0f gambar/detik, %d dari %d paket hilang",
		sec, mb, mb/sec*3600, float64(t.frame)/sec, t.lost, t.packets+t.lost)
}

// tallyLocked mencatat hasil sesi yang baru berakhir ke log, lalu mulai dari nol.
func (c *cameraRouter) tallyLocked() {
	if c.tally.packets > 0 {
		log.Printf("kamera: %v", c.tally)
	}
	c.tally = cameraTally{since: time.Now()}
}

func newCameraRouter(b cameraBackend) *cameraRouter {
	return &cameraRouter{backend: b, linger: cameraLinger, splice: rtpSplice{clock: 90000}}
}

// AV1: komputer ini bisa membuka AV1, format yang paling irit kuota.
func (c *cameraRouter) AV1() bool {
	b, ok := c.backend.(interface{ AV1() bool })
	return ok && b.AV1()
}

// On memakai kamera HP f. Kalau kamera HP lain sedang dipakai, HP itu
// digantikan (prev = id-nya).
func (c *cameraRouter) On(f cameraFeed) (prev string, used bool, app string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return "", false, "", errStopping
	}
	if f.mime == "" {
		return "", false, "", errors.New("browser HP ini tidak bisa mengirim kamera")
	}
	if ok, why := c.backend.State(); !ok {
		return "", false, "", errors.New(why)
	}
	if c.sink != nil && c.mime != f.mime {
		c.closeLocked() // HP sebelumnya memakai format lain
	}
	if c.sink == nil {
		if err := c.startLocked(f.mime); err != nil {
			return "", false, "", err
		}
	}
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	if c.feed.id != f.id {
		prev, c.haveSrc = c.feed.id, false
		c.tallyLocked()
	}
	c.feed = f
	c.changedLocked()
	return prev, c.used, c.app, nil
}

// Off: HP mematikan kameranya, atau terputus. Kamera virtualnya dibiarkan ada
// sebentar, berisi gambar tunggu.
func (c *cameraRouter) Off(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.feed.id != id || id == "" {
		return
	}
	c.feed, c.haveSrc = cameraFeed{}, false
	c.tallyLocked()
	c.changedLocked()
	c.lingerLocked()
}

// Format: HP id ternyata mengirim format lain daripada yang diperkirakan dari
// negosiasi; kamera virtualnya dimulai ulang.
func (c *cameraRouter) Format(id, mime string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.feed.id != id || c.sink == nil || strings.EqualFold(c.mime, mime) {
		return
	}
	c.closeLocked()
	if err := c.startLocked(mime); err != nil {
		log.Printf("kamera: %v", err)
		return
	}
	c.feed.mime = mime
}

func (c *cameraRouter) lingerLocked() {
	if c.sink == nil || c.timer != nil || c.stopped {
		return
	}
	var t *time.Timer
	t = time.AfterFunc(c.linger, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.timer != t || c.feed.id != "" {
			return
		}
		c.timer = nil
		if c.used && c.app != cameraWindow { // masih dibuka aplikasi: menutupnya sekarang mengacaukan aplikasi itu
			c.lingerLocked()
			return
		}
		log.Println("kamera: kamera virtual ditutup (HP sudah lama pergi)")
		c.closeLocked()
	})
	c.timer = t
}

func (c *cameraRouter) startLocked(mime string) error {
	c.gen++
	gen := c.gen
	sink, err := c.backend.Start(mime, func(used bool, app string) { c.usage(gen, used, app) })
	if err != nil {
		return err
	}
	c.sink, c.mime, c.used, c.app, c.haveSrc, c.keys = sink, mime, false, "", false, 0
	log.Printf("kamera: kamera virtual %q siap (%s dari HP)", cameraLabel, strings.TrimPrefix(mime, "video/"))
	go c.watch(sink)
	return nil
}

func (c *cameraRouter) closeLocked() {
	if c.sink != nil {
		s := c.sink
		c.sink, c.used, c.app = nil, false, ""
		go s.Close()
	}
}

// usage: ada aplikasi yang mulai atau berhenti memakai kamera.
func (c *cameraRouter) usage(gen int, used bool, app string) {
	c.mu.Lock()
	if c.sink == nil || c.gen != gen || (c.used == used && c.app == app) {
		c.mu.Unlock()
		return
	}
	if c.used != used {
		c.tallyLocked()
	}
	c.used, c.app = used, app
	id := c.feed.id
	c.changedLocked()
	c.mu.Unlock()
	if used {
		log.Printf("kamera: dipakai %s", map[bool]string{true: "aplikasi lain", false: app}[app == ""])
	} else {
		log.Println("kamera: tidak dipakai; HP berhenti mengirim")
	}
	if id != "" && c.onUse != nil {
		c.onUse(id, used, app)
	}
}

// watch menunggu kamera virtual berakhir. Kalau berhenti sendiri, kameranya
// dinyalakan lagi: aplikasi yang sedang memakainya masih menunggu beberapa detik,
// jadi gambarnya hanya terputus sebentar.
func (c *cameraRouter) watch(sink micSink) {
	<-sink.Done()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sink != sink || c.stopped {
		return
	}
	msg := sink.Err()
	if msg == "" {
		msg = "proses kamera virtual berhenti"
	}
	log.Printf("kamera: kamera virtual berhenti (%s)", msg)
	c.tallyLocked()
	c.sink, c.used, c.app = nil, false, ""
	c.changedLocked()
	now := time.Now()
	c.crashes = slices.DeleteFunc(c.crashes, func(t time.Time) bool { return now.Sub(t) > time.Minute })
	if c.feed.id == "" || len(c.crashes) >= cameraCrashes {
		c.lostLocked(msg)
		return
	}
	c.crashes = append(c.crashes, now)
	time.AfterFunc(cameraRetry, c.revive)
}

// revive menyalakan lagi kamera virtual yang berhenti sendiri.
func (c *cameraRouter) revive() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sink != nil || c.stopped || c.feed.id == "" {
		return // sementara itu HP sudah mematikan atau menyalakannya sendiri
	}
	if err := c.startLocked(c.mime); err != nil {
		c.lostLocked(err.Error())
		return
	}
	c.keys = 2 // yang kedua kalau permintaan pertama tidak sampai
	gen, id := c.gen, c.feed.id
	time.AfterFunc(cameraReturn, func() {
		c.mu.Lock()
		gone := c.gen == gen && c.sink != nil && !c.used && c.feed.id == id
		c.mu.Unlock()
		if gone && c.onUse != nil { // aplikasinya tidak kembali: HP berhenti mengirim
			c.onUse(id, false, "")
		}
	})
}

func (c *cameraRouter) lostLocked(msg string) {
	id := c.feed.id
	c.feed = cameraFeed{}
	c.changedLocked()
	if id != "" && c.onLost != nil {
		go c.onLost(id, "Kamera gagal: "+msg)
	}
}

func (c *cameraRouter) changedLocked() {
	if c.onChange != nil {
		phone, app := c.feed.id != "", c.app
		if c.used && app == "" {
			app = "aplikasi lain"
		}
		go c.onChange(phone, app)
	}
}

// Write meneruskan satu paket kamera dari HP id (diabaikan kalau bukan HP yang
// sedang dipakai).
func (c *cameraRouter) Write(id string, p *rtp.Packet) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if id != c.feed.id || c.sink == nil || len(p.Payload) == 0 {
		return
	}
	now := time.Now()
	if !c.haveSrc || p.SSRC != c.src {
		c.src, c.haveSrc = p.SSRC, true
		c.seqOff, c.tsOff = c.splice.begin(p)
		c.newest, c.gaps = p.SequenceNumber-1, gapWatch{}
	}
	ask, lost := c.gaps.seen(p.SequenceNumber, now)
	if c.keys > 0 && now.Sub(c.keyAt) > 1500*time.Millisecond {
		ask, c.keyAt = true, now
		c.keys--
	}
	if ask && c.feed.keyframe != nil {
		go c.feed.keyframe()
	}
	c.tally.packets++
	c.tally.lost += lost
	c.tally.bytes += p.MarshalSize() + wrap
	if p.Marker { // paket terakhir dari satu gambar
		c.tally.frame++
	}
	newer := int16(p.SequenceNumber-c.newest) > 0 // paket yang dikirim ulang datang belakangan
	if newer {
		c.newest = p.SequenceNumber
	}
	p.SSRC, p.PayloadType = cameraSSRC, cameraPayloadType
	p.SequenceNumber += c.seqOff
	p.Timestamp += c.tsOff
	p.Extension, p.Extensions = false, nil // ekstensi WebRTC tidak dibutuhkan penerima
	p.Padding, p.Header.PaddingSize = false, 0
	if newer {
		c.splice.note(p)
	}
	if b, err := p.Marshal(); err == nil {
		_ = c.sink.Write(b)
	}
}

func (c *cameraRouter) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopped = true
	c.feed = cameraFeed{}
	if c.sink != nil {
		c.sink.Close()
		c.sink = nil
	}
}

// gapWatch mencari paket yang tidak juga datang, walau sudah diminta dikirim
// ulang (NACK). Gambar sesudahnya rusak sampai ada gambar utuh yang baru.
type gapWatch struct {
	have    bool
	next    uint16 // nomor yang ditunggu
	missing map[uint16]time.Time
	asked   time.Time
}

const (
	gapPatience = 250 * time.Millisecond // batas menunggu kiriman ulang
	gapAskEvery = time.Second            // gambar utuh besar; jangan diminta bertubi-tubi
)

// seen mencatat satu paket. ask = gambar utuh perlu diminta; lost = jumlah paket
// yang baru saja dianggap hilang.
func (g *gapWatch) seen(seq uint16, now time.Time) (ask bool, lost int) {
	switch d := int16(seq - g.next); {
	case !g.have || d > 500 || d < -500: // awal, atau nomornya melompat
		g.have, g.next, g.missing = true, seq+1, map[uint16]time.Time{}
	case d >= 0:
		for s := g.next; s != seq; s++ {
			g.missing[s] = now
		}
		g.next = seq + 1
	default:
		delete(g.missing, seq)
	}
	for s, since := range g.missing {
		if now.Sub(since) > gapPatience {
			delete(g.missing, s)
			lost++
		}
	}
	if lost == 0 || now.Sub(g.asked) < gapAskEvery {
		return false, lost
	}
	g.asked = now
	return true, lost
}

// ---------- sambungan ke server (viewer.go) ----------

func (s *server) setupCamera(b cameraBackend, onChange func(phone bool, app string)) {
	if b == nil {
		return
	}
	s.cam = newCameraRouter(b)
	s.cam.onChange = onChange
	s.cam.onUse = func(id string, used bool, app string) { s.notify(id, camMessage(true, used, app, "")) }
	s.cam.onLost = func(id, msg string) { s.notify(id, camMessage(false, false, "", msg)) }
}

// setCamera menjalankan permintaan kamera dari viewer, lalu membalas dengan
// keadaan yang berlaku.
func (s *server) setCamera(who string, f cameraFeed, on bool, reply func(msg string)) {
	if s.cam == nil {
		reply(camMessage(false, false, "", "Komputer ini belum bisa memakai kamera HP"))
		return
	}
	if !on {
		s.cam.Off(f.id)
		log.Printf("viewer %s: Kamera mati", who)
		reply(camMessage(false, false, "", ""))
		return
	}
	prev, used, app, err := s.cam.On(f)
	if err != nil {
		log.Printf("viewer %s: Kamera gagal: %v", who, err)
		reply(camMessage(false, false, "", err.Error()))
		return
	}
	if prev != "" {
		log.Println("kamera: HP lain mengambil alih")
		s.notify(prev, camMessage(false, false, "", "Kamera dipakai HP lain"))
	}
	log.Printf("viewer %s: Kamera nyala", who)
	reply(camMessage(true, used, app, ""))
}

// readCamera meneruskan track kamera HP id sampai koneksinya berakhir.
func (s *server) readCamera(id string, pc *webrtc.PeerConnection, t *webrtc.TrackRemote, ready func(keyframe func())) {
	ready(func() {
		_ = pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(t.SSRC())}})
	})
	pt := uint8(0)
	for {
		p, _, err := t.ReadRTP()
		if err != nil {
			return
		}
		if p.PayloadType != pt { // paket pertama, atau HP berganti format
			pt = p.PayloadType
			s.cam.Format(id, t.Codec().MimeType)
		}
		s.cam.Write(id, p)
	}
}

// cameraMime: format yang akan dikirim HP. Browser memakai format pertama yang
// disepakati. Kamera HP adalah satu-satunya video yang diterima agent.
func cameraMime(pc *webrtc.PeerConnection) string {
	for _, tr := range pc.GetTransceivers() {
		if tr.Kind() != webrtc.RTPCodecTypeVideo || tr.Direction() != webrtc.RTPTransceiverDirectionRecvonly || tr.Receiver() == nil {
			continue
		}
		for _, codec := range tr.Receiver().GetParameters().Codecs {
			if !strings.EqualFold(codec.MimeType, webrtc.MimeTypeRTX) {
				return codec.MimeType
			}
		}
	}
	return ""
}

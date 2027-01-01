package main

// Bagian agent yang sama di Linux dan Windows: port HTTP viewer, WebRTC,
// capture, dan (opsional) relay.

import (
	"context"
	"crypto/tls"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
)

// listenViewer membuka port viewer. "tailscale:8090" = hanya di alamat
// Tailscale komputer ini (tsOnly=true).
func listenViewer(addr string) (ln net.Listener, tsOnly bool, err error) {
	listenAddr, tsOnly, err := resolveListenAddr(addr)
	if err != nil {
		return nil, tsOnly, err
	}
	ln, err = net.Listen("tcp", listenAddr)
	return ln, tsOnly, err
}

type agentParams struct {
	ln        net.Listener
	tsOnly    bool
	access    *auth
	desk      desktop
	starter   encoderStarter
	bitrate   int // kbps
	fps       int
	relayURL  string
	relayKey  string
	audio     audioBackend                  // suara komputer & mic virtual; nil = tidak ada
	clip      clipboardBackend              // clipboard komputer; nil = tidak ada
	screen    screenSwitch                  // mematikan layar komputer; nil = tidak ada
	lock      screenLock                    // kunci layar komputer; nil = tidak ada
	noUnlock  bool                          // kuncinya tidak boleh dibuka dari viewer
	battery   batteryReader                 // baterai komputer; nil = tidak ada
	lan       lanCheck                      // apakah viewer satu Wi-Fi dengan komputer ini; nil = tidak diperiksa
	camera    cameraBackend                 // kamera virtual untuk kamera HP; nil = tidak ada
	onCamera  func(phone bool, app string)  // kamera HP dinyalakan atau dimatikan, dan aplikasi yang memakainya
	certDir   string                        // folder sertifikat HTTPS (self-signed); "" = tanpa HTTPS
	onViewers func(n int)                   // jumlah viewer berubah
	onConnect func(remote string)           // viewer baru tersambung (alamat IP-nya)
	onAV      func(listeners int, mic bool) // Suara/Mic dinyalakan atau dimatikan
	onScreen  func(off bool)                // layar komputer dimatikan atau menyala lagi
}

type viewerAgent struct {
	srv     *server
	capt    *Capturer
	httpSrv *http.Server
	ln      net.Listener
	cancel  context.CancelFunc
	// Served menerima hasil server HTTP kalau berhenti sendiri (error).
	Served chan error
}

func startViewerAgent(p agentParams) (*viewerAgent, error) {
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{
		MimeType:    webrtc.MimeTypeH264,
		ClockRate:   90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
	}, "video", "kcgdesk")
	if err != nil {
		return nil, err
	}
	capt, err := NewCapturer(p.desk, track, p.starter, p.bitrate, p.fps)
	if err != nil {
		return nil, err
	}
	capt.onViewers = p.onViewers
	api, probes, err := newWebRTCAPI(p.tsOnly)
	if err != nil {
		return nil, err
	}

	s := &server{auth: p.access, desk: p.desk, track: track, capt: capt,
		api: api, probes: probes, peers: map[string]*webrtc.PeerConnection{}, logouts: map[string]bool{},
		share: &sharing{p: p.desk, grace: 10 * time.Second}, onConnect: p.onConnect,
		chans: map[string]*webrtc.DataChannel{}, onAV: p.onAV, lock: p.lock, noUnlock: p.noUnlock,
		battery: p.battery, lan: p.lan}
	if err := s.setupAudio(p.audio); err != nil {
		return nil, err
	}
	if s.mic != nil {
		s.mic.Keep()
	}
	s.setupCamera(p.camera, p.onCamera)
	s.setupClipboard(p.clip)
	s.setupScreen(p.screen, p.onScreen)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /config", s.config)
	mux.HandleFunc("POST /offer", s.offer)
	mux.HandleFunc("POST /bye", s.bye)
	mux.HandleFunc("POST /unlock", s.unlock)

	ctx, cancel := context.WithCancel(context.Background())
	a := &viewerAgent{srv: s, capt: capt, cancel: cancel, ln: p.ln, Served: make(chan error, 1),
		httpSrv: &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}}
	// HTTP dan HTTPS di port yang sama (HTTPS dibutuhkan browser untuk mic).
	plain, secure := splitTLS(p.ln)
	serve := func(ln net.Listener) {
		if err := a.httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			select {
			case a.Served <- err:
			default:
			}
		}
	}
	go serve(plain)
	if cfg := viewerTLS(p.certDir, p.ln.Addr()); cfg != nil {
		go serve(tls.NewListener(secure, cfg))
	} else {
		secure.Close() // tanpa sertifikat: koneksi HTTPS ditolak
	}
	if p.relayURL != "" {
		go s.runRelay(ctx, p.relayURL, p.relayKey)
	}
	go s.batteryLoop(ctx.Done(), batteryTick)
	return a, nil
}

// Close menghentikan agent: port ditutup, semua viewer diputus, berbagi
// layar dimatikan, dan encoder berhenti.
func (a *viewerAgent) Close() {
	a.cancel()
	_ = a.httpSrv.Close()
	_ = a.ln.Close()
	a.srv.closeAllViewers()
	a.srv.share.Shutdown()
	a.capt.Stop()
	a.srv.stopAudio()
	if a.srv.cam != nil {
		a.srv.cam.Stop()
	}
}

// viewerTLS: konfigurasi HTTPS dengan sertifikat self-signed di certDir;
// nil kalau certDir kosong atau sertifikat gagal dibuat.
func viewerTLS(certDir string, addr net.Addr) *tls.Config {
	if certDir == "" {
		return nil
	}
	var ip net.IP
	if ta, ok := addr.(*net.TCPAddr); ok {
		ip = ta.IP
	}
	cfg, err := selfSignedTLS(certDir, ip)
	if err != nil {
		log.Printf("https: sertifikat gagal dibuat (%v); viewer hanya lewat http", err)
		return nil
	}
	return cfg
}

// AnnounceStop mengabari viewer bahwa berbagi layar dihentikan dari komputer
// ini, supaya HP menampilkan sebabnya, bukan sekadar "terputus".
func (a *viewerAgent) AnnounceStop() {
	if a.srv.broadcast(`{"t":"stopped"}`) > 0 {
		time.Sleep(300 * time.Millisecond) // beri waktu terkirim sebelum koneksi ditutup
	}
}

// DisconnectAll memutus semua viewer tanpa mematikan agent.
func (a *viewerAgent) DisconnectAll() { a.srv.closeAllViewers() }

// AnnounceLocked memutus semua viewer karena layar komputer dikunci.
func (a *viewerAgent) AnnounceLocked() { a.srv.announceLocked() }

// newWebRTCAPI: timeout ICE pendek, supaya viewer yang hilang tanpa pamit
// (Wi-Fi putus, HP dikunci) cepat dibersihkan dan encoder tidak jalan sia-sia.
// Setiap koneksinya diukur jaringannya, untuk kualitas otomatis.
func newWebRTCAPI(tsOnly bool, more ...func(*webrtc.SettingEngine)) (*webrtc.API, *probeFactory, error) {
	se := webrtc.SettingEngine{}
	se.SetICETimeouts(3*time.Second, 8*time.Second, time.Second)
	if tsOnly {
		// Video dan input juga hanya lewat Tailscale: tanpa ini WebRTC ikut
		// menawarkan alamat Wi-Fi komputer (192.168.x.x) ke viewer.
		se.SetInterfaceFilter(isTailscaleName)
		se.SetIPFilter(func(ip net.IP) bool { return tailscaleNet.Contains(ip) })
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled) // mDNS tidak lewat Tailscale
	}
	for _, f := range more {
		f(&se)
	}
	media, chain, probes := &webrtc.MediaEngine{}, &interceptor.Registry{}, &probeFactory{}
	if err := media.RegisterDefaultCodecs(); err != nil {
		return nil, nil, err
	}
	// Kerasnya suara di setiap paket mic, untuk penyangganya (micpacer.go).
	if err := media.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: audioLevelURI}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, nil, err
	}
	if err := probes.register(media, chain); err != nil {
		return nil, nil, err
	}
	return webrtc.NewAPI(webrtc.WithSettingEngine(se), webrtc.WithMediaEngine(media),
		webrtc.WithInterceptorRegistry(chain)), probes, nil
}

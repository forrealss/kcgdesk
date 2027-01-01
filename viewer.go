package main

// Satu koneksi WebRTC per viewer. Dipakai jalur LAN (HTTP langsung ke agent)
// maupun jalur relay (offer datang lewat WebSocket dari kcgdesk-relay di VPS).

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"

	"kcgdesk/web"
)

type server struct {
	auth      *auth
	desk      desktop
	track     *webrtc.TrackLocalStaticRTP
	capt      *Capturer
	api       *webrtc.API
	share     *sharing                      // sesi berbagi layar, dibuka hanya selama ada viewer
	onConnect func(remote string)           // viewer baru tersambung (untuk notifikasi di PC); boleh nil
	acap      *audioCapturer                // suara komputer ke viewer (audio.go); nil = tidak tersedia
	mic       *micRouter                    // mic HP ke mic virtual komputer; nil = tidak tersedia
	cam       *cameraRouter                 // kamera HP ke kamera virtual komputer (camera.go); nil = tidak tersedia
	onAV      func(listeners int, mic bool) // Suara/Mic dinyalakan atau dimatikan; boleh nil
	clip      clipboardBackend              // clipboard komputer (clipboard.go); nil = tidak tersedia
	screen    screenSwitch                  // mematikan layar komputer (screenoff.go); nil = tidak tersedia
	lock      screenLock                    // kunci layar komputer (lock.go); nil = tidak tersedia
	noUnlock  bool                          // pemilik komputer melarang kuncinya dibuka dari viewer
	battery   batteryReader                 // baterai komputer (battery.go); nil = tidak ada
	lan       lanCheck                      // apakah viewer satu Wi-Fi dengan komputer ini (lan.go); nil = tidak diperiksa
	probes    *probeFactory                 // pengukur jaringan per koneksi (network.go); nil = tidak diukur
	quality   qualityState                  // kualitas gambar yang berlaku (quality.go)

	mu       sync.Mutex
	peers    map[string]*webrtc.PeerConnection // id viewer -> koneksi, untuk bye
	logouts  map[string]bool                   // viewer yang menekan Keluar
	nets     map[string]*netProbe              // id viewer -> pengukur jaringannya
	chans    map[string]*webrtc.DataChannel    // id viewer -> data channel "input", untuk kabar Suara/Mic/clipboard
	lastClip *clipText                         // isi clipboard komputer terakhir, untuk viewer yang baru tersambung
	lastBatt *batteryInfo                      // keadaan baterai terakhir yang dibaca
}

// closeAllViewers memutus semua viewer, mis. saat layar dikunci. Viewer akan
// mencoba menyambung lagi sendiri.
func (s *server) closeAllViewers() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, pc := range s.peers {
		go pc.Close()
	}
}

// broadcast mengirim pesan ke data channel semua viewer; hasilnya jumlah viewer.
func (s *server) broadcast(msg string) int {
	s.mu.Lock()
	chans := make([]*webrtc.DataChannel, 0, len(s.chans))
	for _, dc := range s.chans {
		chans = append(chans, dc)
	}
	s.mu.Unlock()
	for _, dc := range chans {
		_ = dc.SendText(msg)
	}
	return len(chans)
}

// statusError membawa kode HTTP yang cocok untuk kesalahan dari newViewer.
type statusError struct {
	code int
	msg  string
}

func (e statusError) Error() string { return e.msg }

// authorize memeriksa token/password pada request; kalau gagal, langsung
// membalas 401 (salah) atau 429 (terlalu sering salah).
func (s *server) authorize(w http.ResponseWriter, r *http.Request) bool {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	ok, wait := s.auth.check(r.Header.Get("Authorization"), ip)
	if ok {
		return true
	}
	if wait > 0 {
		http.Error(w, fmt.Sprintf("terlalu sering salah; coba lagi dalam %d detik", int(wait.Seconds())+1), http.StatusTooManyRequests)
		return false
	}
	log.Printf("viewer %s: %s salah", r.RemoteAddr, s.auth.secretName())
	http.Error(w, s.auth.secretName()+" salah", http.StatusUnauthorized)
	return false
}

type viewer struct {
	mu      sync.Mutex
	started bool
	done    bool
	hidden  bool // tetap tersambung, tapi sedang tidak melihat layar (pesan "view")
}

// newViewer membuat koneksi WebRTC dari offer SDP browser, lalu mengembalikan
// answer (kandidat ICE sudah lengkap, tanpa trickle) dan id viewer untuk bye.
// ice berisi server STUN/TURN; kosong untuk jalur LAN. hidden: viewer ini belum
// mau melihat layar (mis. HP yang sedang jadi kamera menyambung ulang).
func (s *server) newViewer(offerSDP string, ice []webrtc.ICEServer, who string, hidden bool) (string, string, error) {
	// Buka berbagi layar (kalau belum) sebelum menjawab, supaya kegagalan
	// (layar terkunci, izin perlu disetujui ulang) langsung tampil di viewer.
	if err := s.share.Acquire(); err != nil {
		log.Printf("viewer %s: berbagi layar gagal: %v", who, err)
		return "", "", statusError{http.StatusServiceUnavailable, err.Error()}
	}
	var releaseOnce sync.Once
	release := func(now bool) {
		releaseOnce.Do(func() {
			if now {
				s.share.ReleaseNow() // viewer menekan Keluar: berbagi layar langsung mati
			} else {
				s.share.Release()
			}
		})
	}

	pc, probe, err := s.probes.newPeer(s.api, webrtc.Configuration{ICEServers: ice})
	if err != nil {
		release(false)
		return "", "", statusError{http.StatusInternalServerError, err.Error()}
	}
	idBytes := make([]byte, 16)
	_, _ = rand.Read(idBytes)
	id := hex.EncodeToString(idBytes)

	sender, err := pc.AddTrack(s.track)
	if err != nil {
		_ = pc.Close()
		release(false)
		return "", "", statusError{http.StatusInternalServerError, err.Error()}
	}
	go s.readScreenRTCP(sender)

	// Suara (track Opus bersama) dan mic HP, kalau komputer ini mendukung dan
	// browser menawarkan baris audio. Keduanya baru mengalir setelah
	// dinyalakan dari viewer (pesan "audio"/"mic" di data channel).
	audioLine := strings.Contains(offerSDP, "m=audio")
	canAudio, canMic := audioLine && s.acap != nil, audioLine && s.mic != nil
	if canAudio {
		dir := webrtc.RTPTransceiverDirectionSendonly
		if canMic {
			dir = webrtc.RTPTransceiverDirectionSendrecv
		}
		tr, err := pc.AddTransceiverFromTrack(s.acap.track, webrtc.RTPTransceiverInit{Direction: dir})
		if err != nil {
			_ = pc.Close()
			release(false)
			return "", "", statusError{http.StatusInternalServerError, err.Error()}
		}
		go drainRTCP(tr.Sender().Read)
	}
	// Kamera HP: baris video kedua di offer, hanya dari HP ke sini. Seperti mic,
	// gambarnya baru mengalir setelah dinyalakan dari HP (pesan "cam").
	canCam := s.cam != nil && strings.Count(offerSDP, "m=video") > 1
	var camKeyframe atomic.Pointer[func()]
	if canMic || canCam {
		pc.OnTrack(func(t *webrtc.TrackRemote, r *webrtc.RTPReceiver) {
			go drainRTCP(r.Read)
			if t.Kind() == webrtc.RTPCodecTypeVideo {
				if canCam {
					s.readCamera(id, pc, t, func(ask func()) { camKeyframe.Store(&ask); ask() })
				}
				return
			}
			if !canMic {
				return
			}
			pt, level := uint8(t.PayloadType()), audioLevel(r)
			for {
				p, _, err := t.ReadRTP()
				if err != nil {
					return
				}
				if p.PayloadType == pt { // hanya Opus yang dinegosiasikan
					s.mic.Write(id, p, level(p))
				}
			}
		})
	}

	v := &viewer{hidden: hidden}
	// setView: viewer ini berhenti atau mulai lagi melihat layar. Selama tidak
	// melihat, layarnya tidak dikirim (hemat kuota HP) dan jaringannya tidak ikut
	// menentukan kualitas.
	setView := func(on bool) {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.done || v.hidden == !on {
			return
		}
		var track webrtc.TrackLocal
		if on {
			track = s.track
		}
		if err := sender.ReplaceTrack(track); err != nil {
			log.Printf("viewer %s: kiriman layar tidak bisa diubah: %v", who, err)
			return
		}
		v.hidden = !on
		s.measure(id, probe, on)
		if !v.started {
			return
		}
		if on {
			s.capt.Show()
			s.capt.NeedKey() // encodernya bisa sudah jalan untuk viewer lain
		} else {
			s.capt.Hide()
		}
	}

	input := newInputHandler(s.desk)
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != "input" {
			return
		}
		// ukuran layar asli (untuk skala scroll), OS (untuk teks & pintasan),
		// dan fitur yang tersedia: Suara/Mic, clipboard, layar mati, kunci
		dc.OnOpen(func() {
			s.mu.Lock()
			if s.peers[id] != nil {
				if s.chans == nil {
					s.chans = map[string]*webrtc.DataChannel{}
				}
				s.chans[id] = dc
			}
			s.mu.Unlock()
			v.mu.Lock()
			if v.hidden { // selama negosiasi tracknya harus ada; baru sekarang bisa dilepas
				_ = sender.ReplaceTrack(nil)
			}
			v.mu.Unlock()
			st := s.desk.CurrentStream()
			clipOK, clipWhy := s.clipCaps()
			size, _ := json.Marshal(struct {
				T       string `json:"t"`
				W       int32  `json:"w"`
				H       int32  `json:"h"`
				OS      string `json:"os"`
				Audio   bool   `json:"audio"`
				Mic     bool   `json:"mic"`
				Clip    bool   `json:"clip"`
				ClipWhy string `json:"clipwhy,omitempty"`
				Screen  bool   `json:"screen"`
				Lock    bool   `json:"lock"`
				Unlock  bool   `json:"unlock"`
			}{"size", st.Width, st.Height, runtime.GOOS, canAudio, canMic, clipOK, clipWhy,
				s.screen != nil, s.lock != nil, s.canUnlock()})
			_ = dc.SendText(string(size))
			if s.screen != nil {
				_ = dc.SendText(screenMessage(s.screen.Off(), s.screen.LockTouch(), "", ""))
			}
			s.sendBattery(func(msg string) { _ = dc.SendText(msg) })
			s.sendLastClip(dc)
			s.clipWatch()
		})
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			if string(m.Data) == `{"t":"ping"}` { // HP mengukur antrean kirimannya (kamera)
				_ = dc.SendText(`{"t":"pong"}`)
				return
			}
			if want, ok := qualityRequest(m.Data); ok {
				s.setQuality(id, want)
				return
			}
			if kind, on, lite, ok := avRequest(m.Data); ok {
				s.setAV(id, who, kind, on, lite, dc)
				return
			}
			if text, paste, ok := clipRequest(m.Data); ok {
				// goroutine: menunggu sebentar sebelum Ctrl+V
				go s.setClip(who, text, paste, func(msg string) { _ = dc.SendText(msg) })
				return
			}
			if off, lock, ok := screenRequest(m.Data); ok {
				go s.setScreen(who, off, lock, func(msg string) { _ = dc.SendText(msg) })
				return
			}
			if kind, on, ok := camRequest(m.Data); ok {
				if kind == "view" {
					setView(on)
					return
				}
				// Tidak di goroutine: nyala dan mati harus berurutan.
				s.setCamera(who, cameraFeed{id: id, mime: cameraMime(pc), keyframe: func() {
					if ask := camKeyframe.Load(); ask != nil {
						(*ask)()
					}
				}}, on, func(msg string) { _ = dc.SendText(msg) })
				return
			}
			if lockRequest(m.Data) {
				go s.setLock(who, func(msg string) { _ = dc.SendText(msg) })
				return
			}
			input.handle(m.Data)
		})
		dc.OnClose(func() { // browser menutup koneksi: lepas tombol, akhiri sesi viewer
			input.releaseAll()
			go pc.Close()
		})
	})

	s.mu.Lock()
	s.peers[id] = pc
	s.mu.Unlock()
	if probe != nil {
		probe.onReport = s.autoStep
		s.measure(id, probe, !hidden)
	}
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("viewer %s: %s", who, st)
		v.mu.Lock()
		defer v.mu.Unlock()
		switch st {
		case webrtc.PeerConnectionStateConnected:
			if !v.started && !v.done {
				v.started = true
				if v.hidden {
					s.capt.change(1, 1)
				} else {
					s.capt.Acquire()
					s.capt.NeedKey()
				}
				if s.onConnect != nil {
					host, _, err := net.SplitHostPort(who)
					if err != nil {
						host = who
					}
					go s.onConnect(host)
				}
			}
		case webrtc.PeerConnectionStateFailed:
			go pc.Close()
		case webrtc.PeerConnectionStateClosed:
			if !v.done {
				v.done = true
				s.mu.Lock()
				delete(s.peers, id)
				delete(s.nets, id)
				s.mu.Unlock()
				input.releaseAll()
				s.dropAV(id)
				if s.cam != nil {
					s.cam.Off(id)
				}
				s.leaveAuto(id)
				s.clipWatch()
				if v.started && v.hidden {
					s.capt.change(-1, -1)
				} else if v.started {
					s.capt.Release()
				}
				s.mu.Lock()
				logout := s.logouts[id]
				delete(s.logouts, id)
				s.mu.Unlock()
				release(logout) // viewer terakhir pergi -> berbagi layar ditutup (langsung kalau Keluar)
			}
		}
	})
	time.AfterFunc(30*time.Second, func() { // bersihkan offer yang tidak pernah tersambung
		if pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
			_ = pc.Close()
		}
	})

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offerSDP}); err != nil {
		_ = pc.Close()
		return "", "", statusError{http.StatusBadRequest, "SDP: " + err.Error()}
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		_ = pc.Close()
		return "", "", statusError{http.StatusBadRequest, "browser tidak menawarkan H.264? " + err.Error()}
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		_ = pc.Close()
		return "", "", statusError{http.StatusInternalServerError, err.Error()}
	}
	select {
	case <-gathered:
	case <-time.After(5 * time.Second):
	}
	return monoMic(pc.LocalDescription().SDP), id, nil
}

// readScreenRTCP membaca laporan browser tentang video layar. Browser meminta
// gambar utuh kalau ada paket yang tidak juga sampai walau sudah dikirim ulang.
func (s *server) readScreenRTCP(sender *webrtc.RTPSender) {
	for {
		pkts, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		for _, p := range pkts {
			switch p.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				s.capt.NeedKey()
			}
		}
	}
}

// closeViewer menutup koneksi viewer berdasarkan id (dari bye). id acak
// 128-bit dan hanya diketahui viewer yang lolos token, jadi cukup sebagai bukti.
// logout=true: viewer menekan Keluar, jadi berbagi layar ditutup tanpa jeda.
func (s *server) closeViewer(id string, logout bool) {
	s.mu.Lock()
	pc := s.peers[id]
	if pc != nil && logout {
		s.logouts[id] = true
	}
	s.mu.Unlock()
	if pc != nil {
		go pc.Close()
	}
}

// ---------- HTTP (jalur LAN) ----------

func (s *server) index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(web.Index)
}

// config memberi daftar server ICE ke viewer (di LAN tidak perlu STUN/TURN), dan
// apakah komputernya sedang terkunci (lock.go).
func (s *server) config(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.viewerConfig())
}

func (s *server) offer(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r) {
		return
	}
	var offer struct {
		webrtc.SessionDescription
		View *bool  `json:"view"` // false = jangan kirim layar dulu
		Net  string `json:"net"`  // jenis jaringan menurut browser, untuk log
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&offer); err != nil || offer.Type != webrtc.SDPTypeOffer {
		http.Error(w, "offer tidak valid", http.StatusBadRequest)
		return
	}
	sdp, id, err := s.newViewer(offer.SDP, nil, r.RemoteAddr, offer.View != nil && !*offer.View)
	if err != nil {
		code := http.StatusInternalServerError
		var se statusError
		if errors.As(err, &se) {
			code = se.code
		}
		http.Error(w, err.Error(), code)
		return
	}
	lan := s.onLAN(r.RemoteAddr)
	if lan != nil {
		log.Printf("viewer %s: %s; menurut browsernya: %s", r.RemoteAddr, lanText(*lan), netName(offer.Net))
		go s.watchLAN(id, r.RemoteAddr, lan)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Type string `json:"type"`
		SDP  string `json:"sdp"`
		ID   string `json:"id"`            // dipakai viewer untuk bye saat tab ditutup
		LAN  *bool  `json:"lan,omitempty"` // satu Wi-Fi dengan komputer ini (lan.go)
	}{"answer", sdp, id, lan})
}

// bye dipanggil viewer lewat navigator.sendBeacon saat tab ditutup/di-reload,
// atau saat tombol Keluar ditekan (logout=1). Tanpa ini agent baru tahu
// setelah timeout ICE.
func (s *server) bye(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.closeViewer(q.Get("id"), q.Get("logout") == "1")
	w.WriteHeader(http.StatusNoContent)
}

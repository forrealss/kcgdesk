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
	"sync"
	"time"

	"github.com/pion/webrtc/v4"

	"kcgdesk/web"
)

type server struct {
	auth      *auth
	desk      desktop
	track     *webrtc.TrackLocalStaticRTP
	capt      *Capturer
	api       *webrtc.API
	share     *sharing            // sesi berbagi layar, dibuka hanya selama ada viewer
	onConnect func(remote string) // viewer baru tersambung (untuk notifikasi di PC); boleh nil

	mu      sync.Mutex
	peers   map[string]*webrtc.PeerConnection // id viewer -> koneksi, untuk bye
	logouts map[string]bool                   // viewer yang menekan Keluar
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
}

// newViewer membuat koneksi WebRTC dari offer SDP browser, lalu mengembalikan
// answer (kandidat ICE sudah lengkap, tanpa trickle) dan id viewer untuk bye.
// ice berisi server STUN/TURN; kosong untuk jalur LAN.
func (s *server) newViewer(offerSDP string, ice []webrtc.ICEServer, who string) (string, string, error) {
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

	pc, err := s.api.NewPeerConnection(webrtc.Configuration{ICEServers: ice})
	if err != nil {
		release(false)
		return "", "", statusError{http.StatusInternalServerError, err.Error()}
	}
	sender, err := pc.AddTrack(s.track)
	if err != nil {
		_ = pc.Close()
		release(false)
		return "", "", statusError{http.StatusInternalServerError, err.Error()}
	}
	go func() { // RTCP (NACK, laporan) harus dibaca supaya interceptor jalan
		buf := make([]byte, 1500)
		for {
			if _, _, err := sender.Read(buf); err != nil {
				return
			}
		}
	}()

	input := newInputHandler(s.desk)
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != "input" {
			return
		}
		dc.OnOpen(func() { // ukuran layar asli (untuk skala scroll) dan OS (untuk teks & pintasan)
			st := s.desk.CurrentStream()
			_ = dc.SendText(fmt.Sprintf(`{"t":"size","w":%d,"h":%d,"os":%q}`, st.Width, st.Height, runtime.GOOS))
		})
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			if name, ok := qualityRequest(m.Data); ok {
				s.setQuality(name, dc)
				return
			}
			input.handle(m.Data)
		})
		dc.OnClose(func() { // browser menutup koneksi: lepas tombol, akhiri sesi viewer
			input.releaseAll()
			go pc.Close()
		})
	})

	idBytes := make([]byte, 16)
	_, _ = rand.Read(idBytes)
	id := hex.EncodeToString(idBytes)
	s.mu.Lock()
	s.peers[id] = pc
	s.mu.Unlock()
	v := &viewer{}
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("viewer %s: %s", who, st)
		v.mu.Lock()
		defer v.mu.Unlock()
		switch st {
		case webrtc.PeerConnectionStateConnected:
			if !v.started && !v.done {
				v.started = true
				s.capt.Acquire()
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
				s.mu.Unlock()
				input.releaseAll()
				if v.started {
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
	return pc.LocalDescription().SDP, id, nil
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

// config memberi daftar server ICE ke viewer. Di LAN tidak perlu STUN/TURN.
func (s *server) config(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"iceServers":[]}`)
}

func (s *server) offer(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r) {
		return
	}
	var offer webrtc.SessionDescription
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&offer); err != nil || offer.Type != webrtc.SDPTypeOffer {
		http.Error(w, "offer tidak valid", http.StatusBadRequest)
		return
	}
	sdp, id, err := s.newViewer(offer.SDP, nil, r.RemoteAddr)
	if err != nil {
		code := http.StatusInternalServerError
		var se statusError
		if errors.As(err, &se) {
			code = se.code
		}
		http.Error(w, err.Error(), code)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Type string `json:"type"`
		SDP  string `json:"sdp"`
		ID   string `json:"id"` // dipakai viewer untuk bye saat tab ditutup
	}{"answer", sdp, id})
}

// bye dipanggil viewer lewat navigator.sendBeacon saat tab ditutup/di-reload,
// atau saat tombol Keluar ditekan (logout=1). Tanpa ini agent baru tahu
// setelah timeout ICE.
func (s *server) bye(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.closeViewer(q.Get("id"), q.Get("logout") == "1")
	w.WriteHeader(http.StatusNoContent)
}

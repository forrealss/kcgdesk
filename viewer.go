package main

// Satu koneksi WebRTC per viewer. Dipakai jalur LAN (HTTP langsung ke agent)
// maupun jalur relay (offer datang lewat WebSocket dari desk-relay di VPS).

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"

	"desk/web"
)

type server struct {
	token  string
	portal *Portal
	track  *webrtc.TrackLocalStaticRTP
	capt   *Capturer
	api    *webrtc.API

	mu    sync.Mutex
	peers map[string]*webrtc.PeerConnection // id viewer -> koneksi, untuk bye
}

// statusError membawa kode HTTP yang cocok untuk kesalahan dari newViewer.
type statusError struct {
	code int
	msg  string
}

func (e statusError) Error() string { return e.msg }

func (s *server) checkAuth(header string) bool {
	got := strings.TrimPrefix(header, "Bearer ")
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1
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
	pc, err := s.api.NewPeerConnection(webrtc.Configuration{ICEServers: ice})
	if err != nil {
		return "", "", statusError{http.StatusInternalServerError, err.Error()}
	}
	sender, err := pc.AddTrack(s.track)
	if err != nil {
		_ = pc.Close()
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

	input := newInputHandler(s.portal)
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != "input" {
			return
		}
		dc.OnMessage(func(m webrtc.DataChannelMessage) { input.handle(m.Data) })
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
func (s *server) closeViewer(id string) {
	s.mu.Lock()
	pc := s.peers[id]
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
	if !s.checkAuth(r.Header.Get("Authorization")) {
		unauthorized(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"iceServers":[]}`)
}

func (s *server) offer(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(r.Header.Get("Authorization")) {
		unauthorized(w, r)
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

// bye dipanggil viewer lewat navigator.sendBeacon saat tab ditutup/di-reload.
// Tanpa ini agent baru tahu setelah timeout ICE.
func (s *server) bye(w http.ResponseWriter, r *http.Request) {
	s.closeViewer(r.URL.Query().Get("id"))
	w.WriteHeader(http.StatusNoContent)
}

func unauthorized(w http.ResponseWriter, r *http.Request) {
	log.Printf("viewer %s: token salah", r.RemoteAddr)
	http.Error(w, "token salah", http.StatusUnauthorized)
}

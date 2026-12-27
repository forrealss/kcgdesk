package main

// Kunci komputer dari HP, dan membukanya lagi dengan password kcgdesk.
//
// Selama terkunci GNOME menutup semua sesi berbagi layar, jadi viewer selalu
// terputus. Karena itu keadaan terkunci dan permintaan membukanya lewat HTTP:
//   - GET /config memberi tahu viewer bahwa komputernya terkunci;
//   - POST /unlock membuka kuncinya. Password-nya diperiksa seperti saat masuk,
//     termasuk pembatasan tebakan, dan viewer memintanya lagi, juga kalau
//     password sudah diingat di HP itu.
// Mengunci lewat data channel "input": {"t":"lock"}.
//
// Token (mode tanpa password) tidak bisa membuka kunci: QR atau bookmark yang
// terlihat orang lain sudah cukup untuk memakainya.

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/pion/webrtc/v4"
)

// screenLock: kunci layar komputer (screenoff.go di Linux).
type screenLock interface {
	Locked() bool
	Lock() error
	Unlock() error
	// TouchedAt: kapan komputer disentuh sampai terkunci; nol = bukan karena itu.
	TouchedAt() time.Time
}

// viewerConfig: jawaban GET /config.
type viewerConfig struct {
	ICEServers []webrtc.ICEServer `json:"iceServers"`
	Locked     bool               `json:"locked,omitempty"`
	Unlock     bool               `json:"unlock,omitempty"`  // kuncinya bisa dibuka dari viewer
	Touched    int64              `json:"touched,omitempty"` // terkunci karena disentuh, sejak (ms Unix)
	AV1        bool               `json:"av1,omitempty"`     // kamera HP boleh dikirim sebagai AV1 (camera_av1.go)
}

func (s *server) viewerConfig() viewerConfig {
	c := viewerConfig{ICEServers: []webrtc.ICEServer{}, AV1: s.cam != nil && s.cam.AV1()}
	if s.lock != nil && s.lock.Locked() {
		c.Locked, c.Unlock = true, s.canUnlock()
		if t := s.lock.TouchedAt(); !t.IsZero() {
			c.Touched = t.UnixMilli()
		}
	}
	return c
}

func (s *server) canUnlock() bool {
	return s.lock != nil && !s.noUnlock && s.auth != nil && s.auth.passwordMode()
}

// lockRequest mengenali {"t":"lock"} dari data channel.
func lockRequest(data []byte) bool {
	if !bytes.Contains(data, []byte(`"t":"lock"`)) {
		return false
	}
	var m struct {
		T string `json:"t"`
	}
	return json.Unmarshal(data, &m) == nil && m.T == "lock"
}

func lockFailed(why string) string {
	b, _ := json.Marshal(map[string]string{"t": "lock", "err": "Gagal dikunci: " + why})
	return string(b)
}

// setLock: viewer mengunci komputer. Kalau berhasil semua viewer terputus, jadi
// reply hanya dipakai untuk kegagalan.
func (s *server) setLock(who string, reply func(msg string)) {
	if s.lock == nil {
		reply(lockFailed("komputer ini belum bisa dikunci dari sini"))
		return
	}
	log.Printf("viewer %s: mengunci laptop", who)
	if err := s.lock.Lock(); err != nil {
		log.Printf("kunci: gagal: %v", err)
		reply(lockFailed(err.Error()))
		return
	}
	s.announceLocked()
}

// announceLocked memutus semua viewer karena komputer terkunci. Mereka dikabari
// dulu, supaya langsung menawarkan membuka kunci, bukan mengira koneksinya putus.
func (s *server) announceLocked() {
	if s.broadcast(`{"t":"locked"}`) > 0 {
		time.Sleep(300 * time.Millisecond) // beri waktu terkirim sebelum koneksi ditutup
	}
	s.closeAllViewers()
}

// unlock: POST /unlock dengan password di header Authorization.
func (s *server) unlock(w http.ResponseWriter, r *http.Request) {
	if !s.canUnlock() {
		http.Error(w, "kunci komputer ini hanya bisa dibuka di komputernya", http.StatusForbidden)
		return
	}
	if !s.authorize(w, r) {
		return
	}
	if err := s.lock.Unlock(); err != nil {
		log.Printf("viewer %s: gagal membuka kunci: %v", r.RemoteAddr, err)
		http.Error(w, "kunci gagal dibuka: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	log.Printf("viewer %s: membuka kunci laptop", r.RemoteAddr)
	w.WriteHeader(http.StatusNoContent)
}

package main

// Mode relay: agent membuka koneksi WebSocket KELUAR ke kcgdesk-relay di VPS.
// Browser terhubung ke relay lewat HTTPS, lalu relay meneruskan offer/answer
// WebRTC lewat koneksi ini. Karena koneksinya keluar dari laptop, tidak perlu
// IP publik atau port forwarding, dan tetap jalan di balik CGNAT.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/webrtc/v4"
)

// relayMsg adalah protokol agent <-> kcgdesk-relay (JSON per pesan WebSocket).
type relayMsg struct {
	Type       string             `json:"type"` // hello, offer, answer, bye
	ReqID      string             `json:"req,omitempty"`
	SDP        string             `json:"sdp,omitempty"`
	Viewer     string             `json:"viewer,omitempty"`
	Auth       string             `json:"auth,omitempty"`      // header Authorization dari browser
	From       string             `json:"from,omitempty"`      // IP browser menurut relay
	TokenHash  string             `json:"tokenHash,omitempty"` // sha256(token), relay tidak tahu token aslinya
	ICEServers []webrtc.ICEServer `json:"iceServers,omitempty"`
	Error      string             `json:"error,omitempty"`
}

// runRelay menjaga koneksi ke relay; kalau putus, menyambung lagi dengan jeda
// yang makin panjang (maks 30 detik).
func (s *server) runRelay(ctx context.Context, url, key string) {
	backoff := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := s.relayOnce(ctx, url, key)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		log.Printf("relay: terputus (%v), sambung lagi dalam %s", err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (s *server) relayOnce(ctx context.Context, url, key string) error {
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	c, _, err := websocket.Dial(dctx, url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + key}},
	})
	cancel()
	if err != nil {
		return err
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)

	var wmu sync.Mutex
	write := func(m relayMsg) error {
		wmu.Lock()
		defer wmu.Unlock()
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return wsjson.Write(wctx, c, m)
	}

	// Relay hanya menerima hash token: cukup untuk memeriksa viewer, tapi
	// token aslinya tidak pernah tersimpan di VPS.
	sum := sha256.Sum256([]byte(s.auth.token)) // mode relay hanya untuk mode token
	if err := write(relayMsg{Type: "hello", TokenHash: hex.EncodeToString(sum[:])}); err != nil {
		return err
	}
	log.Printf("relay: tersambung ke %s", url)

	// Ping berkala: koneksi mati cepat ketahuan, dan NAT/proxy tidak menutupnya.
	pctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-pctx.Done():
				return
			case <-t.C:
				cctx, cancel := context.WithTimeout(pctx, 10*time.Second)
				err := c.Ping(cctx)
				cancel()
				if err != nil {
					_ = c.CloseNow()
					return
				}
			}
		}
	}()

	for {
		var m relayMsg
		if err := wsjson.Read(ctx, c, &m); err != nil {
			return err
		}
		switch m.Type {
		case "offer":
			go func(m relayMsg) {
				reply := relayMsg{Type: "answer", ReqID: m.ReqID}
				// Token diperiksa lagi di sini (selain di relay): relay yang
				// dibobol tetap tidak bisa membuat viewer tanpa token asli.
				if ok, _ := s.auth.check(m.Auth, "relay "+m.From); !ok {
					log.Printf("viewer relay %s: token salah", m.From)
					reply.Error = "token salah"
				} else if sdp, id, err := s.newViewer(m.SDP, m.ICEServers, "relay "+m.From, false); err != nil {
					reply.Error = err.Error()
				} else {
					reply.SDP, reply.Viewer = sdp, id
				}
				if err := write(reply); err != nil {
					log.Printf("relay: gagal mengirim answer: %v", err)
				}
			}(m)
		case "bye":
			s.closeViewer(m.Viewer, false)
		}
	}
}

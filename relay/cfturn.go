package main

// TURN lewat Cloudflare Realtime: relay tidak menjalankan server TURN sendiri,
// tapi meminta kredensial sementara ke Cloudflare untuk setiap viewer/agent
// yang lolos cek token. VPS jadi tidak perlu membuka port UDP apa pun, dan
// viewer di jaringan yang memblokir UDP tetap bisa lewat TURN TLS port 443.
//
// Dokumentasi: https://developers.cloudflare.com/realtime/turn/generate-credentials/

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

// cfTURNAPI: alamat API Cloudflare; TURN key ID disambung di belakangnya.
var cfTURNAPI = "https://rtc.live.cloudflare.com/v1/turn/keys/"

// cfTURNTTL: masa berlaku kredensial, sama dengan TURN bawaan (2 jam).
const cfTURNTTL = 2 * time.Hour

var cfHTTP = &http.Client{Timeout: 8 * time.Second}

// cfFallback dipakai kalau API Cloudflare gagal: tanpa TURN, tapi STUN tetap
// ada sehingga koneksi langsung masih bisa.
var cfFallback = []iceServer{{URLs: []string{"stun:stun.cloudflare.com:3478"}}}

// cloudflareICE tidak pernah gagal: kalau API error, hasilnya STUN saja dan
// penyebabnya ditulis ke log.
func (r *relay) cloudflareICE(ctx context.Context) []iceServer {
	servers, err := r.fetchCloudflareICE(ctx)
	if err != nil {
		log.Printf("TURN Cloudflare: %v (sementara STUN saja)", err)
		return cfFallback
	}
	return servers
}

func (r *relay) fetchCloudflareICE(ctx context.Context) ([]iceServer, error) {
	body, _ := json.Marshal(map[string]int{"ttl": int(cfTURNTTL / time.Second)})
	url := cfTURNAPI + r.cfKeyID + "/credentials/generate-ice-servers"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+r.cfToken)
	req.Header.Set("Content-Type", "application/json")

	res, err := cfHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return nil, err
	}
	if res.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, fmt.Errorf("HTTP %d: %s", res.StatusCode, msg)
	}

	var out struct {
		ICEServers json.RawMessage `json:"iceServers"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("balasan bukan JSON: %w", err)
	}
	// Biasanya array; versi API lama mengirim satu objek saja.
	var list []iceServer
	if err := json.Unmarshal(out.ICEServers, &list); err != nil {
		var one iceServer
		if json.Unmarshal(out.ICEServers, &one) != nil {
			return nil, fmt.Errorf("format iceServers tidak dikenal: %w", err)
		}
		list = []iceServer{one}
	}

	// Buang URL port 53: browser tidak mengizinkannya, dan URL yang pasti
	// gagal hanya membuat ICE menunggu lebih lama.
	clean := list[:0]
	for _, s := range list {
		urls := s.URLs[:0]
		for _, u := range s.URLs {
			if !strings.Contains(u, ":53?") && !strings.HasSuffix(u, ":53") {
				urls = append(urls, u)
			}
		}
		if len(urls) > 0 {
			s.URLs = urls
			clean = append(clean, s)
		}
	}
	if len(clean) == 0 {
		return nil, errors.New("iceServers kosong")
	}
	return clean, nil
}

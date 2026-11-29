// kcgdesk-relay: server perantara di VPS untuk kcgdesk (mirip server AnyDesk/RustDesk).
//
//   - menyajikan viewer di https://<domain>/
//   - agent kcgdesk di laptop menyambung KELUAR ke wss://<domain>/agent, jadi
//     laptop tidak perlu IP publik atau port forwarding
//   - offer/answer WebRTC dari browser diteruskan lewat koneksi agent itu
//   - TURN bawaan: kalau HP dan laptop tidak bisa terhubung langsung (CGNAT),
//     video di-relay lewat VPS
//
// Relay tidak pernah tahu token viewer: agent hanya mengirim sha256(token).
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/turn/v4"
	"golang.org/x/crypto/acme/autocert"

	"kcgdesk/web"
)

type iceServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

// relayMsg: protokol agent <-> relay, sama dengan relay_client.go di agent.
type relayMsg struct {
	Type       string      `json:"type"` // hello, offer, answer, bye
	ReqID      string      `json:"req,omitempty"`
	SDP        string      `json:"sdp,omitempty"`
	Viewer     string      `json:"viewer,omitempty"`
	Auth       string      `json:"auth,omitempty"`
	From       string      `json:"from,omitempty"`
	TokenHash  string      `json:"tokenHash,omitempty"`
	ICEServers []iceServer `json:"iceServers,omitempty"`
	Error      string      `json:"error,omitempty"`
}

type relay struct {
	domain     string
	agentKey   string
	turnSecret string
	turnPort   int

	// Cloudflare Realtime TURN (cfturn.go). Kalau terisi, TURN bawaan mati.
	cfKeyID string
	cfToken string

	mu        sync.Mutex
	agent     *websocket.Conn
	tokenHash []byte
	pending   map[string]chan relayMsg // id permintaan offer -> penunggu answer
	wmu       sync.Mutex               // satu penulis per koneksi agent
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	domain := flag.String("domain", env("DESK_DOMAIN", ""), "domain relay, mis. kcgdesk.domainmu.com (wajib)")
	tlsMode := flag.String("tls", env("DESK_TLS", "auto"),
		"auto = HTTPS Let's Encrypt di :443 (+ :80); off = HTTP biasa di -listen, HTTPS diurus nginx/caddy")
	listen := flag.String("listen", env("DESK_LISTEN", "127.0.0.1:8080"), "alamat HTTP untuk -tls off")
	certDir := flag.String("cert-dir", env("DESK_CERT_DIR", "/var/lib/kcgdesk-relay/certs"), "cache sertifikat Let's Encrypt")
	publicIP := flag.String("public-ip", env("DESK_PUBLIC_IP", ""), "IP publik VPS untuk TURN (default: hasil DNS -domain)")
	turnPort := flag.Int("turn-port", 3478, "port TURN/STUN (UDP dan TCP)")
	turnMin := flag.Int("turn-min", 49160, "awal rentang port UDP relay TURN")
	turnMax := flag.Int("turn-max", 49200, "akhir rentang port UDP relay TURN")
	flag.Parse()

	key := os.Getenv("DESK_AGENT_KEY")
	if *domain == "" || len(key) < 16 {
		log.Fatal("wajib: -domain (atau DESK_DOMAIN) dan env DESK_AGENT_KEY minimal 16 karakter")
	}
	r := &relay{domain: *domain, agentKey: key, pending: map[string]chan relayMsg{},
		cfKeyID: os.Getenv("DESK_CF_TURN_KEY_ID"), cfToken: os.Getenv("DESK_CF_TURN_TOKEN")}

	switch {
	case r.cfKeyID != "" && r.cfToken != "":
		// TURN Cloudflare: tidak butuh IP publik maupun port UDP di VPS.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := r.fetchCloudflareICE(ctx)
		cancel()
		if err != nil {
			log.Fatalf("TURN Cloudflare tidak bisa dipakai, cek DESK_CF_TURN_KEY_ID/DESK_CF_TURN_TOKEN: %v", err)
		}
		log.Printf("TURN: Cloudflare Realtime (key %s), TURN bawaan tidak dijalankan", r.cfKeyID)
	case r.cfKeyID != "" || r.cfToken != "":
		log.Fatal("DESK_CF_TURN_KEY_ID dan DESK_CF_TURN_TOKEN harus diisi berdua")
	default:
		ip := net.ParseIP(*publicIP).To4()
		if ip == nil {
			ip = resolveIPv4(*domain)
		}
		if ip == nil {
			log.Fatalf("IP publik tidak diketahui: isi -public-ip atau pastikan DNS %s sudah mengarah ke VPS", *domain)
		}
		secret := make([]byte, 32)
		_, _ = rand.Read(secret)
		r.turnSecret, r.turnPort = hex.EncodeToString(secret), *turnPort
		if err := startTURN(ip, *turnPort, *turnMin, *turnMax, *domain, r.turnSecret); err != nil {
			log.Fatalf("TURN: %v", err)
		}
		log.Printf("TURN di :%d (UDP+TCP), alamat relay %s port %d-%d", *turnPort, ip, *turnMin, *turnMax)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", r.index)
	mux.HandleFunc("GET /config", r.config)
	mux.HandleFunc("POST /offer", r.offer)
	mux.HandleFunc("POST /bye", r.bye)
	mux.HandleFunc("GET /agent", r.agentWS)

	switch *tlsMode {
	case "off":
		log.Printf("HTTP di %s (HTTPS diurus reverse proxy)", *listen)
		srv := &http.Server{Addr: *listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		log.Fatal(srv.ListenAndServe())
	case "auto":
		// Dengan mode ini relay mendaftar ke Let's Encrypt dan menyetujui
		// Subscriber Agreement-nya atas nama pemilik domain.
		m := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(*domain),
			Cache:      autocert.DirCache(*certDir),
		}
		go func() { // :80 untuk verifikasi Let's Encrypt + alihkan http -> https
			log.Fatal((&http.Server{Addr: ":80", Handler: m.HTTPHandler(nil), ReadHeaderTimeout: 10 * time.Second}).ListenAndServe())
		}()
		log.Printf("HTTPS di https://%s/", *domain)
		srv := &http.Server{Addr: ":443", Handler: mux, TLSConfig: m.TLSConfig(), ReadHeaderTimeout: 10 * time.Second}
		log.Fatal(srv.ListenAndServeTLS("", ""))
	default:
		log.Fatal("-tls harus auto atau off")
	}
}

func resolveIPv4(host string) net.IP {
	if ip := net.ParseIP(host); ip != nil {
		return ip.To4()
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return nil
	}
	for _, ip := range ips {
		if v4 := ip.To4(); v4 != nil {
			return v4
		}
	}
	return nil
}

// ---------- TURN ----------

func startTURN(publicIP net.IP, port, minPort, maxPort int, realm, secret string) error {
	udp, err := net.ListenPacket("udp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		return err
	}
	tcp, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		return err
	}
	gen := func() turn.RelayAddressGenerator {
		return &turn.RelayAddressGeneratorPortRange{
			RelayAddress: publicIP, Address: "0.0.0.0",
			MinPort: uint16(minPort), MaxPort: uint16(maxPort),
		}
	}
	// TURN yang sudah login tidak boleh dipakai menembus ke jaringan internal VPS.
	perm := func(_ net.Addr, peer net.IP) bool {
		if peer.Equal(publicIP) {
			return true // relay-ke-relay di server ini sendiri
		}
		return !(peer.IsLoopback() || peer.IsPrivate() || peer.IsLinkLocalUnicast() ||
			peer.IsUnspecified() || peer.IsMulticast())
	}
	_, err = turn.NewServer(turn.ServerConfig{
		Realm:       realm,
		AuthHandler: turn.LongTermTURNRESTAuthHandler(secret, nil),
		PacketConnConfigs: []turn.PacketConnConfig{
			{PacketConn: udp, RelayAddressGenerator: gen(), PermissionHandler: perm},
		},
		ListenerConfigs: []turn.ListenerConfig{
			{Listener: tcp, RelayAddressGenerator: gen(), PermissionHandler: perm},
		},
	})
	return err
}

// iceServers membuat kredensial TURN sementara (2 jam) untuk viewer/agent.
func (r *relay) iceServers(ctx context.Context, user string) []iceServer {
	if r.cfKeyID != "" {
		return r.cloudflareICE(ctx)
	}
	name, pass, err := turn.GenerateLongTermTURNRESTCredentials(r.turnSecret, user, 2*time.Hour)
	if err != nil {
		log.Printf("kredensial TURN: %v", err)
		return nil
	}
	hp := fmt.Sprintf("%s:%d", r.domain, r.turnPort)
	return []iceServer{
		{URLs: []string{"stun:" + hp}},
		{URLs: []string{"turn:" + hp + "?transport=udp", "turn:" + hp + "?transport=tcp"}, Username: name, Credential: pass},
	}
}

// ---------- HTTP untuk browser ----------

func clientIP(req *http.Request) string {
	host, _, _ := net.SplitHostPort(req.RemoteAddr)
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() { // di belakang nginx/caddy/Cloudflare Tunnel
		// Diisi Cloudflare sendiri; X-Forwarded-For bisa dipalsukan browser.
		if v := req.Header.Get("Cf-Connecting-Ip"); v != "" {
			return v
		}
		if v := req.Header.Get("X-Real-IP"); v != "" {
			return v
		}
		if v := req.Header.Get("X-Forwarded-For"); v != "" {
			return strings.TrimSpace(strings.Split(v, ",")[0])
		}
	}
	return host
}

// viewerAuth: token dicek dengan hash yang dikirim agent saat tersambung.
func (r *relay) viewerAuth(w http.ResponseWriter, req *http.Request) bool {
	r.mu.Lock()
	online, hash := r.agent != nil, r.tokenHash
	r.mu.Unlock()
	if !online {
		http.Error(w, "komputer sedang offline", http.StatusServiceUnavailable)
		return false
	}
	sum := sha256.Sum256([]byte(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")))
	if subtle.ConstantTimeCompare(sum[:], hash) != 1 {
		time.Sleep(300 * time.Millisecond) // perlambat tebak-tebakan token
		log.Printf("viewer %s: token salah", clientIP(req))
		http.Error(w, "token salah", http.StatusUnauthorized)
		return false
	}
	return true
}

func (r *relay) index(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(web.Index)
}

func (r *relay) config(w http.ResponseWriter, req *http.Request) {
	if !r.viewerAuth(w, req) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"iceServers": r.iceServers(req.Context(), "viewer")})
}

func (r *relay) offer(w http.ResponseWriter, req *http.Request) {
	if !r.viewerAuth(w, req) {
		return
	}
	var o struct {
		Type string `json:"type"`
		SDP  string `json:"sdp"`
	}
	if err := json.NewDecoder(io.LimitReader(req.Body, 64<<10)).Decode(&o); err != nil || o.Type != "offer" {
		http.Error(w, "offer tidak valid", http.StatusBadRequest)
		return
	}
	idb := make([]byte, 16)
	_, _ = rand.Read(idb)
	id := hex.EncodeToString(idb)
	ch := make(chan relayMsg, 1)
	r.mu.Lock()
	conn := r.agent
	if conn != nil {
		r.pending[id] = ch
	}
	r.mu.Unlock()
	if conn == nil {
		http.Error(w, "komputer sedang offline", http.StatusServiceUnavailable)
		return
	}
	defer func() {
		r.mu.Lock()
		delete(r.pending, id)
		r.mu.Unlock()
	}()

	msg := relayMsg{Type: "offer", ReqID: id, SDP: o.SDP, Auth: req.Header.Get("Authorization"),
		From: clientIP(req), ICEServers: r.iceServers(req.Context(), "agent")}
	if err := r.send(conn, msg); err != nil {
		http.Error(w, "gagal menghubungi komputer", http.StatusBadGateway)
		return
	}
	select {
	case ans := <-ch:
		if ans.Error != "" {
			code := http.StatusBadGateway
			if ans.Error == "token salah" {
				code = http.StatusUnauthorized
			}
			http.Error(w, ans.Error, code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"type": "answer", "sdp": ans.SDP, "id": ans.Viewer})
	case <-time.After(20 * time.Second):
		http.Error(w, "komputer tidak menjawab", http.StatusGatewayTimeout)
	case <-req.Context().Done():
	}
}

func (r *relay) bye(w http.ResponseWriter, req *http.Request) {
	id := req.URL.Query().Get("id")
	r.mu.Lock()
	conn := r.agent
	r.mu.Unlock()
	if conn != nil && len(id) == 32 {
		_ = r.send(conn, relayMsg{Type: "bye", Viewer: id})
	}
	w.WriteHeader(http.StatusNoContent)
}

func (r *relay) send(c *websocket.Conn, m relayMsg) error {
	r.wmu.Lock()
	defer r.wmu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return wsjson.Write(ctx, c, m)
}

// ---------- WebSocket untuk agent ----------

func (r *relay) agentWS(w http.ResponseWriter, req *http.Request) {
	got := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(got), []byte(r.agentKey)) != 1 {
		time.Sleep(500 * time.Millisecond)
		log.Printf("agent %s: kunci salah", clientIP(req))
		http.Error(w, "kunci agent salah", http.StatusUnauthorized)
		return
	}
	c, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hctx, hcancel := context.WithTimeout(ctx, 10*time.Second)
	var hello relayMsg
	err = wsjson.Read(hctx, c, &hello)
	hcancel()
	hash, herr := hex.DecodeString(hello.TokenHash)
	if err != nil || hello.Type != "hello" || herr != nil || len(hash) != sha256.Size {
		_ = c.Close(websocket.StatusPolicyViolation, "hello tidak valid")
		return
	}

	r.mu.Lock()
	old := r.agent
	r.agent, r.tokenHash = c, hash
	r.mu.Unlock()
	if old != nil {
		_ = old.CloseNow() // agent baru menggantikan yang lama
	}
	who := clientIP(req)
	log.Printf("agent tersambung dari %s", who)
	defer func() {
		r.mu.Lock()
		if r.agent == c {
			r.agent, r.tokenHash = nil, nil
			for id, ch := range r.pending {
				select {
				case ch <- relayMsg{Error: "komputer terputus"}:
				default:
				}
				delete(r.pending, id)
			}
		}
		r.mu.Unlock()
		log.Printf("agent %s terputus", who)
	}()

	go func() { // ping: agent yang hilang tanpa pamit (laptop tidur) cepat ketahuan
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
				err := c.Ping(pctx)
				pcancel()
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
			return
		}
		if m.Type != "answer" {
			continue
		}
		r.mu.Lock()
		ch := r.pending[m.ReqID]
		r.mu.Unlock()
		if ch != nil {
			select {
			case ch <- m:
			default:
			}
		}
	}
}

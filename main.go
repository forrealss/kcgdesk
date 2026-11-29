package main

// desk — remote desktop sederhana untuk Ubuntu Wayland.
// Agent ini jalan di sesi GNOME yang sudah login, lalu menyajikan viewer
// berbasis browser (WebRTC):
//   - di jaringan lokal: http://<ip>:8090/#token=...
//   - dari internet (opsional): lewat desk-relay di VPS, https://<domain>/#token=...

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pion/webrtc/v4"
)

func main() {
	addr := flag.String("addr", ":8090", "alamat HTTP untuk viewer di jaringan lokal")
	tokenFlag := flag.String("token", "", "token akses (default: $DESK_TOKEN, kalau kosong dibuat acak)")
	encoder := flag.String("encoder", "va", "encoder H.264: va (GPU) atau openh264 (CPU)")
	bitrate := flag.Int("bitrate", 8000, "bitrate video maksimum (kbps)")
	fps := flag.Int("fps", 30, "batas frame per detik (layar 144 Hz tidak perlu dikirim 144 fps)")
	reset := flag.Bool("reset", false, "lupakan izin tersimpan dan tampilkan dialog GNOME lagi")
	relayURL := flag.String("relay", os.Getenv("DESK_RELAY_URL"),
		"URL desk-relay di VPS, mis. wss://desk.domainmu.com/agent (kunci di env DESK_RELAY_KEY)")
	flag.Parse()
	log.SetFlags(log.Ltime)

	token := *tokenFlag
	if token == "" {
		token = os.Getenv("DESK_TOKEN")
	}
	if token == "" {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		token = hex.EncodeToString(b)
	}
	relayKey := os.Getenv("DESK_RELAY_KEY")
	if *relayURL != "" && relayKey == "" {
		log.Fatal("mode relay butuh env DESK_RELAY_KEY (sama dengan DESK_AGENT_KEY di VPS)")
	}

	cfgDir, err := os.UserConfigDir()
	if err != nil {
		log.Fatal(err)
	}
	tokenFile := filepath.Join(cfgDir, "desk", "restore_token")
	if *reset {
		_ = os.Remove(tokenFile)
	}
	portal, err := OpenPortal(tokenFile)
	if err != nil {
		log.Fatalf("portal: %v", err)
	}

	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{
		MimeType:    webrtc.MimeTypeH264,
		ClockRate:   90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
	}, "video", "desk")
	if err != nil {
		log.Fatal(err)
	}
	capt, err := NewCapturer(portal, track, *encoder, *bitrate, *fps)
	if err != nil {
		log.Fatal(err)
	}

	// Timeout ICE pendek: viewer yang hilang tanpa pamit (wifi putus, laptop
	// ditutup) cepat dibersihkan, jadi encoder tidak jalan sia-sia.
	se := webrtc.SettingEngine{}
	se.SetICETimeouts(3*time.Second, 8*time.Second, time.Second)
	s := &server{token: token, portal: portal, track: track, capt: capt,
		api: webrtc.NewAPI(webrtc.WithSettingEngine(se)), peers: map[string]*webrtc.PeerConnection{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /config", s.config)
	mux.HandleFunc("POST /offer", s.offer)
	mux.HandleFunc("POST /bye", s.bye)

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	httpSrv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if *relayURL != "" {
		go s.runRelay(ctx, *relayURL, relayKey)
	}
	printURLs(ln.Addr().(*net.TCPAddr), token, relayViewerURL(*relayURL))

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	code := 0
	select {
	case <-sig:
		log.Println("berhenti")
	case <-portal.Closed:
		capt.Stop()
		code = afterPortalClosed(portal, sig)
	}
	cancel()
	capt.Stop()
	portal.Close()
	os.Exit(code)
}

// afterPortalClosed menentukan kode keluar setelah GNOME menutup sesi:
//   - layar dikunci  -> GNOME menutup semua sesi remote. Tunggu dibuka, lalu
//     keluar 1 supaya systemd (Restart=on-failure) menyalakan ulang dan sesi
//     pulih tanpa dialog lewat restore token.
//   - user menekan Stop di indikator -> keluar 0, jangan dinyalakan ulang:
//     orang di depan layar berhak menghentikan remote.
func afterPortalClosed(p *Portal, sig <-chan os.Signal) int {
	time.Sleep(500 * time.Millisecond) // beri waktu status kunci layar ter-update
	if !p.ScreenLocked() {
		log.Println("berbagi layar dihentikan dari GNOME; agent berhenti (tidak dinyalakan ulang)")
		return 0
	}
	log.Println("layar terkunci, GNOME menutup sesi remote. Menunggu layar dibuka...")
	for p.ScreenLocked() {
		select {
		case <-sig:
			return 0
		case <-time.After(2 * time.Second):
		}
	}
	log.Println("layar sudah dibuka; keluar supaya systemd menyambung ulang")
	return 1
}

// relayViewerURL: wss://desk.domainmu.com/agent -> https://desk.domainmu.com/
func relayViewerURL(ws string) string {
	u, err := url.Parse(ws)
	if err != nil || ws == "" {
		return ""
	}
	switch u.Scheme {
	case "wss":
		u.Scheme = "https"
	case "ws":
		u.Scheme = "http"
	default:
		return ""
	}
	u.Path = strings.TrimSuffix(u.Path, "agent")
	if u.Path == "" {
		u.Path = "/"
	}
	u.RawQuery, u.Fragment = "", ""
	return u.String()
}

type endpoint struct{ link, label string }

func printURLs(a *net.TCPAddr, token, relayBase string) {
	var eps []endpoint
	if relayBase != "" {
		eps = append(eps, endpoint{relayBase + "#token=" + token, "internet, lewat relay"})
	}
	lan := func(host string) string { return fmt.Sprintf("http://%s:%d/#token=%s", host, a.Port, token) }
	if a.IP == nil || a.IP.IsUnspecified() {
		ifaces, _ := net.Interfaces()
		for _, ifc := range ifaces {
			if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || isVirtual(ifc.Name) {
				continue
			}
			addrs, _ := ifc.Addrs()
			for _, ad := range addrs {
				ipn, ok := ad.(*net.IPNet)
				if !ok || ipn.IP.To4() == nil {
					continue
				}
				label := "jaringan lokal, " + ifc.Name
				if isTailscale(ifc.Name, ipn.IP) {
					label = "Tailscale"
				}
				eps = append(eps, endpoint{lan(ipn.IP.String()), label})
			}
		}
	} else if !a.IP.IsLoopback() {
		eps = append(eps, endpoint{lan(a.IP.String()), "alamat ini"})
	}

	fmt.Println()
	fmt.Println("  desk siap. Buka salah satu alamat ini di browser:")
	for _, ep := range eps {
		fmt.Printf("    %s   (%s)\n", ep.link, ep.label)
	}
	fmt.Printf("    %s   (komputer ini)\n\n", lan("localhost"))
	for _, ep := range eps {
		fmt.Printf("  Scan dengan HP (%s):\n\n", ep.label)
		if err := printQR(os.Stdout, ep.link); err != nil {
			log.Printf("QR: %v", err)
		}
		fmt.Println()
	}
}

// Tailscale memberi tiap perangkat alamat 100.64.0.0/10 di antarmuka tailscale0.
var tailscaleNet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

func isTailscale(name string, ip net.IP) bool {
	return strings.HasPrefix(name, "tailscale") || tailscaleNet.Contains(ip)
}

func isVirtual(name string) bool {
	for _, p := range []string{"docker", "br-", "veth", "lxcbr", "virbr", "vmnet"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

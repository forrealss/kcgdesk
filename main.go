package main

// kcgdesk — remote desktop sederhana untuk Ubuntu Wayland.
// Agent ini jalan di sesi GNOME yang sudah login, lalu menyajikan viewer
// berbasis browser (WebRTC):
//   - di jaringan lokal: http://<ip>:8090/#token=...
//   - dari internet (opsional): lewat kcgdesk-relay di VPS, https://<domain>/#token=...

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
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

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

func main() {
	addr := flag.String("addr", ":8090", `alamat HTTP viewer; "tailscale:8090" = hanya bisa diakses lewat Tailscale`)
	tokenFlag := flag.String("token", "", "token akses (default: $DESK_TOKEN, kalau kosong dibuat acak)")
	encoder := flag.String("encoder", "va", "encoder H.264: va (GPU) atau openh264 (CPU)")
	bitrate := flag.Int("bitrate", 8000, "bitrate video maksimum (kbps)")
	fps := flag.Int("fps", 30, "batas frame per detik (layar 144 Hz tidak perlu dikirim 144 fps)")
	reset := flag.Bool("reset", false, "lupakan izin tersimpan dan tampilkan dialog GNOME lagi")
	relayURL := flag.String("relay", os.Getenv("DESK_RELAY_URL"),
		"URL kcgdesk-relay di VPS, mis. wss://kcgdesk.domainmu.com/agent (kunci di env DESK_RELAY_KEY)")
	setPass := flag.Bool("set-password", false, "atur password akses (disimpan sebagai hash di ~/.config/kcgdesk/env), lalu keluar")
	flag.Parse()
	log.SetFlags(log.Ltime)

	cfgDir, err := os.UserConfigDir()
	if err != nil {
		log.Fatal(err)
	}
	if *setPass {
		if err := setPassword(filepath.Join(cfgDir, "kcgdesk", "env"), os.Stdin); err != nil {
			fmt.Fprintln(os.Stderr, "Gagal:", err)
			os.Exit(1)
		}
		return
	}

	token := *tokenFlag
	if token == "" {
		token = os.Getenv("DESK_TOKEN")
	}
	if token == "" {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		token = hex.EncodeToString(b)
	}
	access, err := newAuth(token, os.Getenv("DESK_PASSWORD_HASH"))
	if err != nil {
		log.Fatal(err)
	}
	relayKey := os.Getenv("DESK_RELAY_KEY")
	if *relayURL != "" && relayKey == "" {
		log.Fatal("mode relay butuh env DESK_RELAY_KEY (sama dengan DESK_AGENT_KEY di VPS)")
	}
	if *relayURL != "" && access.passwordMode() {
		log.Fatal("mode relay belum mendukung password; pakai DESK_TOKEN untuk relay")
	}

	// Buka port lebih dulu: kalau gagal (mis. Tailscale belum aktif), keluar
	// sebelum sesi portal dibuat.
	listenAddr, tsOnly, err := resolveListenAddr(*addr)
	if err != nil {
		log.Fatal(err)
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		log.Fatal(err)
	}

	tokenFile := filepath.Join(cfgDir, "kcgdesk", "restore_token")
	if *reset {
		_ = os.Remove(tokenFile)
	}
	portal, err := NewPortal(tokenFile)
	if err != nil {
		log.Fatalf("portal: %v", err)
	}
	// Pastikan izin berbagi layar tersimpan & berlaku sekarang, selagi ada
	// orang di depan laptop. Setelah ini layar baru dibagikan saat ada yang
	// tersambung.
	if err := portal.Setup(); err != nil {
		log.Fatalf("portal: %v", err)
	}

	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{
		MimeType:    webrtc.MimeTypeH264,
		ClockRate:   90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
	}, "video", "kcgdesk")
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
	if tsOnly {
		// Video dan input juga hanya lewat Tailscale: tanpa ini WebRTC ikut
		// menawarkan alamat Wi-Fi laptop (192.168.x.x) ke viewer.
		se.SetInterfaceFilter(func(name string) bool { return strings.HasPrefix(name, "tailscale") })
		se.SetIPFilter(func(ip net.IP) bool { return tailscaleNet.Contains(ip) })
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled) // mDNS tidak lewat Tailscale
	}
	s := &server{auth: access, portal: portal, track: track, capt: capt,
		api: webrtc.NewAPI(webrtc.WithSettingEngine(se)), peers: map[string]*webrtc.PeerConnection{}, logouts: map[string]bool{},
		share: &sharing{p: portal, grace: 10 * time.Second}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /config", s.config)
	mux.HandleFunc("POST /offer", s.offer)
	mux.HandleFunc("POST /bye", s.bye)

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
	// Mode password: alamat dan QR tanpa rahasia, password diketik di viewer.
	linkSecret := "#token=" + token
	if access.passwordMode() {
		linkSecret = ""
	}
	eps := printURLs(ln.Addr().(*net.TCPAddr), linkSecret, relayViewerURL(*relayURL))

	// File status + QR untuk aplikasi kcgdesk di laptop (ui/kcgdesk-control.py).
	var status *statusFile
	if len(eps) > 0 {
		status = newStatusFile(eps[0].link, eps[0].label, access.passwordMode())
	}
	capt.onViewers = status.SetViewers
	portal.OnSharing = status.SetSharing

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
loop:
	for {
		select {
		case <-sig:
			log.Println("berhenti")
			break loop
		case <-portal.Closed:
			// GNOME menutup berbagi layar yang sedang aktif.
			time.Sleep(500 * time.Millisecond) // beri waktu status kunci layar ter-update
			if portal.ScreenLocked() {
				// Layar dikunci: semua sesi remote ditutup GNOME. kcgdesk tetap
				// jalan; viewer akan tersambung lagi setelah layar dibuka.
				log.Println("layar terkunci: berbagi layar dihentikan GNOME; viewer diputus sampai layar dibuka")
				s.closeAllViewers()
				continue
			}
			// Tombol Stop di indikator: hormati orang di depan laptop. Keluar
			// dengan kode 0 supaya systemd tidak menyalakan ulang.
			log.Println("berbagi layar dihentikan dari GNOME; kcgdesk berhenti (tidak dinyalakan ulang)")
			break loop
		}
	}
	cancel()
	s.closeAllViewers()
	capt.Stop()
	status.Remove()
	portal.Close()
	os.Exit(0)
}

// relayViewerURL: wss://kcgdesk.domainmu.com/agent -> https://kcgdesk.domainmu.com/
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

// printURLs mencetak alamat viewer beserta QR-nya. secret = "#token=..." di
// mode token, atau "" di mode password (alamat & QR tanpa rahasia).
func printURLs(a *net.TCPAddr, secret, relayBase string) []endpoint {
	var eps []endpoint
	if relayBase != "" {
		eps = append(eps, endpoint{relayBase + secret, "internet, lewat relay"})
	}
	lan := func(host string) string { return fmt.Sprintf("http://%s:%d/%s", host, a.Port, secret) }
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
		label := "alamat ini"
		if tailscaleNet.Contains(a.IP) {
			label = "Tailscale"
		}
		eps = append(eps, endpoint{lan(a.IP.String()), label})
	}

	fmt.Println()
	fmt.Println("  kcgdesk siap. Buka salah satu alamat ini di browser:")
	for _, ep := range eps {
		fmt.Printf("    %s   (%s)\n", ep.link, ep.label)
	}
	if a.IP == nil || a.IP.IsUnspecified() || a.IP.IsLoopback() {
		fmt.Printf("    %s   (komputer ini)\n", lan("localhost"))
	}
	if secret == "" {
		fmt.Println("  Mode password: alamat dan QR ini aman dibagikan; viewer akan meminta password.")
	}
	fmt.Println()
	for _, ep := range eps {
		fmt.Printf("  Scan dengan HP (%s):\n\n", ep.label)
		if err := printQR(os.Stdout, ep.link); err != nil {
			log.Printf("QR: %v", err)
		}
		fmt.Println()
	}
	return eps
}

// Tailscale memberi tiap perangkat alamat 100.64.0.0/10 di antarmuka tailscale0.
var tailscaleNet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

// resolveListenAddr mengganti host "tailscale" dengan alamat IPv4 Tailscale
// laptop. Kalau Tailscale belum aktif (mis. baru login), tunggu sampai 60 detik.
func resolveListenAddr(addr string) (string, bool, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", false, err
	}
	if host != "tailscale" {
		return addr, false, nil
	}
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(2 * time.Second) {
		if ip := tailscaleIPv4(); ip != nil {
			return net.JoinHostPort(ip.String(), port), true, nil
		}
		if time.Now().After(deadline) {
			return "", true, errors.New("Tailscale belum aktif (tailscale0 tidak punya alamat 100.x); jalankan: sudo tailscale up")
		}
	}
}

func tailscaleIPv4() net.IP {
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || !strings.HasPrefix(ifc.Name, "tailscale") {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && tailscaleNet.Contains(ipn.IP) {
				return ipn.IP.To4()
			}
		}
	}
	return nil
}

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

package main

// kcgdesk — remote desktop sederhana lewat browser (WebRTC).
// Agent jalan di sesi desktop yang sudah login, lalu menyajikan viewer:
//   - Linux (Ubuntu GNOME Wayland): main_linux.go, jalan sebagai layanan systemd --user
//   - Windows: main_windows.go, aplikasi di system tray
// Alamat viewer: http://<ip-tailscale>:8090/ (atau lewat kcgdesk-relay di VPS).

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
)

// version diisi saat build: go build -ldflags "-X main.version=0.2.0"
var version = "dev"

type options struct {
	addr, token, encoder string
	bitrate, fps         int
	reset                bool
	relayURL             string
	setPassword          bool
	autostart            bool
	stoppedNotice        string
}

func main() {
	var o options
	flag.StringVar(&o.addr, "addr", defaultAddr, `alamat HTTP viewer; "tailscale:8090" = hanya bisa diakses lewat Tailscale`)
	flag.StringVar(&o.token, "token", "", "token akses (default: $DESK_TOKEN, kalau kosong dibuat acak)")
	flag.StringVar(&o.encoder, "encoder", defaultEncoder, encoderHelp)
	flag.IntVar(&o.bitrate, "bitrate", 8000, "bitrate video maksimum (kbps)")
	flag.IntVar(&o.fps, "fps", 30, "batas frame per detik (layar 144 Hz tidak perlu dikirim 144 fps)")
	flag.BoolVar(&o.reset, "reset", false, "Linux: lupakan izin tersimpan dan tampilkan dialog GNOME lagi")
	flag.StringVar(&o.relayURL, "relay", os.Getenv("DESK_RELAY_URL"),
		"URL kcgdesk-relay di VPS, mis. wss://kcgdesk.domainmu.com/agent (kunci di env DESK_RELAY_KEY)")
	flag.BoolVar(&o.setPassword, "set-password", false, "atur password akses (disimpan sebagai hash di file env kcgdesk), lalu keluar")
	flag.BoolVar(&o.autostart, "autostart", false, "Windows: dijalankan otomatis saat login")
	flag.StringVar(&o.stoppedNotice, "stopped-notice", "",
		"Linux, dipakai kcgdesk sendiri: tampilkan notifikasi \"Nyalakan lagi\" untuk layanan ini")
	flag.Parse()
	run(o)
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

// viewerEndpoints: alamat viewer yang bisa dibuka. secret = "#token=..." di
// mode token, atau "" di mode password (alamat & QR tanpa rahasia).
func viewerEndpoints(a *net.TCPAddr, secret, relayBase string) []endpoint {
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
	return eps
}

// printEndpoints mencetak alamat viewer beserta QR-nya ke terminal.
func printEndpoints(eps []endpoint, a *net.TCPAddr, secret string) {
	fmt.Println()
	fmt.Println("  kcgdesk siap. Buka salah satu alamat ini di browser:")
	for _, ep := range eps {
		fmt.Printf("    %s   (%s)\n", ep.link, ep.label)
	}
	if a.IP == nil || a.IP.IsUnspecified() || a.IP.IsLoopback() {
		fmt.Printf("    http://localhost:%d/%s   (komputer ini)\n", a.Port, secret)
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
}

// Tailscale memberi tiap perangkat alamat 100.64.0.0/10 di antarmuka
// "tailscale0" (Linux) atau "Tailscale" (Windows).
var tailscaleNet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

var errNoTailscale = errors.New("Tailscale belum aktif (belum ada alamat 100.x); nyalakan dan login Tailscale dulu")

// resolveListenAddr mengganti host "tailscale" dengan alamat IPv4 Tailscale
// komputer ini. Kalau Tailscale belum aktif (mis. baru login), tunggu sampai 60 detik.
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
			return "", true, errNoTailscale
		}
	}
}

func tailscaleIPv4() net.IP {
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || !isTailscaleName(ifc.Name) {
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

// isTailscaleName: "tailscale0" di Linux, "Tailscale" di Windows.
func isTailscaleName(name string) bool {
	return strings.HasPrefix(strings.ToLower(name), "tailscale")
}

func isTailscale(name string, ip net.IP) bool {
	return isTailscaleName(name) || tailscaleNet.Contains(ip)
}

func isVirtual(name string) bool {
	for _, p := range []string{"docker", "br-", "veth", "lxcbr", "virbr", "vmnet"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

package main

// Apakah HP satu Wi-Fi dengan komputer ini?
//
// Kalau tidak, HP dianggap memakai kuota, dan semua yang hemat menyala sendiri
// (web/index.html, onQuota). Browser tidak bisa diandalkan untuk itu: hanya
// Chrome Android yang menyebut jenis jaringannya, dan selama ada VPN seperti
// Tailscale, jawabannya bisa keliru.
//
// Alamat Tailscale (100.x) tidak menunjukkan HP-nya di mana. Yang dilihat adalah
// alamat asli yang sedang dipakai Tailscale untuk sampai ke HP itu.

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/pion/webrtc/v4"
)

// lanCheck: apakah perangkat di alamat ip satu jaringan dengan komputer ini.
// known=false: tidak bisa dipastikan.
type lanCheck func(ip netip.Addr) (same, known bool)

func sameNetwork(ip netip.Addr) (same, known bool) {
	ip = ip.Unmap()
	if !tailscaleNet.Contains(ip.AsSlice()) {
		return nearby(ip, localPrefixes()), true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tailscale", "status", "--json")
	cmd.SysProcAttr = hiddenProc()
	out, err := cmd.Output()
	if err != nil {
		return false, false
	}
	path, ok := tailscalePath(out, ip)
	if !ok {
		return false, false
	}
	// Tanpa jalur langsung, datanya lewat relay Tailscale di internet.
	return path.IsValid() && nearby(path, localPrefixes()), true
}

// tailscalePath: alamat asli yang dipakai Tailscale untuk sampai ke perangkat ip,
// menurut "tailscale status --json"; tidak valid = belum ada jalur langsung.
// ok=false: perangkat itu tidak ada di sana.
func tailscalePath(status []byte, ip netip.Addr) (path netip.Addr, ok bool) {
	var st struct {
		Peer map[string]struct {
			TailscaleIPs []netip.Addr
			CurAddr      string
		}
	}
	if json.Unmarshal(status, &st) != nil {
		return path, false
	}
	for _, p := range st.Peer {
		if slices.Contains(p.TailscaleIPs, ip) {
			ap, _ := netip.ParseAddrPort(p.CurAddr)
			return ap.Addr().Unmap(), true
		}
	}
	return path, false
}

// nearby: alamat asli ip bisa dicapai tanpa lewat internet. mine: jaringan
// tempat komputer ini berada (di IPv6 semua perangkat punya alamat publik, jadi
// yang satu Wi-Fi dikenali dari awalannya).
func nearby(ip netip.Addr, mine []netip.Prefix) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return true
	}
	return slices.ContainsFunc(mine, func(p netip.Prefix) bool { return p.Contains(ip) })
}

func localPrefixes() (list []netip.Prefix) {
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || isTailscaleName(ifc.Name) {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				list = append(list, p.Masked())
			}
		}
	}
	return list
}

// lanEvery: Tailscale bisa baru menemukan jalur langsung beberapa detik setelah
// HP menyambung, dan HP bisa keluar dari Wi-Fi di tengah jalan.
var lanEvery = []time.Duration{3 * time.Second, 7 * time.Second, 20 * time.Second}

// onLAN: jawaban lanCheck untuk viewer di alamat who ("ip:port"); nil = tidak
// diketahui, mis. karena lewat relay.
func (s *server) onLAN(who string) *bool {
	ap, err := netip.ParseAddrPort(who)
	if err != nil || s.lan == nil {
		return nil
	}
	same, known := s.lan(ap.Addr())
	if !known {
		return nil
	}
	return &same
}

// watchLAN mengabari viewer id setiap jawabannya berubah, sampai ia pergi.
// was: jawaban yang sudah diterimanya.
func (s *server) watchLAN(id, who string, was *bool) {
	for i := 0; ; i++ {
		time.Sleep(lanEvery[min(i, len(lanEvery)-1)])
		s.mu.Lock()
		pc := s.peers[id]
		s.mu.Unlock()
		if pc == nil || pc.ConnectionState() == webrtc.PeerConnectionStateClosed {
			return
		}
		now := s.onLAN(who)
		if now != nil && !*now && was != nil && *was { // jalurnya bisa hanya sedang berganti
			time.Sleep(lanEvery[0])
			now = s.onLAN(who)
		}
		if now == nil || (was != nil && *was == *now) {
			continue
		}
		was = now
		log.Printf("viewer %s: %s", who, lanText(*now))
		b, _ := json.Marshal(struct {
			T   string `json:"t"`
			LAN bool   `json:"lan"`
		}{"net", *now})
		s.notify(id, string(b))
	}
}

// netName: jenis jaringan yang disebut browser ("wifi", "cellular", …), aman
// ditulis ke log.
func netName(s string) string {
	if s == "" || len(s) > 12 || strings.Trim(s, "abcdefghijklmnopqrstuvwxyz") != "" {
		return "tidak diketahui"
	}
	return s
}

func lanText(same bool) string {
	if same {
		return "satu Wi-Fi dengan komputer ini"
	}
	return "tidak satu Wi-Fi dengan komputer ini (mode hemat)"
}

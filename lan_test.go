package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestTailscalePath(t *testing.T) {
	status := []byte(`{"Self":{"TailscaleIPs":["100.101.102.103"]},"Peer":{
		"a":{"TailscaleIPs":["100.101.102.1","fd7a:115c:a1e0::1"],"CurAddr":"192.168.1.23:41641"},
		"b":{"TailscaleIPs":["100.101.102.2"],"CurAddr":"[2001:db8:5:6::9]:41641"},
		"c":{"TailscaleIPs":["100.101.102.3"],"CurAddr":"203.0.113.7:3478"},
		"d":{"TailscaleIPs":["100.101.102.4"],"CurAddr":"","Relay":"sin"}}}`)
	home := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("2001:db8:5:6::/64")}
	for ip, want := range map[string]struct {
		path string
		ok   bool
		near bool
	}{
		"100.101.102.1": {"192.168.1.23", true, true},    // satu Wi-Fi
		"100.101.102.2": {"2001:db8:5:6::9", true, true}, // satu Wi-Fi, lewat IPv6
		"100.101.102.3": {"203.0.113.7", true, false},    // data seluler
		"100.101.102.4": {"", true, false},               // lewat relay
		"100.101.102.9": {"", false, false},              // bukan perangkat yang dikenal
	} {
		path, ok := tailscalePath(status, netip.MustParseAddr(ip))
		if ok != want.ok || path.IsValid() != (want.path != "") || (path.IsValid() && path.String() != want.path) {
			t.Errorf("%s: %v %v", ip, path, ok)
		}
		if near := path.IsValid() && nearby(path, home); near != want.near {
			t.Errorf("%s: satu Wi-Fi = %v", ip, near)
		}
	}
	if nearby(netip.MustParseAddr("2001:db8:5:7::9"), home) {
		t.Error("IPv6 dengan awalan lain dianggap satu Wi-Fi")
	}
	if _, ok := tailscalePath([]byte("bukan json"), netip.MustParseAddr("100.101.102.1")); ok {
		t.Error("status rusak diterima")
	}
}

// Jawaban /offer menyebut apakah HP satu Wi-Fi, dan tidak menyebutnya kalau tidak
// tahu.
func TestOfferTellsLAN(t *testing.T) {
	desk := &fakeDesk{}
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}, "video", "kcgdesk")
	if err != nil {
		t.Fatal(err)
	}
	capt, _ := NewCapturer(desk, track, &videoSource{}, 1000, 30)
	defer capt.Stop()
	access, _ := newAuth("uji-lokal", "")
	s := &server{auth: access, desk: desk, track: track, capt: capt, api: loopbackAPI(), peers: map[string]*webrtc.PeerConnection{},
		logouts: map[string]bool{}, share: &sharing{p: desk, grace: time.Second}}
	client, err := loopbackAPI().NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _ = client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	offer, _ := client.CreateOffer(nil)
	gathered := webrtc.GatheringCompletePromise(client)
	_ = client.SetLocalDescription(offer)
	<-gathered
	sdp := client.LocalDescription().SDP
	for _, c := range []struct {
		lan  lanCheck
		want string
	}{
		{nil, ""},
		{func(netip.Addr) (bool, bool) { return false, false }, ""},
		{func(netip.Addr) (bool, bool) { return false, true }, `"lan":false`},
		{func(ip netip.Addr) (bool, bool) { return ip.String() == "100.101.102.5", true }, `"lan":true`},
	} {
		s.lan = c.lan
		body, _ := json.Marshal(map[string]any{"type": "offer", "sdp": sdp, "net": "wifi\nviewer palsu"})
		r := httptest.NewRequest("POST", "/offer", strings.NewReader(string(body)))
		r.RemoteAddr = "100.101.102.5:4000"
		r.Header.Set("Authorization", "Bearer uji-lokal")
		w := httptest.NewRecorder()
		s.offer(w, r)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), c.want) || (c.want == "") == strings.Contains(w.Body.String(), `"lan"`) {
			t.Errorf("mau %q: %d %.80s", c.want, w.Code, w.Body)
		}
		s.closeAllViewers()
	}
	for in, want := range map[string]string{"wifi": "wifi", "": "tidak diketahui", "wifi\nx": "tidak diketahui", strings.Repeat("a", 40): "tidak diketahui"} {
		if got := netName(in); got != want {
			t.Errorf("netName(%q) = %q", in, got)
		}
	}
}

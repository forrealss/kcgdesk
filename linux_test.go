//go:build linux

package main

import (
	"strings"
	"testing"
)

func TestGstPipelineBitrate(t *testing.T) {
	cases := []struct{ encoder, want, not string }{
		{"va", "rate-control=vbr bitrate=6400 target-percentage=80 min-qp=20", "cbr"},
		{"va-cbr", "rate-control=cbr bitrate=8000", "vbr"},
		{"openh264", "bitrate=8000000", "vah264enc"},
	}
	for _, c := range cases {
		got, err := gstPipeline(c.encoder, 42, encodeParams{Kbps: 8000, FPS: 30})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, c.want) || strings.Contains(got, c.not) || !strings.Contains(got, "path=42") {
			t.Errorf("%s: %s", c.encoder, got)
		}
	}
	if _, err := gstPipeline("x265", 0, encodeParams{Kbps: 1, FPS: 30}); err == nil {
		t.Error("encoder tidak dikenal seharusnya ditolak")
	}
}

func TestServiceUnit(t *testing.T) {
	cases := map[string]string{
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/kcgdesk.service\n":                          "kcgdesk.service",
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-org.gnome.Terminal.slice/vte-1.scope\n": "",
		"0::/user.slice/user-1000.slice/session-3.scope":                                                        "",
		"": "",
	}
	for in, want := range cases {
		if got := serviceUnit(in); got != want {
			t.Errorf("serviceUnit(%q) = %q, mau %q", in, got, want)
		}
	}
}

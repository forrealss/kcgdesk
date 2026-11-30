package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeBackend struct {
	mu sync.Mutex
	st controlStatus
	pw string
}

func (f *fakeBackend) Status() controlStatus { f.mu.Lock(); defer f.mu.Unlock(); return f.st }
func (f *fakeBackend) SetActive(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.st.Active = on
	if on {
		f.st.State = "ready"
	} else {
		f.st.State = "off"
	}
}
func (f *fakeBackend) SetAutostart(on bool) error {
	f.mu.Lock()
	f.st.Autostart = on
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) SetPassword(pw string) error {
	if len(pw) < 8 {
		return errors.New("password minimal 8 karakter")
	}
	f.mu.Lock()
	f.pw, f.st.Password = pw, true
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) StopRemote() { f.SetActive(false) }
func (f *fakeBackend) OpenLogs()   {}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{st: controlStatus{Active: true, Autostart: true, State: "ready", URL: "http://100.64.0.1:8090/",
		Password: true, Version: "test", Encoder: "h264_nvenc"}}
}

func TestControlPanelAccess(t *testing.T) {
	b := newFakeBackend()
	c, err := startControl(b)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h := c.handler()
	do := func(method, path, cookie, body string, hdr map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Host = c.host
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: controlCookie, Value: cookie})
		}
		for k, v := range hdr {
			if k == "Host" {
				r.Host = v
				continue
			}
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	ok := map[string]string{"X-Kcgdesk": "1", "Origin": "http://" + c.host}

	if w := do("GET", "/", "", "", nil); w.Code != http.StatusForbidden {
		t.Errorf("tanpa kunci: %d, seharusnya 403", w.Code)
	}
	if w := do("GET", "/?k=salah", "", "", nil); w.Code != http.StatusForbidden {
		t.Errorf("kunci salah: %d, seharusnya 403", w.Code)
	}
	w := do("GET", "/?k="+c.key, "", "", nil)
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Set-Cookie"), controlCookie+"="+c.key) {
		t.Fatalf("kunci benar: %d %q", w.Code, w.Header().Get("Set-Cookie"))
	}
	if w := do("GET", "/", c.key, "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "kcgdesk aktif") {
		t.Errorf("halaman panel: %d", w.Code)
	}
	if w := do("GET", "/api/status", "", "", nil); w.Code != http.StatusForbidden {
		t.Errorf("status tanpa cookie: %d", w.Code)
	}
	if w := do("GET", "/api/status", c.key, "", map[string]string{"Host": "evil.example:80"}); w.Code != http.StatusForbidden {
		t.Errorf("host lain (DNS rebinding): %d", w.Code)
	}
	if w := do("GET", "/api/qr.svg", c.key, "", nil); w.Code != 200 || !strings.HasPrefix(w.Body.String(), "<svg") {
		t.Errorf("QR: %d", w.Code)
	}
	if w := do("POST", "/api/active", c.key, `{"on":false}`, nil); w.Code != http.StatusForbidden || !b.Status().Active {
		t.Errorf("POST tanpa header khusus seharusnya ditolak: %d", w.Code)
	}
	if w := do("POST", "/api/active", c.key, `{"on":false}`, map[string]string{"X-Kcgdesk": "1", "Origin": "https://evil.example"}); w.Code != http.StatusForbidden {
		t.Errorf("POST dari situs lain: %d", w.Code)
	}
	if w := do("POST", "/api/active", c.key, `{"on":false}`, ok); w.Code != 200 || b.Status().Active {
		t.Errorf("matikan: %d active=%v", w.Code, b.Status().Active)
	}
	if w := do("POST", "/api/password", c.key, `{"password":"pendek"}`, ok); w.Code != 400 || !strings.Contains(w.Body.String(), "minimal 8") {
		t.Errorf("password pendek: %d %q", w.Code, w.Body.String())
	}
	if w := do("POST", "/api/password", c.key, `{"password":"rahasia-panjang"}`, ok); w.Code != 200 || b.pw != "rahasia-panjang" {
		t.Errorf("password: %d", w.Code)
	}
}

// Untuk melihat panel di browser saat mengembangkan:
// KCGDESK_PANEL_DEMO=1 go test -run TestControlPanelDemo -v
func TestControlPanelDemo(t *testing.T) {
	if os.Getenv("KCGDESK_PANEL_DEMO") == "" {
		t.Skip("demo panel; set KCGDESK_PANEL_DEMO=1")
	}
	b := newFakeBackend()
	b.st.Viewers = 1
	c, err := startControl(b)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("panel: %s", c.URL())
	println("PANEL_URL", c.URL())
	time.Sleep(10 * time.Minute)
}

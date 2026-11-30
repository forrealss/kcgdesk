package main

// Panel kontrol lokal (dipakai versi Windows): halaman di
// http://127.0.0.1:<port>/ yang dibuka dari ikon tray. Isinya sama dengan
// aplikasi kcgdesk di laptop Linux: nyala/mati, nyala otomatis, alamat + QR,
// dan atur password.
//
// Pengamanan: hanya mendengar di 127.0.0.1, port acak, dan butuh kunci acak
// (berganti setiap kcgdesk dinyalakan) yang dibawa ikon tray di alamatnya
// lalu disimpan sebagai cookie. Host lain ditolak (DNS rebinding), dan setiap
// perubahan wajib header khusus + Origin yang cocok (CSRF dari situs lain).

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"time"

	"kcgdesk/web"
)

type controlStatus struct {
	Active    bool   `json:"active"`    // pengguna ingin kcgdesk menyala
	Autostart bool   `json:"autostart"` // menyala otomatis saat login
	State     string `json:"state"`     // off, no-password, waiting-tailscale, starting, ready, error
	Message   string `json:"message"`   // keterangan tambahan, mis. pesan error
	URL       string `json:"url"`       // alamat viewer untuk HP
	Viewers   int    `json:"viewers"`
	Sharing   bool   `json:"sharing"`
	Password  bool   `json:"password"`
	Encoder   string `json:"encoder"`
	Version   string `json:"version"`
}

type controlBackend interface {
	Status() controlStatus
	SetActive(on bool)
	SetAutostart(on bool) error
	SetPassword(pw string) error
	StopRemote() // putuskan semua viewer dan matikan kcgdesk
	OpenLogs()
}

const controlCookie = "kcgdesk_panel"

type controlServer struct {
	b    controlBackend
	key  string
	host string // "127.0.0.1:<port>"
	srv  *http.Server
}

func startControl(b controlBackend) (*controlServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	c := &controlServer{b: b, key: hex.EncodeToString(k), host: ln.Addr().String()}
	c.srv = &http.Server{Handler: c.handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = c.srv.Serve(ln) }()
	return c, nil
}

// URL membuka panel sekaligus menyerahkan kuncinya (dibuang dari alamat setelah dipakai).
func (c *controlServer) URL() string { return "http://" + c.host + "/?k=" + c.key }

func (c *controlServer) Close() { _ = c.srv.Close() }

func (c *controlServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", c.page)
	mux.HandleFunc("GET /api/status", c.read(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, c.b.Status())
	}))
	mux.HandleFunc("GET /api/qr.svg", c.read(func(w http.ResponseWriter, r *http.Request) {
		url := c.b.Status().URL
		if url == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = io.WriteString(w, qrSVG(url))
	}))
	type onOff struct {
		On bool `json:"on"`
	}
	mux.HandleFunc("POST /api/active", c.write(func(w http.ResponseWriter, r *http.Request) {
		var v onOff
		if readJSON(w, r, &v) {
			c.b.SetActive(v.On)
			writeJSON(w, c.b.Status())
		}
	}))
	mux.HandleFunc("POST /api/autostart", c.write(func(w http.ResponseWriter, r *http.Request) {
		var v onOff
		if !readJSON(w, r, &v) {
			return
		}
		if err := c.b.SetAutostart(v.On); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, c.b.Status())
	}))
	mux.HandleFunc("POST /api/password", c.write(func(w http.ResponseWriter, r *http.Request) {
		var v struct {
			Password string `json:"password"`
		}
		if !readJSON(w, r, &v) {
			return
		}
		if err := c.b.SetPassword(v.Password); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, c.b.Status())
	}))
	mux.HandleFunc("POST /api/stop", c.write(func(w http.ResponseWriter, r *http.Request) {
		c.b.StopRemote()
		writeJSON(w, c.b.Status())
	}))
	mux.HandleFunc("POST /api/logs", c.write(func(w http.ResponseWriter, r *http.Request) {
		c.b.OpenLogs()
		w.WriteHeader(http.StatusNoContent)
	}))
	return c.guard(mux)
}

// guard: hanya Host 127.0.0.1:<port> ini (menolak DNS rebinding), tanpa cache,
// dan tidak boleh dibingkai situs lain.
func (c *controlServer) guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != c.host {
			http.Error(w, "host tidak dikenal", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		h.ServeHTTP(w, r)
	})
}

func (c *controlServer) loggedIn(r *http.Request) bool {
	ck, err := r.Cookie(controlCookie)
	return err == nil && subtle.ConstantTimeCompare([]byte(ck.Value), []byte(c.key)) == 1
}

func (c *controlServer) read(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !c.loggedIn(r) {
			http.Error(w, "buka panel dari ikon kcgdesk di system tray", http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

func (c *controlServer) write(h http.HandlerFunc) http.HandlerFunc {
	return c.read(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Kcgdesk") != "1" || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+c.host) {
			http.Error(w, "permintaan ditolak", http.StatusForbidden)
			return
		}
		h(w, r)
	})
}

func (c *controlServer) page(w http.ResponseWriter, r *http.Request) {
	if k := r.URL.Query().Get("k"); k != "" && subtle.ConstantTimeCompare([]byte(k), []byte(c.key)) == 1 {
		http.SetCookie(w, &http.Cookie{Name: controlCookie, Value: c.key, Path: "/",
			HttpOnly: true, SameSite: http.SameSiteStrictMode})
		http.Redirect(w, r, "/", http.StatusSeeOther) // buang kunci dari alamat & riwayat
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if !c.loggedIn(r) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8"><title>kcgdesk</title>`+
			`<body style="font:16px system-ui,sans-serif;max-width:32em;margin:15vh auto;padding:0 16px">`+
			`<h1>kcgdesk</h1><p>Halaman ini sudah kedaluwarsa. Buka lagi dari ikon kcgdesk di system tray `+
			`(pojok kanan bawah layar), lalu pilih <b>Buka pengaturan</b>.</p>`)
		return
	}
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self'; connect-src 'self'; form-action 'none'; frame-ancestors 'none'")
	_, _ = w.Write(web.Control)
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(v); err != nil {
		http.Error(w, "permintaan tidak valid", http.StatusBadRequest)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

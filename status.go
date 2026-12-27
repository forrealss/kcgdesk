package main

// File status untuk aplikasi kcgdesk di laptop (ui/kcgdesk-control.py):
// $XDG_RUNTIME_DIR/kcgdesk/status.json dan qr.svg. Foldernya hanya bisa dibaca
// user ini, dan dihapus saat agent berhenti.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"rsc.io/qr"
)

type statusFile struct {
	dir string
	mu  sync.Mutex
	st  struct {
		URL     string `json:"url"`
		Label   string `json:"label"`
		Viewers int    `json:"viewers"`
		Sharing bool   `json:"sharing"` // sesi berbagi layar GNOME sedang terbuka
		Audio   int    `json:"audio"`   // viewer yang sedang mendengarkan suara laptop
		Mic     bool   `json:"mic"`     // mic HP sedang masuk ke "Mic HP (kcgdesk)"
		// Kamera HP sedang masuk ke "Kamera HP (kcgdesk)", dan aplikasi yang memakainya.
		Camera    bool   `json:"camera"`
		CameraApp string `json:"camera_app"`
		// Clipboard HP <-> laptop: on, off (izin tersimpan belum mencakup
		// clipboard), unsupported, atau "" (belum diketahui).
		Clipboard string `json:"clipboard"`
		// Layar laptop: on (menyala), off (dimatikan lewat kcgdesk), atau ""
		// (tidak bisa dimatikan di laptop ini).
		Screen   string `json:"screen"`
		Password bool   `json:"password"`
		Unlock   bool   `json:"unlock"` // password itu juga bisa membuka kunci laptop dari HP
		PID      int    `json:"pid"`
		Started  string `json:"started"`
	}
}

// newStatusFile membuat file status; nil kalau XDG_RUNTIME_DIR tidak ada.
// Semua method aman dipanggil pada nil.
func newStatusFile(url, label string, password bool) *statusFile {
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		return nil
	}
	dir := filepath.Join(rt, "kcgdesk")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil
	}
	s := &statusFile{dir: dir}
	s.st.URL, s.st.Label, s.st.Password = url, label, password
	s.st.PID, s.st.Started = os.Getpid(), time.Now().Format(time.RFC3339)
	_ = writeAtomic(filepath.Join(dir, "qr.svg"), []byte(qrSVG(url)))
	s.write()
	return s
}

func (s *statusFile) SetAV(listeners int, mic bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.st.Audio, s.st.Mic = listeners, mic
	s.mu.Unlock()
	s.write()
}

func (s *statusFile) SetCamera(phone bool, app string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.st.Camera, s.st.CameraApp = phone, app
	s.mu.Unlock()
	s.write()
}

func (s *statusFile) SetViewers(n int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.st.Viewers = n
	s.mu.Unlock()
	s.write()
}

func (s *statusFile) SetSharing(on bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.st.Sharing = on
	s.mu.Unlock()
	s.write()
}

func (s *statusFile) SetClipboard(state string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.st.Clipboard = state
	s.mu.Unlock()
	s.write()
}

func (s *statusFile) SetScreen(off bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.st.Screen = map[bool]string{true: "off", false: "on"}[off]
	s.mu.Unlock()
	s.write()
}

func (s *statusFile) SetUnlock(ok bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.st.Unlock = ok
	s.mu.Unlock()
	s.write()
}

func (s *statusFile) Remove() {
	if s == nil {
		return
	}
	_ = os.Remove(filepath.Join(s.dir, "status.json"))
	_ = os.Remove(filepath.Join(s.dir, "qr.svg"))
}

func (s *statusFile) write() {
	s.mu.Lock()
	b, err := json.Marshal(s.st)
	s.mu.Unlock()
	if err == nil {
		_ = writeAtomic(filepath.Join(s.dir, "status.json"), b)
	}
}

// writeAtomic: tulis ke file sementara lalu rename, supaya aplikasi tidak
// pernah membaca file setengah jadi.
func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// qrSVG menggambar QR sebagai SVG (hitam di atas putih, dengan zona kosong).
func qrSVG(text string) string {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return ""
	}
	const quiet = 4
	n := code.Size + 2*quiet
	var b strings.Builder
	// width/height besar: GTK me-render SVG pada ukuran ini lalu memperkecil,
	// jadi QR tetap tajam (bukan dirender kecil lalu diperbesar sampai buram).
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" shape-rendering="crispEdges">`, n*12, n*12, n, n)
	fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, n, n)
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if code.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+quiet, y+quiet)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String()
}

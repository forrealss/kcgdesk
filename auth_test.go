package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// Jalur yang dipakai aplikasi kcgdesk di laptop: password lewat stdin.
func TestSetPasswordFromStdin(t *testing.T) {
	env := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(env, []byte("DESK_TOKEN=lama\nDESK_RELAY_URL=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := setPassword(env, strings.NewReader("rahasia-panjang\n")); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(env)
	s := string(b)
	if strings.Contains(s, "DESK_TOKEN=") {
		t.Fatal("token lama seharusnya dibuang")
	}
	if !strings.Contains(s, "DESK_RELAY_URL=x") {
		t.Fatal("baris env lain ikut hilang")
	}
	var hash string
	for _, l := range strings.Split(s, "\n") {
		if v, ok := strings.CutPrefix(l, "DESK_PASSWORD_HASH="); ok {
			hash = v
		}
	}
	a, err := newAuth("", hash)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := a.check("Bearer rahasia-panjang", "9.9.9.9"); !ok {
		t.Fatal("password baru tidak cocok dengan hash yang disimpan")
	}
	if st, _ := os.Stat(env); st.Mode().Perm() != 0o600 {
		t.Fatalf("izin file env %v, seharusnya 0600", st.Mode().Perm())
	}
	if err := setPassword(env, strings.NewReader("pendek\n")); err == nil {
		t.Fatal("password kurang dari 8 karakter diterima")
	}
}

func TestQRSVG(t *testing.T) {
	svg := qrSVG("http://100.64.0.1:8090/")
	if !strings.HasPrefix(svg, "<svg") || !strings.Contains(svg, `fill="#000"`) || !strings.HasSuffix(svg, "</svg>") {
		t.Fatalf("SVG tidak valid: %.80s", svg)
	}
}

func TestTokenMode(t *testing.T) {
	a, err := newAuth("rahasia123", "")
	if err != nil {
		t.Fatal(err)
	}
	if a.passwordMode() {
		t.Fatal("seharusnya mode token")
	}
	if ok, _ := a.check("Bearer rahasia123", "1.1.1.1"); !ok {
		t.Fatal("token benar ditolak")
	}
	if ok, _ := a.check("Bearer salah", "1.1.1.1"); ok {
		t.Fatal("token salah diterima")
	}
}

func TestPasswordMode(t *testing.T) {
	h, _ := bcrypt.GenerateFromPassword([]byte("kopi susu pagi"), bcrypt.MinCost)
	a, err := newAuth("token-diabaikan", base64.RawURLEncoding.EncodeToString(h))
	if err != nil {
		t.Fatal(err)
	}
	if !a.passwordMode() || a.secretName() != "password" {
		t.Fatal("seharusnya mode password")
	}
	if ok, _ := a.check("Bearer kopi susu pagi", "2.2.2.2"); !ok {
		t.Fatal("password benar ditolak")
	}
	if ok, _ := a.check("Bearer token-diabaikan", "2.2.2.2"); ok {
		t.Fatal("token lama masih diterima di mode password")
	}
	if ok, _ := a.check("Bearer ", "2.2.2.2"); ok {
		t.Fatal("password kosong diterima")
	}
	if _, err := newAuth("", "bukan-hash"); err == nil {
		t.Fatal("hash rusak seharusnya ditolak")
	}
}

func TestBlockAfterRepeatedFailures(t *testing.T) {
	a, _ := newAuth("benar", "")
	for i := 0; i < maxFails; i++ {
		if ok, wait := a.check("Bearer salah", "3.3.3.3"); ok || wait > 0 {
			t.Fatalf("percobaan %d: ok=%v wait=%v", i+1, ok, wait)
		}
	}
	// Setelah 5 kali salah: diblokir, bahkan dengan token yang benar.
	ok, wait := a.check("Bearer benar", "3.3.3.3")
	if ok || wait <= 0 {
		t.Fatalf("seharusnya diblokir: ok=%v wait=%v", ok, wait)
	}
	// Alamat lain tidak ikut diblokir.
	if ok, _ := a.check("Bearer benar", "4.4.4.4"); !ok {
		t.Fatal("alamat lain ikut terblokir")
	}
}

func TestSuccessResetsFailures(t *testing.T) {
	a, _ := newAuth("benar", "")
	for i := 0; i < maxFails-1; i++ {
		a.check("Bearer salah", "5.5.5.5")
	}
	if ok, _ := a.check("Bearer benar", "5.5.5.5"); !ok {
		t.Fatal("token benar ditolak sebelum batas")
	}
	if ok, wait := a.check("Bearer salah", "5.5.5.5"); ok || wait > 0 {
		t.Fatal("hitungan salah seharusnya kembali nol setelah berhasil")
	}
}

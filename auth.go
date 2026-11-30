package main

// Akses viewer, dua mode:
//   - token:    DESK_TOKEN acak, ikut di URL/QR (#token=...). Praktis, tapi QR
//               atau bookmark yang terlihat orang lain bisa dipakai masuk.
//   - password: DESK_PASSWORD_HASH (bcrypt). URL/QR tanpa rahasia; password
//               diketik di viewer. Diatur dengan `kcgdesk -set-password`.
// Di kedua mode, tebakan yang salah dibatasi per alamat IP.

import (
	"bufio"
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"
)

const (
	maxFails   = 5           // salah berturut-turut sebelum diblokir
	firstBlock = time.Minute // blokir pertama; berlipat dua tiap salah lagi (maks ±30 menit)
)

type auth struct {
	token string // mode token
	hash  []byte // mode password (bcrypt)

	mu    sync.Mutex
	fails map[string]*failInfo // per IP
}

type failInfo struct {
	n     int
	last  time.Time
	until time.Time
}

func newAuth(token, passwordHash string) (*auth, error) {
	a := &auth{token: token, fails: map[string]*failInfo{}}
	if passwordHash != "" {
		h, err := base64.RawURLEncoding.DecodeString(passwordHash)
		if err == nil {
			_, err = bcrypt.Cost(h)
		}
		if err != nil {
			return nil, errors.New("DESK_PASSWORD_HASH tidak valid; atur ulang dengan: kcgdesk -set-password")
		}
		a.hash, a.token = h, ""
	}
	return a, nil
}

func (a *auth) passwordMode() bool { return len(a.hash) > 0 }

// secretName dipakai di pesan kesalahan untuk viewer.
func (a *auth) secretName() string {
	if a.passwordMode() {
		return "password"
	}
	return "token"
}

// check memeriksa header Authorization dari alamat ip. wait > 0 berarti ip
// itu sedang diblokir karena terlalu sering salah.
func (a *auth) check(header, ip string) (ok bool, wait time.Duration) {
	if wait = a.blocked(ip); wait > 0 {
		return false, wait
	}
	secret := strings.TrimPrefix(header, "Bearer ")
	if a.passwordMode() {
		// bcrypt sengaja lambat (±0,2 dtk) sehingga menebak massal tidak praktis.
		ok = secret != "" && bcrypt.CompareHashAndPassword(a.hash, []byte(secret)) == nil
	} else {
		ok = a.token != "" && subtle.ConstantTimeCompare([]byte(secret), []byte(a.token)) == 1
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if ok {
		delete(a.fails, ip)
		return true, 0
	}
	f := a.fails[ip]
	if f == nil || time.Since(f.last) > time.Hour {
		f = &failInfo{}
		a.fails[ip] = f
	}
	f.n++
	f.last = time.Now()
	if f.n >= maxFails {
		f.until = f.last.Add(firstBlock << min(f.n-maxFails, 5))
	}
	return false, 0
}

func (a *auth) blocked(ip string) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	if f := a.fails[ip]; f != nil {
		return time.Until(f.until)
	}
	return 0
}

// setPassword meminta password baru lalu menyimpannya (lihat savePassword).
// Di terminal: password diminta dua kali tanpa ditampilkan. Tanpa terminal
// (dipanggil aplikasi kcgdesk di laptop): password dibaca dari satu baris
// stdin, jadi tidak pernah muncul di daftar proses.
func setPassword(envPath string, stdin io.Reader) error {
	fd := int(os.Stdin.Fd())
	var p1 []byte
	if f, ok := stdin.(*os.File); ok && f == os.Stdin && term.IsTerminal(fd) {
		fmt.Print("Password baru (minimal 8 karakter): ")
		var err error
		if p1, err = term.ReadPassword(fd); err != nil {
			return err
		}
		fmt.Println()
		if len(p1) < 8 {
			return errors.New("password minimal 8 karakter")
		}
		fmt.Print("Ulangi password: ")
		p2, err := term.ReadPassword(fd)
		fmt.Println()
		if err != nil {
			return err
		}
		if !bytes.Equal(p1, p2) {
			return errors.New("kedua password tidak sama")
		}
	} else {
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && err != io.EOF {
			return err
		}
		p1 = []byte(strings.TrimRight(line, "\r\n"))
	}
	if err := savePassword(envPath, p1); err != nil {
		return err
	}
	fmt.Printf("Password tersimpan (sebagai hash) di %s.\n", envPath)
	return nil
}

// savePassword menyimpan hash bcrypt password ke file env kcgdesk dan
// membuang token lama. Dipakai -set-password (Linux) dan panel kontrol (Windows).
func savePassword(envPath string, pw []byte) error {
	if len(pw) < 8 {
		return errors.New("password minimal 8 karakter")
	}
	if len(pw) > 72 {
		return errors.New("password maksimal 72 karakter")
	}
	h, err := bcrypt.GenerateFromPassword(pw, 12)
	if err != nil {
		return err
	}

	// Simpan dalam base64 supaya karakter "$" milik bcrypt tidak diolah systemd.
	var keep []string
	if old, err := os.ReadFile(envPath); err == nil {
		for _, line := range strings.Split(strings.TrimRight(string(old), "\n"), "\n") {
			line = strings.TrimRight(line, "\r")
			if line == "" || strings.HasPrefix(line, "DESK_PASSWORD_HASH=") || strings.HasPrefix(line, "DESK_TOKEN=") {
				continue
			}
			keep = append(keep, line)
		}
	}
	keep = append(keep, "DESK_PASSWORD_HASH="+base64.RawURLEncoding.EncodeToString(h))
	if err := os.MkdirAll(filepath.Dir(envPath), 0o700); err != nil {
		return err
	}
	return writeAtomic(envPath, []byte(strings.Join(keep, "\n")+"\n"))
}

// readEnvFile membaca file env kcgdesk (baris KEY=VALUE). Di Linux file ini
// dibaca systemd (EnvironmentFile); di Windows dibaca kcgdesk sendiri.
func readEnvFile(path string) map[string]string {
	env := map[string]string{}
	b, err := os.ReadFile(path)
	if err != nil {
		return env
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			env[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return env
}

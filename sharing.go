package main

// Berbagi layar hanya aktif selama ada yang me-remote. Setiap viewer
// "meminjam" sesi portal sejak offer diterima sampai koneksinya tertutup.
// Begitu peminjam terakhir pergi, sesi ditutup setelah jeda singkat, supaya
// sambung ulang cepat (ganti kualitas, sinyal sempat putus) tidak membuka
// sesi baru dan indikator GNOME tidak berkedip-kedip. Kalau viewer menekan
// Keluar, sesi langsung ditutup tanpa jeda.

import (
	"errors"
	"sync"
	"time"
)

// screenSession: bagian Portal yang dipakai di sini (dipisah supaya bisa diuji).
type screenSession interface {
	Open(startTimeout time.Duration) error
	CloseSession()
}

type sharing struct {
	p     screenSession
	grace time.Duration // jeda sebelum sesi ditutup setelah viewer terakhir pergi

	mu    sync.Mutex
	n     int
	timer *time.Timer
	down  bool // agent berhenti: tolak peminjam baru
}

var errStopping = errors.New("kcgdesk sedang berhenti")

// Acquire memastikan sesi berbagi layar terbuka (tanpa dialog, lewat restore
// token) dan mencatat satu peminjam.
func (sh *sharing) Acquire() error {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.down {
		return errStopping
	}
	if sh.timer != nil {
		sh.timer.Stop()
		sh.timer = nil
	}
	if err := sh.p.Open(20 * time.Second); err != nil {
		return err
	}
	sh.n++
	return nil
}

// Release: satu peminjam pergi; kalau itu yang terakhir, sesi ditutup setelah jeda.
func (sh *sharing) Release() { sh.release(false) }

// ReleaseNow: seperti Release, tapi sesi langsung ditutup (viewer menekan Keluar).
func (sh *sharing) ReleaseNow() { sh.release(true) }

func (sh *sharing) release(now bool) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.n == 0 {
		return
	}
	sh.n--
	if sh.n > 0 {
		return
	}
	if now {
		if sh.timer != nil {
			sh.timer.Stop()
			sh.timer = nil
		}
		sh.p.CloseSession()
		return
	}
	sh.timer = time.AfterFunc(sh.grace, func() {
		sh.mu.Lock()
		defer sh.mu.Unlock()
		if sh.n == 0 && !sh.down {
			sh.p.CloseSession()
		}
	})
}

// Shutdown dipanggil saat agent berhenti: berbagi layar langsung ditutup dan
// peminjam baru ditolak. Release yang datang belakangan tidak berpengaruh.
func (sh *sharing) Shutdown() {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	sh.down = true
	sh.n = 0
	if sh.timer != nil {
		sh.timer.Stop()
		sh.timer = nil
	}
	sh.p.CloseSession()
}

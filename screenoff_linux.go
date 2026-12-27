//go:build linux

package main

// Layar fisik laptop untuk mode layar mati (screenoff.go) dan kunci layar
// (lock.go): tabel warna dan lama laptop tidak disentuh lewat Mutter (compositor
// GNOME); lampu latar, kunci layar, dan larangan tidur lewat logind.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	displayDest  = "org.gnome.Mutter.DisplayConfig"
	displayPath  = dbus.ObjectPath("/org/gnome/Mutter/DisplayConfig")
	idleDest     = "org.gnome.Mutter.IdleMonitor"
	idlePath     = dbus.ObjectPath("/org/gnome/Mutter/IdleMonitor/Core")
	sessionDest  = "org.gnome.SessionManager"
	sessionPath  = dbus.ObjectPath("/org/gnome/SessionManager")
	loginDest    = "org.freedesktop.login1"
	loginPath    = dbus.ObjectPath("/org/freedesktop/login1")
	powerDest    = "org.freedesktop.UPower"
	powerPath    = dbus.ObjectPath("/org/freedesktop/UPower")
	saverDest    = "org.gnome.ScreenSaver"
	saverPath    = dbus.ObjectPath("/org/gnome/ScreenSaver")
	inhibitSleep = 4 // jangan tidur sendiri
	inhibitIdle  = 8 // jangan dianggap menganggur: tidak meredup, mengunci, atau tidur sendiri
	panelTimeout = 3 * time.Second
)

// loginSession: sesi grafis user ini menurut logind.
const loginSession = loginPath + "/session/auto"

type mutterPanel struct {
	conn *dbus.Conn // session bus: GNOME
	sys  *dbus.Conn // system bus: logind; nil = tidak bisa dihubungi
	// remote: input terakhir dari HP (Portal.RemoteInput); nil = belum ada portal.
	remote func() (time.Time, bool)
}

func newMutterPanel() (*mutterPanel, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, err
	}
	sys, err := dbus.ConnectSystemBus()
	if err != nil {
		log.Printf("layar: system bus: %v", err)
	}
	return &mutterPanel{conn: conn, sys: sys}, nil
}

func callTimeout(conn *dbus.Conn, dest string, path dbus.ObjectPath, method string, args ...interface{}) *dbus.Call {
	ctx, cancel := context.WithTimeout(context.Background(), panelTimeout)
	defer cancel()
	return conn.Object(dest, path).CallWithContext(ctx, method, 0, args...)
}

func (m *mutterPanel) call(dest string, path dbus.ObjectPath, method string, args ...interface{}) *dbus.Call {
	return callTimeout(m.conn, dest, path, method, args...)
}

func (m *mutterPanel) display(method string, args ...interface{}) *dbus.Call {
	return m.call(displayDest, displayPath, displayDest+"."+method, args...)
}

func (m *mutterPanel) Shell() string {
	var bus, owner string
	_ = m.call("org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus.GetId").Store(&bus)
	if err := m.call("org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus.GetNameOwner", displayDest).Store(&owner); err != nil {
		return ""
	}
	return bus + owner
}

// crtc: satu jalur layar di kartu grafis. Nomor urutnya dipakai sebagai id.
type crtc struct {
	ID               uint32
	WinsysID         int64
	X, Y, W, H, Mode int32 // Mode -1 = sedang tidak dipakai
	Transform        uint32
	Transforms       []uint32
	Props            map[string]dbus.Variant
}

// crtcs: jalur layar yang ada, plus nomor susunan layar yang harus disertakan
// di setiap perubahan (berganti setiap susunan layar berubah).
func (m *mutterPanel) crtcs() (serial uint32, list []crtc, err error) {
	c := m.display("GetResources")
	if c.Err != nil {
		return 0, nil, c.Err
	}
	if len(c.Body) < 2 {
		return 0, nil, errors.New("GetResources: jawaban tidak lengkap")
	}
	err = dbus.Store(c.Body[:2], &serial, &list)
	return serial, list, err
}

func (m *mutterPanel) Gamma() (map[uint32]gammaLUT, error) {
	serial, list, err := m.crtcs()
	if err != nil {
		return nil, err
	}
	out := map[uint32]gammaLUT{}
	for i, c := range list {
		if c.Mode < 0 {
			continue
		}
		var l gammaLUT
		if err := m.display("GetCrtcGamma", serial, uint32(i)).Store(&l.R, &l.G, &l.B); err != nil {
			return nil, fmt.Errorf("GetCrtcGamma: %w", err)
		}
		out[uint32(i)] = l
	}
	return out, nil
}

func (m *mutterPanel) SetGamma(luts map[uint32]gammaLUT) error {
	if len(luts) == 0 {
		return nil
	}
	serial, list, err := m.crtcs()
	if err != nil {
		return err
	}
	var errs []error // satu layar yang gagal tidak menahan layar lainnya
	for id, l := range luts {
		if int(id) >= len(list) { // kartu grafisnya sudah tidak ada
			continue
		}
		if err := m.display("SetCrtcGamma", serial, id, l.R, l.G, l.B).Err; err != nil {
			errs = append(errs, fmt.Errorf("SetCrtcGamma %d: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// Lampu latar dibaca langsung dari kernel dan diatur lewat logind, bukan lewat
// GNOME, karena GNOME tidak mau turun di bawah 1%. Pengaturan kecerahan di
// GNOME tidak berubah; kalau GNOME mengatur lampunya lagi, itu terlihat di sini.
const backlightDir = "/sys/class/backlight"

func (m *mutterPanel) Light() (map[string]int32, error) {
	files, err := filepath.Glob(backlightDir + "/*/brightness")
	if err != nil || m.sys == nil {
		return nil, err
	}
	out := map[string]int32{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 32)
		if err != nil {
			return nil, err
		}
		out[filepath.Base(filepath.Dir(f))] = int32(v)
	}
	return out, nil
}

func (m *mutterPanel) SetLight(want map[string]int32) error {
	var errs []error
	for name, v := range want {
		if _, err := os.Stat(filepath.Join(backlightDir, name)); err != nil {
			continue // lampunya sudah tidak ada
		}
		if m.sys == nil {
			return errors.New("logind tidak bisa dihubungi")
		}
		if err := callTimeout(m.sys, loginDest, loginSession, loginDest+".Session.SetBrightness",
			"backlight", name, uint32(v)).Err; err != nil {
			errs = append(errs, fmt.Errorf("SetBrightness %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func (m *mutterPanel) Idle() (time.Duration, error) {
	var ms uint64
	err := m.call(idleDest, idlePath, idleDest+".GetIdletime").Store(&ms)
	return time.Duration(ms) * time.Millisecond, err
}

func (m *mutterPanel) RemoteInput() (time.Time, bool) {
	if m.remote == nil {
		return time.Time{}, false
	}
	return m.remote()
}

// Locked: layar terkunci. Tanda dari logind muncul seketika; tanda dari GNOME
// baru setelah animasinya selesai (hampir sedetik), tapi juga menyala saat layar
// ditutup tanpa dikunci. Di kedua keadaan itu GNOME menolak berbagi layar.
func (m *mutterPanel) Locked() bool {
	if m.sys != nil {
		var hint dbus.Variant
		err := callTimeout(m.sys, loginDest, loginSession, "org.freedesktop.DBus.Properties.Get",
			loginDest+".Session", "LockedHint").Store(&hint)
		if locked, _ := hint.Value().(bool); err == nil && locked {
			return true
		}
	}
	var active bool
	err := m.call(saverDest, saverPath, saverDest+".GetActive").Store(&active)
	return err == nil && active
}

func (m *mutterPanel) waitLocked(want bool, limit time.Duration) bool {
	for end := time.Now().Add(limit); ; time.Sleep(40 * time.Millisecond) {
		if m.Locked() == want {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// Lock dan Unlock lewat logind, jalur yang sama dengan loginctl lock-session dan
// unlock-session: pemilik sesi boleh memakainya tanpa password.
func (m *mutterPanel) Lock() error {
	if m.sys == nil {
		return errors.New("logind tidak bisa dihubungi")
	}
	if err := callTimeout(m.sys, loginDest, loginSession, loginDest+".Session.Lock").Err; err != nil {
		return err
	}
	if !m.waitLocked(true, 2*time.Second) {
		return errors.New("GNOME tidak mengunci layarnya (kunci layar mungkin dimatikan di pengaturan)")
	}
	return nil
}

func (m *mutterPanel) Unlock() error {
	err := errors.New("logind tidak bisa dihubungi")
	if m.sys != nil {
		err = callTimeout(m.sys, loginDest, loginSession, loginDest+".Session.Unlock").Err
	}
	if err == nil && m.waitLocked(false, 3*time.Second) {
		return nil
	}
	// Cadangan: minta langsung ke GNOME.
	log.Printf("kunci: belum terbuka lewat logind (%v); mencoba lewat GNOME", err)
	if err := m.call(saverDest, saverPath, saverDest+".SetActive", false).Err; err != nil {
		return err
	}
	if !m.waitLocked(false, 3*time.Second) {
		return errors.New("GNOME tidak membuka kuncinya")
	}
	return nil
}

func (m *mutterPanel) StayAwake(dark bool) (func(), error) {
	why, flags := "Terkunci selagi layarnya mati; masih bisa dibuka dari HP", uint32(inhibitSleep)
	if dark {
		why, flags = "Layar dimatikan lewat kcgdesk; laptop tetap dibagikan", inhibitIdle
	}
	var cookie uint32
	err := m.call(sessionDest, sessionPath, sessionDest+".Inhibit", "kcgdesk", uint32(0), why, flags).Store(&cookie)
	if err != nil {
		return nil, err
	}
	lock, err := m.blockSleep(why)
	if err != nil {
		log.Printf("layar: perintah tidur dari menu tidak bisa ditolak: %v", err)
	}
	// Kalau kcgdesk mati mendadak, keduanya dilepas sendiri oleh sistem.
	return func() {
		_ = m.call(sessionDest, sessionPath, sessionDest+".Uninhibit", cookie).Err
		_ = lock.Close() // nil tidak apa-apa
	}, nil
}

// blockSleep: GNOME sudah tidak akan tidur sendiri; kunci ini juga menolak
// perintah tidur dan hibernate dari menu, tombol, atau aplikasi. Menutup layar
// laptop tetap menidurkannya (aturan logind): laptop yang terus menyala di
// dalam tas bisa kepanasan.
func (m *mutterPanel) blockSleep(why string) (*os.File, error) {
	if m.sys == nil {
		return nil, errors.New("logind tidak bisa dihubungi")
	}
	// Saat baterai hampir habis, sebagian laptop menyelamatkan datanya dengan
	// hibernate, dan kunci ini akan menghalanginya.
	var action string
	err := callTimeout(m.sys, powerDest, powerPath, powerDest+".GetCriticalAction").Store(&action)
	if err == nil && action != "PowerOff" {
		return nil, fmt.Errorf("laptop ini memakai %s saat baterai hampir habis", action)
	}
	var fd dbus.UnixFD
	err = callTimeout(m.sys, loginDest, loginPath, loginDest+".Manager.Inhibit", "sleep", "kcgdesk", why, "block").Store(&fd)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "kunci tidur"), nil
}

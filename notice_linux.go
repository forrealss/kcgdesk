//go:build linux

package main

// Tombol Stop di indikator GNOME menghentikan semua berbagi layar sekaligus
// (termasuk milik Discord, Meet, dll.), jadi kcgdesk bisa ikut berhenti tanpa
// disengaja. kcgdesk tetap menurut dan berhenti, tapi menampilkan notifikasi
// dengan tombol "Nyalakan lagi".
//
// Notifikasinya ditunggui proses kecil terpisah (kcgdesk -stopped-notice),
// dijalankan systemd-run, karena kcgdesk sendiri sudah berhenti dan GNOME
// menghapus notifikasi begitu proses pengirimnya selesai.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"

	"github.com/godbus/dbus/v5"
)

const (
	noticeUnit  = "kcgdesk-dihentikan"
	notifyDest  = "org.freedesktop.Notifications"
	notifyPath  = dbus.ObjectPath("/org/freedesktop/Notifications")
	restartKey  = "start"
	noticeTitle = "kcgdesk dimatikan"
	noticeBody  = "Berbagi layar dihentikan dari GNOME, jadi laptop ini tidak bisa di-remote dari HP."
)

// serviceUnit: nama layanan systemd yang menjalankan proses ini, dari isi
// /proc/self/cgroup; "" kalau tidak dijalankan sebagai layanan (mis. dari terminal).
func serviceUnit(cgroup string) string {
	for _, line := range strings.Split(cgroup, "\n") {
		if unit := line[strings.LastIndex(line, "/")+1:]; strings.HasSuffix(unit, ".service") {
			return unit
		}
	}
	return ""
}

func ownUnit() string {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return ""
	}
	return serviceUnit(string(b))
}

// offerRestart menampilkan notifikasi "Nyalakan lagi" setelah kcgdesk berhenti.
func offerRestart() {
	unit := ownUnit()
	if unit == "" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		log.Printf("notifikasi: %v", err)
		return
	}
	exe = strings.TrimSuffix(exe, " (deleted)") // binary diganti versi baru selagi jalan
	out, err := exec.Command("systemd-run", "--user", "--collect", "--quiet", "--unit="+noticeUnit,
		"--description=Notifikasi kcgdesk dimatikan", "--property=RuntimeMaxSec=12h",
		exe, "-stopped-notice", unit).CombinedOutput()
	if err != nil {
		log.Printf("notifikasi: systemd-run: %v %s", err, strings.TrimSpace(string(out)))
	}
}

// clearNotice: kcgdesk menyala lagi, notifikasi lama tidak berlaku.
func clearNotice() {
	if ownUnit() != "" {
		_ = exec.Command("systemctl", "--user", "--quiet", "stop", noticeUnit+".service").Run()
	}
}

// stoppedNotice menampilkan notifikasi lalu menunggu: "Nyalakan lagi"
// menyalakan layanan unit, ditutup = selesai.
func stoppedNotice(unit string) error {
	if !strings.HasSuffix(unit, ".service") {
		return fmt.Errorf("layanan %q tidak valid", unit)
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return err
	}
	defer conn.Close()
	// Dengarkan dulu sebelum menampilkan, supaya klik cepat tidak terlewat.
	if err := conn.AddMatchSignal(dbus.WithMatchInterface(notifyDest), dbus.WithMatchObjectPath(notifyPath)); err != nil {
		return err
	}
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)

	var id uint32
	err = conn.Object(notifyDest, notifyPath).Call(notifyDest+".Notify", 0,
		"kcgdesk", uint32(0), "local.kcgdesk.Control", noticeTitle, noticeBody,
		[]string{restartKey, "Nyalakan lagi"},
		map[string]dbus.Variant{
			"desktop-entry": dbus.MakeVariant("local.kcgdesk.Control"), // klik isinya = buka aplikasi kcgdesk
			"urgency":       dbus.MakeVariant(byte(2)),                 // tetap tampil, tombolnya langsung terlihat
		}, int32(0)).Store(&id)
	if err != nil {
		return fmt.Errorf("Notify: %w", err)
	}
	for sig := range signals {
		if len(sig.Body) < 2 {
			continue
		}
		if got, _ := sig.Body[0].(uint32); got != id {
			continue
		}
		switch sig.Name {
		case notifyDest + ".ActionInvoked":
			if key, _ := sig.Body[1].(string); key == restartKey {
				return exec.Command("systemctl", "--user", "start", unit).Run()
			}
		case notifyDest + ".NotificationClosed":
			return nil
		}
	}
	return errors.New("sambungan D-Bus terputus")
}

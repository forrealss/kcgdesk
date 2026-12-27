//go:build linux

package main

// kcgdesk untuk Ubuntu GNOME Wayland: jalan di sesi GNOME yang sudah login
// (layanan systemd --user), layar dan input lewat xdg-desktop-portal.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

const (
	defaultAddr    = ":8090"
	defaultEncoder = "auto"
	encoderHelp    = "encoder H.264: auto (VA-API kalau GPU bisa, selain itu openh264), va (GPU), atau openh264 (CPU)"
)

// hiddenProc: hanya berarti di Windows (proses anak tanpa jendela konsol).
func hiddenProc() *syscall.SysProcAttr { return nil }

func run(o options) {
	log.SetFlags(log.Ltime)

	cfgDir, err := os.UserConfigDir()
	if err != nil {
		log.Fatal(err)
	}
	if o.setPassword {
		if err := setPassword(filepath.Join(cfgDir, "kcgdesk", "env"), os.Stdin); err != nil {
			fmt.Fprintln(os.Stderr, "Gagal:", err)
			os.Exit(1)
		}
		fmt.Println("Terapkan dengan: systemctl --user restart kcgdesk")
		return
	}

	if o.stoppedNotice != "" {
		if err := stoppedNotice(o.stoppedNotice); err != nil {
			log.Fatalf("notifikasi: %v", err)
		}
		return
	}

	// Paling awal, sebelum langkah lain bisa gagal: kalau kcgdesk sebelumnya
	// mati mendadak selagi layar laptop gelap, nyalakan lagi.
	panel, err := newMutterPanel()
	if err != nil {
		log.Fatalf("session bus: %v (jalankan di dalam sesi grafis yang sudah login)", err)
	}
	layar := newScreenOff(panel, filepath.Join(cfgDir, "kcgdesk", "screen-off.json"))
	layar.Recover()
	// Aplikasi kcgdesk di laptop meminta lewat sinyal: USR1 = matikan layar,
	// USR2 = nyalakan lagi. Tanpa Notify, sinyal ini mematikan proses.
	screenSig := make(chan os.Signal, 1)
	signal.Notify(screenSig, syscall.SIGUSR1, syscall.SIGUSR2)

	token := o.token
	if token == "" {
		token = os.Getenv("DESK_TOKEN")
	}
	if token == "" {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		token = hex.EncodeToString(b)
	}
	access, err := newAuth(token, os.Getenv("DESK_PASSWORD_HASH"))
	if err != nil {
		log.Fatal(err)
	}
	relayKey := os.Getenv("DESK_RELAY_KEY")
	if o.relayURL != "" && relayKey == "" {
		log.Fatal("mode relay butuh env DESK_RELAY_KEY (sama dengan DESK_AGENT_KEY di VPS)")
	}
	if o.relayURL != "" && access.passwordMode() {
		log.Fatal("mode relay belum mendukung password; pakai DESK_TOKEN untuk relay")
	}

	// Buka port lebih dulu: kalau gagal (mis. Tailscale belum aktif), keluar
	// sebelum sesi portal dibuat.
	ln, tsOnly, err := listenViewer(o.addr)
	if err != nil {
		log.Fatal(err)
	}

	tokenFile := filepath.Join(cfgDir, "kcgdesk", "restore_token")
	if o.reset {
		_ = os.Remove(tokenFile)
	}
	portal, err := NewPortal(tokenFile, panel.Locked)
	if err != nil {
		log.Fatalf("portal: %v", err)
	}
	// Pastikan izin berbagi layar tersimpan & berlaku sekarang, selagi ada
	// orang di depan laptop. Setelah ini layar baru dibagikan saat ada yang
	// tersambung.
	if err := portal.Setup(); errors.Is(err, errLocked) {
		// Mis. kcgdesk mulai ulang selagi laptop terkunci: tetap jalan, supaya HP
		// bisa membuka kuncinya.
		log.Println("portal: layar terkunci; izin berbagi layar baru dipakai setelah kuncinya dibuka")
	} else if err != nil {
		log.Fatalf("portal: %v", err)
	}
	starter, err := newGstStarter(portal, o.encoder)
	if err != nil {
		log.Fatal(err)
	}

	// Mode password: alamat dan QR tanpa rahasia, password diketik di viewer.
	linkSecret := "#token=" + token
	if access.passwordMode() {
		linkSecret = ""
	}
	addr := ln.Addr().(*net.TCPAddr)
	eps := viewerEndpoints(addr, linkSecret, relayViewerURL(o.relayURL))

	// File status + QR untuk aplikasi kcgdesk di laptop (ui/kcgdesk-control.py).
	var status *statusFile
	if len(eps) > 0 {
		status = newStatusFile(eps[0].link, eps[0].label, access.passwordMode())
	}
	portal.OnSharing = status.SetSharing
	// Status clipboard sudah diketahui dari Setup; berikutnya ikut setiap sesi dibuka.
	status.SetClipboard(portal.ClipboardState())
	portal.OnClipboardState = status.SetClipboard

	panel.remote = portal.RemoteInput
	var screen screenSwitch // mode layar mati; nil = tidak didukung
	if err := layar.Supported(); err != nil {
		log.Printf("layar: tidak bisa dimatikan lewat kcgdesk di laptop ini: %v", err)
	} else {
		screen = layar
		status.SetScreen(false)
	}

	// DESK_UNLOCK=0: kunci laptop tidak boleh dibuka dari HP. "Kunci kalau
	// disentuh" hanya bawaan kalau HP bisa membukanya lagi.
	noUnlock := os.Getenv("DESK_UNLOCK") == "0"
	canUnlock := access.passwordMode() && !noUnlock
	status.SetUnlock(canUnlock)
	a, err := startViewerAgent(agentParams{ln: ln, tsOnly: tsOnly, access: access, desk: portal,
		starter: starter, bitrate: o.bitrate, fps: o.fps, relayURL: o.relayURL, relayKey: relayKey,
		audio: newAudioBackend(), clip: portal, screen: screen, lock: layar, noUnlock: noUnlock,
		battery: newBatteryReader(panel.sys), lan: sameNetwork, camera: newCameraBackend(), onCamera: status.SetCamera, certDir: filepath.Join(cfgDir, "kcgdesk"),
		onViewers: status.SetViewers, onAV: status.SetAV, onScreen: status.SetScreen})
	if err != nil {
		log.Fatal(err)
	}
	printEndpoints(eps, addr, linkSecret)
	go clearNotice()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
loop:
	for {
		select {
		case <-sig:
			log.Println("berhenti")
			break loop
		case sg := <-screenSig:
			if screen == nil {
				continue
			}
			go func() {
				if err := screen.Set(sg == syscall.SIGUSR1, canUnlock); err != nil {
					log.Printf("layar: gagal dimatikan: %v", err)
				}
			}()
		case err := <-a.Served:
			layar.Close()
			log.Fatal(err)
		case <-portal.Closed:
			// GNOME menutup berbagi layar yang sedang aktif.
			if panel.waitLocked(true, time.Second) {
				// Layar dikunci: semua sesi remote ditutup GNOME. kcgdesk tetap
				// jalan; viewer bisa membuka kuncinya, atau tersambung lagi
				// setelah dibuka di laptopnya.
				log.Println("layar terkunci: berbagi layar dihentikan GNOME; viewer diputus sampai kuncinya dibuka")
				a.AnnounceLocked()
				continue
			}
			// Tombol Stop di indikator: hormati orang di depan laptop. Keluar
			// dengan kode 0 supaya systemd tidak menyalakan ulang. Stop di GNOME
			// menghentikan semua berbagi layar, jadi mungkin yang dimaksud
			// aplikasi lain: tawarkan menyalakan lagi, dan kabari HP.
			log.Println("berbagi layar dihentikan dari GNOME; kcgdesk berhenti (nyalakan lagi lewat notifikasi atau aplikasi kcgdesk)")
			a.AnnounceStop()
			offerRestart()
			break loop
		}
	}
	layar.Close()
	a.Close()
	status.Remove()
	portal.Close()
	os.Exit(0)
}

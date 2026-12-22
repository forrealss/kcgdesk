//go:build linux

package main

// kcgdesk untuk Ubuntu GNOME Wayland: jalan di sesi GNOME yang sudah login
// (layanan systemd --user), layar dan input lewat xdg-desktop-portal.

import (
	"crypto/rand"
	"encoding/hex"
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
	portal, err := NewPortal(tokenFile)
	if err != nil {
		log.Fatalf("portal: %v", err)
	}
	// Pastikan izin berbagi layar tersimpan & berlaku sekarang, selagi ada
	// orang di depan laptop. Setelah ini layar baru dibagikan saat ada yang
	// tersambung.
	if err := portal.Setup(); err != nil {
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

	a, err := startViewerAgent(agentParams{ln: ln, tsOnly: tsOnly, access: access, desk: portal,
		starter: starter, bitrate: o.bitrate, fps: o.fps, relayURL: o.relayURL, relayKey: relayKey,
		audio: newAudioBackend(), clip: portal, certDir: filepath.Join(cfgDir, "kcgdesk"),
		onViewers: status.SetViewers, onAV: status.SetAV})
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
		case err := <-a.Served:
			log.Fatal(err)
		case <-portal.Closed:
			// GNOME menutup berbagi layar yang sedang aktif.
			time.Sleep(500 * time.Millisecond) // beri waktu status kunci layar ter-update
			if portal.ScreenLocked() {
				// Layar dikunci: semua sesi remote ditutup GNOME. kcgdesk tetap
				// jalan; viewer akan tersambung lagi setelah layar dibuka.
				log.Println("layar terkunci: berbagi layar dihentikan GNOME; viewer diputus sampai layar dibuka")
				a.DisconnectAll()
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
	a.Close()
	status.Remove()
	portal.Close()
	os.Exit(0)
}

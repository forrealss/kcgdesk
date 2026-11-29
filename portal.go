package main

// Sesi xdg-desktop-portal: RemoteDesktop (input) + ScreenCast (layar).
// Inilah jalur resmi Wayland — compositor yang memberi izin, bukan kita yang membobol.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	portalDest = "org.freedesktop.portal.Desktop"
	portalPath = dbus.ObjectPath("/org/freedesktop/portal/desktop")
	ifaceRD    = "org.freedesktop.portal.RemoteDesktop"
	ifaceSC    = "org.freedesktop.portal.ScreenCast"
	ifaceReq   = "org.freedesktop.portal.Request"
	ifaceSess  = "org.freedesktop.portal.Session"

	deviceKeyboard      = 1
	devicePointer       = 2
	sourceMonitor       = 1
	cursorEmbedded      = 2 // kursor ikut digambar di video
	persistUntilRevoked = 2 // izin disimpan sampai dicabut user
)

type Stream struct {
	NodeID        uint32
	Width, Height int32 // ukuran logis stream, dipakai untuk koordinat pointer
}

type Portal struct {
	conn    *dbus.Conn
	obj     dbus.BusObject
	sender  string
	session dbus.ObjectPath
	Stream  Stream
	Devices uint32 // perangkat input yang diizinkan user (1=keyboard, 2=pointer)

	Closed    chan struct{}
	closeOnce sync.Once

	mu      sync.Mutex
	waiters map[dbus.ObjectPath]chan *dbus.Signal
}

func newToken() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "desk_" + hex.EncodeToString(b)
}

// OpenPortal membuat sesi remote desktop. Dialog izin GNOME muncul hanya
// jika belum ada restore token yang valid di tokenFile.
func OpenPortal(tokenFile string) (*Portal, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("session bus: %w (jalankan di dalam sesi grafis yang sudah login)", err)
	}
	p := &Portal{
		conn:    conn,
		obj:     conn.Object(portalDest, portalPath),
		sender:  strings.ReplaceAll(strings.TrimPrefix(conn.Names()[0], ":"), ".", "_"),
		Closed:  make(chan struct{}),
		waiters: map[dbus.ObjectPath]chan *dbus.Signal{},
	}
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)
	go p.dispatch(signals)

	// 1. CreateSession
	res, err := p.request(ifaceRD, "CreateSession", map[string]dbus.Variant{
		"session_handle_token": dbus.MakeVariant(newToken()),
	})
	if err != nil {
		return nil, err
	}
	switch v := res["session_handle"].Value().(type) {
	case string:
		p.session = dbus.ObjectPath(v)
	case dbus.ObjectPath:
		p.session = v
	default:
		return nil, errors.New("CreateSession: session_handle tidak ada")
	}
	if err := conn.AddMatchSignal(
		dbus.WithMatchObjectPath(p.session),
		dbus.WithMatchInterface(ifaceSess),
		dbus.WithMatchMember("Closed"),
	); err != nil {
		return nil, err
	}

	// 2. SelectDevices — persist_mode & restore_token untuk sesi RemoteDesktop ada di sini
	devOpts := map[string]dbus.Variant{
		"types":        dbus.MakeVariant(uint32(deviceKeyboard | devicePointer)),
		"persist_mode": dbus.MakeVariant(uint32(persistUntilRevoked)),
	}
	if tok := readToken(tokenFile); tok != "" {
		devOpts["restore_token"] = dbus.MakeVariant(tok)
		log.Println("portal: memakai restore token tersimpan")
	}
	if _, err := p.request(ifaceRD, "SelectDevices", devOpts, p.session); err != nil {
		return nil, err
	}

	// 3. SelectSources — pilih satu monitor, kursor ditanam di video
	if _, err := p.request(ifaceSC, "SelectSources", map[string]dbus.Variant{
		"types":       dbus.MakeVariant(uint32(sourceMonitor)),
		"multiple":    dbus.MakeVariant(false),
		"cursor_mode": dbus.MakeVariant(uint32(cursorEmbedded)),
	}, p.session); err != nil {
		return nil, err
	}

	// 4. Start — di sinilah dialog "Izinkan" muncul (kalau token tidak berlaku)
	log.Println("portal: meminta izin (cek layar Ubuntu kalau dialog muncul)...")
	res, err = p.request(ifaceRD, "Start", map[string]dbus.Variant{}, p.session, "")
	if err != nil {
		return nil, err
	}

	if v, ok := res["devices"]; ok {
		p.Devices, _ = v.Value().(uint32)
	}
	if p.Devices&(deviceKeyboard|devicePointer) != deviceKeyboard|devicePointer {
		log.Printf("portal: PERINGATAN kontrol keyboard/mouse tidak diizinkan (devices=%d). "+
			"Jalankan ulang dengan -reset lalu aktifkan \"Allow remote interaction\" di dialog.", p.Devices)
	}

	// Token hanya sekali pakai: selalu simpan yang baru.
	if v, ok := res["restore_token"]; ok {
		if tok, _ := v.Value().(string); tok != "" {
			if err := writeToken(tokenFile, tok); err != nil {
				log.Printf("portal: gagal menyimpan restore token: %v", err)
			}
		}
	}

	var streams []struct {
		NodeID uint32
		Props  map[string]dbus.Variant
	}
	sv, ok := res["streams"]
	if !ok {
		return nil, errors.New("Start: tidak ada stream layar")
	}
	if err := dbus.Store([]interface{}{sv.Value()}, &streams); err != nil || len(streams) == 0 {
		return nil, fmt.Errorf("Start: stream tidak terbaca: %v", err)
	}
	p.Stream.NodeID = streams[0].NodeID
	if size, ok := streams[0].Props["size"]; ok {
		var wh struct{ W, H int32 }
		if err := dbus.Store([]interface{}{size.Value()}, &wh); err == nil {
			p.Stream.Width, p.Stream.Height = wh.W, wh.H
		}
	}
	if p.Stream.Width <= 0 || p.Stream.Height <= 0 {
		return nil, errors.New("Start: ukuran stream tidak diketahui")
	}
	log.Printf("portal: stream node=%d ukuran=%dx%d", p.Stream.NodeID, p.Stream.Width, p.Stream.Height)
	return p, nil
}

func (p *Portal) dispatch(signals chan *dbus.Signal) {
	for sig := range signals {
		if sig.Name == ifaceSess+".Closed" && sig.Path == p.session {
			p.closeOnce.Do(func() { close(p.Closed) })
			continue
		}
		if sig.Name != ifaceReq+".Response" {
			continue
		}
		p.mu.Lock()
		ch := p.waiters[sig.Path]
		p.mu.Unlock()
		if ch != nil {
			select {
			case ch <- sig:
			default:
			}
		}
	}
}

// request memanggil method portal yang asinkron, lalu menunggu sinyal Response.
// Argumen options (a{sv}) selalu yang terakhir.
func (p *Portal) request(iface, method string, opts map[string]dbus.Variant, args ...interface{}) (map[string]dbus.Variant, error) {
	token := newToken()
	opts["handle_token"] = dbus.MakeVariant(token)
	reqPath := dbus.ObjectPath(fmt.Sprintf("/org/freedesktop/portal/desktop/request/%s/%s", p.sender, token))

	ch := make(chan *dbus.Signal, 1)
	match := []dbus.MatchOption{
		dbus.WithMatchObjectPath(reqPath),
		dbus.WithMatchInterface(ifaceReq),
		dbus.WithMatchMember("Response"),
	}
	// Daftarkan dulu sebelum memanggil, supaya Response tidak terlewat.
	p.mu.Lock()
	p.waiters[reqPath] = ch
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.waiters, reqPath)
		p.mu.Unlock()
	}()
	if err := p.conn.AddMatchSignal(match...); err != nil {
		return nil, err
	}
	defer p.conn.RemoveMatchSignal(match...)

	var handle dbus.ObjectPath
	if err := p.obj.Call(iface+"."+method, 0, append(args, opts)...).Store(&handle); err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	if handle != reqPath { // portal lama: path request berbeda
		p.mu.Lock()
		p.waiters[handle] = ch
		p.mu.Unlock()
		_ = p.conn.AddMatchSignal(dbus.WithMatchObjectPath(handle), dbus.WithMatchInterface(ifaceReq), dbus.WithMatchMember("Response"))
	}

	select {
	case sig := <-ch:
		if len(sig.Body) < 2 {
			return nil, fmt.Errorf("%s: balasan portal tidak valid", method)
		}
		code, _ := sig.Body[0].(uint32)
		results, _ := sig.Body[1].(map[string]dbus.Variant)
		switch code {
		case 0:
			return results, nil
		case 1:
			return nil, fmt.Errorf("%s: dibatalkan oleh user", method)
		default:
			return nil, fmt.Errorf("%s: ditolak portal (kode %d)", method, code)
		}
	case <-time.After(5 * time.Minute):
		return nil, fmt.Errorf("%s: tidak ada jawaban dalam 5 menit", method)
	}
}

// OpenPipeWire memberi fd koneksi PipeWire baru untuk stream layar.
// Boleh dipanggil berulang; tiap pipeline butuh fd sendiri.
func (p *Portal) OpenPipeWire() (*os.File, error) {
	var fd dbus.UnixFD
	if err := p.obj.Call(ifaceSC+".OpenPipeWireRemote", 0, p.session, map[string]dbus.Variant{}).Store(&fd); err != nil {
		return nil, fmt.Errorf("OpenPipeWireRemote: %w", err)
	}
	return os.NewFile(uintptr(fd), "pipewire"), nil
}

var noOpts = map[string]dbus.Variant{}

func (p *Portal) PointerMotionAbs(x, y float64) error {
	return p.obj.Call(ifaceRD+".NotifyPointerMotionAbsolute", 0, p.session, noOpts, p.Stream.NodeID, x, y).Err
}

func (p *Portal) PointerButton(button int32, pressed bool) error {
	return p.obj.Call(ifaceRD+".NotifyPointerButton", 0, p.session, noOpts, button, boolState(pressed)).Err
}

// PointerAxis: scroll halus dalam satuan piksel (dari geser dua jari di HP).
// finish=true menandai jari diangkat, supaya aplikasi GTK melanjutkan scroll
// secara kinetik seperti di touchpad.
func (p *Portal) PointerAxis(dx, dy float64, finish bool) error {
	opts := map[string]dbus.Variant{"finish": dbus.MakeVariant(finish)}
	return p.obj.Call(ifaceRD+".NotifyPointerAxis", 0, p.session, opts, dx, dy).Err
}

// axis 0 = vertikal, 1 = horizontal; steps positif = bawah/kanan.
func (p *Portal) PointerAxisDiscrete(axis uint32, steps int32) error {
	return p.obj.Call(ifaceRD+".NotifyPointerAxisDiscrete", 0, p.session, noOpts, axis, steps).Err
}

func (p *Portal) KeyboardKeycode(code int32, pressed bool) error {
	return p.obj.Call(ifaceRD+".NotifyKeyboardKeycode", 0, p.session, noOpts, code, boolState(pressed)).Err
}

// KeyboardKeysym mengetik berdasarkan karakter (keysym X11), bukan posisi
// tombol. Dipakai untuk teks dari keyboard virtual HP. Mutter sendiri yang
// mencari tombol + Shift/AltGr yang cocok di layout Ubuntu.
func (p *Portal) KeyboardKeysym(keysym int32, pressed bool) error {
	return p.obj.Call(ifaceRD+".NotifyKeyboardKeysym", 0, p.session, noOpts, keysym, boolState(pressed)).Err
}

// ScreenLocked: apakah layar GNOME sedang terkunci.
func (p *Portal) ScreenLocked() bool {
	var active bool
	err := p.conn.Object("org.gnome.ScreenSaver", "/org/gnome/ScreenSaver").
		Call("org.gnome.ScreenSaver.GetActive", 0).Store(&active)
	return err == nil && active
}

func (p *Portal) Close() {
	if p.session != "" {
		_ = p.conn.Object(portalDest, p.session).Call(ifaceSess+".Close", 0).Err
	}
	_ = p.conn.Close()
}

func boolState(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

func readToken(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func writeToken(path, tok string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(tok+"\n"), 0o600)
}

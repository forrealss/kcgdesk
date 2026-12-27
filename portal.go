//go:build linux

package main

// Sesi xdg-desktop-portal: RemoteDesktop (input) + ScreenCast (layar).
// Ini jalur resmi Wayland: compositor yang memberi izin, bukan kita yang
// membobol. Sesi (dan indikator "berbagi layar" di top bar GNOME) hanya dibuka
// selama ada yang me-remote. Izinnya disimpan lewat restore token, jadi membuka
// sesi berikutnya tidak memunculkan dialog.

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
	ifaceClip  = "org.freedesktop.portal.Clipboard"

	deviceKeyboard      = 1
	devicePointer       = 2
	sourceMonitor       = 1
	cursorEmbedded      = 2 // kursor ikut digambar di video
	persistUntilRevoked = 2 // izin disimpan sampai dicabut user
)

var (
	errLocked       = errors.New("layar laptop sedang terkunci; buka kuncinya dulu")
	errNeedApproval = errors.New("izin berbagi layar perlu disetujui ulang di laptop (matikan lalu nyalakan kcgdesk di laptop)")
	errNoSession    = errors.New("berbagi layar sedang tidak aktif")
	errTimeout      = errors.New("tidak ada jawaban")
)

type Portal struct {
	conn      *dbus.Conn
	obj       dbus.BusObject
	sender    string
	tokenFile string

	// Closed menerima sinyal kalau GNOME menutup sesi yang sedang aktif
	// (tombol Stop di indikator, atau layar dikunci), bukan saat kita sendiri
	// yang menutupnya.
	Closed chan struct{}
	// OnSharing dipanggil saat berbagi layar mulai (true) atau berhenti (false).
	OnSharing func(active bool)
	// OnClipboardState dipanggil setiap sesi dibuka, dengan status clipboard
	// (lihat ClipboardState); untuk aplikasi kcgdesk di laptop.
	OnClipboardState func(state string)

	locked  func() bool // layar GNOME sedang terkunci
	openMu  sync.Mutex  // satu pembukaan sesi pada satu waktu
	mu      sync.Mutex  // melindungi field di bawah
	session dbus.ObjectPath
	stream  Stream
	ours    map[dbus.ObjectPath]bool // sesi yang sengaja kita tutup sendiri
	waiters map[dbus.ObjectPath]chan *dbus.Signal
	clip    portalClip // clipboard sesi (portal_clipboard.go)
	input   remoteInput
}

// remoteInput mencatat input yang dikirim HP. GNOME hanya tahu kapan input
// terakhir masuk, bukan asalnya; dengan catatan ini mode layar mati bisa
// membedakan sentuhan di laptop dari input HP (lihat screenoff.go).
type remoteInput struct {
	mu   sync.Mutex
	busy int            // panggilan ke GNOME yang belum dijawab
	keys map[int32]bool // tombol keyboard yang sedang ditahan
	last time.Time
}

func (r *remoteInput) sending(delta int) {
	r.mu.Lock()
	r.busy += delta
	r.last = time.Now()
	r.mu.Unlock()
}

func (r *remoteInput) key(code int32, pressed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !pressed {
		delete(r.keys, code)
		return
	}
	if r.keys == nil {
		r.keys = map[int32]bool{}
	}
	r.keys[code] = true
}

func (r *remoteInput) reset() {
	r.mu.Lock()
	r.keys = nil // GNOME melepas semua tombol saat sesi ditutup
	r.mu.Unlock()
}

// RemoteInput: kapan HP terakhir mengirim input, dan apakah inputnya masih
// berlangsung (tombol keyboard ditahan paling lama semenit, supaya tombol yang
// tersangkut tidak membuat laptop mengabaikan sentuhan selamanya).
func (p *Portal) RemoteInput() (last time.Time, held bool) {
	r := &p.input
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last, r.busy > 0 || (len(r.keys) > 0 && time.Since(r.last) < time.Minute)
}

func newToken() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "kcgdesk_" + hex.EncodeToString(b)
}

// NewPortal menyambung ke session bus. Belum ada sesi berbagi layar yang dibuka.
// locked: apakah layar GNOME sedang terkunci.
func NewPortal(tokenFile string, locked func() bool) (*Portal, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("session bus: %w (jalankan di dalam sesi grafis yang sudah login)", err)
	}
	p := &Portal{
		conn:      conn,
		obj:       conn.Object(portalDest, portalPath),
		sender:    strings.ReplaceAll(strings.TrimPrefix(conn.Names()[0], ":"), ".", "_"),
		tokenFile: tokenFile,
		locked:    locked,
		Closed:    make(chan struct{}, 1),
		ours:      map[dbus.ObjectPath]bool{},
		waiters:   map[dbus.ObjectPath]chan *dbus.Signal{},
	}
	if err := conn.AddMatchSignal(dbus.WithMatchSender(portalDest),
		dbus.WithMatchInterface(ifaceSess), dbus.WithMatchMember("Closed")); err != nil {
		_ = conn.Close()
		return nil, err
	}
	// Sinyal clipboard (isi clipboard laptop berubah, aplikasi minta isi dari HP).
	if err := conn.AddMatchSignal(dbus.WithMatchSender(portalDest), dbus.WithMatchInterface(ifaceClip)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)
	go p.dispatch(signals)
	return p, nil
}

// Setup memastikan izin tersimpan dan masih berlaku. Dipanggil saat kcgdesk
// baru menyala (biasanya tepat setelah login, saat ada orang di depan laptop):
// sesi dibuka lalu langsung ditutup. Dengan restore token yang berlaku, ini
// senyap (indikator hanya berkedip sekejap); tanpa token, dialog izin muncul.
func (p *Portal) Setup() error {
	if err := p.open(5*time.Minute, true); err != nil {
		return err
	}
	p.closeCurrent(true)
	log.Println("portal: izin berbagi layar tersimpan; layar baru dibagikan saat ada yang tersambung")
	return nil
}

// Open membuka sesi berbagi layar kalau belum terbuka, memakai restore token
// (tanpa dialog). Kalau ternyata dialog izin muncul (token tidak berlaku lagi)
// dan tidak dijawab dalam startTimeout, Open menyerah dengan errNeedApproval.
func (p *Portal) Open(startTimeout time.Duration) error { return p.open(startTimeout, false) }

func (p *Portal) open(startTimeout time.Duration, quiet bool) error {
	p.openMu.Lock()
	defer p.openMu.Unlock()
	if p.Active() {
		return nil
	}
	if p.locked() {
		return errLocked // GNOME menolak sesi remote baru selama layar terkunci
	}

	// 1. CreateSession
	res, err := p.request(ifaceRD, "CreateSession", map[string]dbus.Variant{
		"session_handle_token": dbus.MakeVariant(newToken()),
	}, 30*time.Second)
	if err != nil {
		return err
	}
	var session dbus.ObjectPath
	switch v := res["session_handle"].Value().(type) {
	case string:
		session = dbus.ObjectPath(v)
	case dbus.ObjectPath:
		session = v
	default:
		return errors.New("CreateSession: session_handle tidak ada")
	}
	ok := false
	defer func() {
		if !ok { // gagal di tengah jalan: tutup sesi setengah jadi (sekaligus dialognya)
			p.closePath(session)
		}
	}()

	// 2. SelectDevices: persist_mode & restore_token untuk sesi RemoteDesktop ada di sini
	devOpts := map[string]dbus.Variant{
		"types":        dbus.MakeVariant(uint32(deviceKeyboard | devicePointer)),
		"persist_mode": dbus.MakeVariant(uint32(persistUntilRevoked)),
	}
	usedToken := false
	if tok := readToken(p.tokenFile); tok != "" {
		devOpts["restore_token"] = dbus.MakeVariant(tok)
		usedToken = true
	}
	if _, err := p.request(ifaceRD, "SelectDevices", devOpts, 30*time.Second, session); err != nil {
		return err
	}

	// 3. SelectSources: satu monitor, kursor ditanam di video
	if _, err := p.request(ifaceSC, "SelectSources", map[string]dbus.Variant{
		"types":       dbus.MakeVariant(uint32(sourceMonitor)),
		"multiple":    dbus.MakeVariant(false),
		"cursor_mode": dbus.MakeVariant(uint32(cursorEmbedded)),
	}, 30*time.Second, session); err != nil {
		return err
	}

	// Clipboard harus diminta sebelum Start. Dialog izin lalu menampilkan
	// saklar clipboard; dengan restore token, GNOME memakai pilihan yang
	// tersimpan bersama izin itu. Gagal = portal belum mendukung clipboard.
	clipAsked := p.obj.Call(ifaceClip+".RequestClipboard", 0, session, map[string]dbus.Variant{}).Err == nil

	// 4. Start: dialog "Izinkan" hanya muncul kalau token tidak ada / tidak berlaku
	if !usedToken {
		log.Println("portal: meminta izin berbagi layar (setujui dialog di layar laptop)...")
	}
	res, err = p.request(ifaceRD, "Start", map[string]dbus.Variant{}, startTimeout, session, "")
	if errors.Is(err, errTimeout) && usedToken {
		// Dialog muncul padahal token dipakai: token sudah tidak berlaku. Buang,
		// supaya kcgdesk berikutnya menyala memunculkan dialog untuk disetujui.
		_ = os.Remove(p.tokenFile)
		return errNeedApproval
	}
	if err != nil {
		return err
	}

	var devices uint32
	if v, ok := res["devices"]; ok {
		devices, _ = v.Value().(uint32)
	}
	if devices&(deviceKeyboard|devicePointer) != deviceKeyboard|devicePointer {
		log.Printf("portal: PERINGATAN kontrol keyboard/mouse tidak diizinkan (devices=%d). "+
			"Jalankan kcgdesk -reset lalu aktifkan \"Allow remote interaction\" di dialog.", devices)
	}
	// Token hanya sekali pakai: selalu simpan yang baru.
	if v, ok := res["restore_token"]; ok {
		if tok, _ := v.Value().(string); tok != "" {
			if err := writeToken(p.tokenFile, tok); err != nil {
				log.Printf("portal: gagal menyimpan restore token: %v", err)
			}
		}
	}

	var streams []struct {
		NodeID uint32
		Props  map[string]dbus.Variant
	}
	sv, has := res["streams"]
	if !has {
		return errors.New("Start: tidak ada stream layar")
	}
	if err := dbus.Store([]interface{}{sv.Value()}, &streams); err != nil || len(streams) == 0 {
		return fmt.Errorf("Start: stream tidak terbaca: %v", err)
	}
	st := Stream{NodeID: streams[0].NodeID}
	if size, ok := streams[0].Props["size"]; ok {
		var wh struct{ W, H int32 }
		if err := dbus.Store([]interface{}{size.Value()}, &wh); err == nil {
			st.Width, st.Height = wh.W, wh.H
		}
	}
	if st.Width <= 0 || st.Height <= 0 {
		return errors.New("Start: ukuran stream tidak diketahui")
	}

	clipOn := false
	if v, ok := res["clipboard_enabled"]; ok {
		clipOn, _ = v.Value().(bool)
	}

	ok = true
	p.mu.Lock()
	p.session, p.stream = session, st
	state := p.clip.started(clipAsked, clipOn)
	p.mu.Unlock()
	if state == clipStateOff {
		log.Println("portal: clipboard belum diizinkan; izinkan lewat aplikasi kcgdesk di laptop (baris Clipboard)")
	}
	if p.OnClipboardState != nil {
		p.OnClipboardState(state)
	}
	if !quiet {
		log.Printf("berbagi layar aktif (node=%d, %dx%d)", st.NodeID, st.Width, st.Height)
		if p.OnSharing != nil {
			p.OnSharing(true)
		}
	}
	return nil
}

// CloseSession menutup sesi berbagi layar; indikator GNOME hilang.
func (p *Portal) CloseSession() { p.closeCurrent(false) }

func (p *Portal) closeCurrent(quiet bool) {
	p.mu.Lock()
	s := p.session
	p.session = ""
	p.mu.Unlock()
	p.input.reset()
	if s == "" {
		return
	}
	p.closePath(s)
	p.clipSessionEnded()
	if !quiet {
		log.Println("berbagi layar dimatikan (tidak ada yang tersambung)")
		if p.OnSharing != nil {
			p.OnSharing(false)
		}
	}
}

func (p *Portal) closePath(s dbus.ObjectPath) {
	p.mu.Lock()
	p.ours[s] = true
	p.mu.Unlock()
	_ = p.conn.Object(portalDest, s).Call(ifaceSess+".Close", 0).Err
}

func (p *Portal) Active() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.session != ""
}

// CurrentStream: stream layar sesi yang sedang aktif.
func (p *Portal) CurrentStream() Stream {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stream
}

func (p *Portal) current() (dbus.ObjectPath, Stream, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session == "" {
		return "", Stream{}, errNoSession
	}
	return p.session, p.stream, nil
}

func (p *Portal) dispatch(signals chan *dbus.Signal) {
	for sig := range signals {
		switch sig.Name {
		case ifaceSess + ".Closed":
			p.mu.Lock()
			ours := p.ours[sig.Path]
			delete(p.ours, sig.Path)
			current := sig.Path == p.session
			if current {
				p.session = ""
			}
			p.mu.Unlock()
			if current && !ours {
				p.input.reset()
				p.clipSessionEnded()
				if p.OnSharing != nil {
					p.OnSharing(false)
				}
				select {
				case p.Closed <- struct{}{}:
				default:
				}
			}
		case ifaceReq + ".Response":
			p.mu.Lock()
			ch := p.waiters[sig.Path]
			p.mu.Unlock()
			if ch != nil {
				select {
				case ch <- sig:
				default:
				}
			}
		case ifaceClip + ".SelectionOwnerChanged":
			if len(sig.Body) >= 2 {
				sess, _ := sig.Body[0].(dbus.ObjectPath)
				opts, _ := sig.Body[1].(map[string]dbus.Variant)
				go p.clipOwnerChanged(sess, opts) // membaca isi bisa menunggu aplikasi sumber
			}
		case ifaceClip + ".SelectionTransfer":
			if len(sig.Body) >= 3 {
				sess, _ := sig.Body[0].(dbus.ObjectPath)
				serial, _ := sig.Body[2].(uint32)
				go p.clipTransfer(sess, serial)
			}
		}
	}
}

// request memanggil method portal yang asinkron, lalu menunggu sinyal Response
// paling lama timeout. Argumen options (a{sv}) selalu yang terakhir.
func (p *Portal) request(iface, method string, opts map[string]dbus.Variant, timeout time.Duration, args ...interface{}) (map[string]dbus.Variant, error) {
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
	case <-time.After(timeout):
		return nil, fmt.Errorf("%s: %w dalam %s", method, errTimeout, timeout)
	}
}

// OpenPipeWire memberi fd koneksi PipeWire baru untuk stream layar.
// Boleh dipanggil berulang; tiap pipeline butuh fd sendiri.
func (p *Portal) OpenPipeWire() (*os.File, error) {
	s, _, err := p.current()
	if err != nil {
		return nil, err
	}
	var fd dbus.UnixFD
	if err := p.obj.Call(ifaceSC+".OpenPipeWireRemote", 0, s, map[string]dbus.Variant{}).Store(&fd); err != nil {
		return nil, fmt.Errorf("OpenPipeWireRemote: %w", err)
	}
	return os.NewFile(uintptr(fd), "pipewire"), nil
}

var noOpts = map[string]dbus.Variant{}

// notify memanggil method Notify* portal pada sesi yang sedang aktif.
func (p *Portal) notify(method string, args ...interface{}) error {
	s, _, err := p.current()
	if err != nil {
		return err
	}
	p.input.sending(1)
	defer p.input.sending(-1)
	return p.obj.Call(ifaceRD+"."+method, 0, append([]interface{}{s}, args...)...).Err
}

// PointerMotion: nx, ny 0..1 di layar Ubuntu, diubah ke piksel logis stream.
func (p *Portal) PointerMotion(nx, ny float64) error {
	s, st, err := p.current()
	if err != nil {
		return err
	}
	x, y := nx*float64(st.Width-1), ny*float64(st.Height-1)
	p.input.sending(1)
	defer p.input.sending(-1)
	return p.obj.Call(ifaceRD+".NotifyPointerMotionAbsolute", 0, s, noOpts, st.NodeID, x, y).Err
}

func (p *Portal) PointerButton(button int32, pressed bool) error {
	return p.notify("NotifyPointerButton", noOpts, button, boolState(pressed))
}

// PointerAxis: scroll halus dalam satuan piksel (dari geser dua jari di HP).
// finish=true menandai jari diangkat, supaya aplikasi GTK melanjutkan scroll
// secara kinetik seperti di touchpad.
func (p *Portal) PointerAxis(dx, dy float64, finish bool) error {
	return p.notify("NotifyPointerAxis", map[string]dbus.Variant{"finish": dbus.MakeVariant(finish)}, dx, dy)
}

// axis 0 = vertikal, 1 = horizontal; steps positif = bawah/kanan.
func (p *Portal) PointerAxisDiscrete(axis uint32, steps int32) error {
	return p.notify("NotifyPointerAxisDiscrete", noOpts, axis, steps)
}

func (p *Portal) KeyboardKeycode(code int32, pressed bool) error {
	p.input.key(code, pressed)
	return p.notify("NotifyKeyboardKeycode", noOpts, code, boolState(pressed))
}

// KeyboardKeysym mengetik berdasarkan karakter (keysym X11), bukan posisi
// tombol. Dipakai untuk teks dari keyboard virtual HP. Mutter sendiri yang
// mencari tombol + Shift/AltGr yang cocok di layout Ubuntu.
func (p *Portal) KeyboardKeysym(keysym int32, pressed bool) error {
	return p.notify("NotifyKeyboardKeysym", noOpts, keysym, boolState(pressed))
}

// TypeRune mengetik satu karakter lewat keysym (tekan lalu lepas).
func (p *Portal) TypeRune(r rune) error {
	ks := runeToKeysym(r)
	if err := p.KeyboardKeysym(ks, true); err != nil {
		return err
	}
	return p.KeyboardKeysym(ks, false)
}

// runeToKeysym: Latin-1 langsung sama dengan keysym-nya; karakter Unicode
// lain memakai bentuk 0x01000000 + codepoint (aturan keysym X11).
func runeToKeysym(r rune) int32 {
	switch {
	case r == '\n' || r == '\r':
		return 0xff0d // Return
	case r == '\t':
		return 0xff09 // Tab
	case (r >= 0x20 && r <= 0x7e) || (r >= 0xa0 && r <= 0xff):
		return int32(r)
	default:
		return 0x01000000 | int32(r)
	}
}

func (p *Portal) Close() {
	p.closeCurrent(true)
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

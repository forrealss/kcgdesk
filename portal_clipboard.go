//go:build linux

package main

// Clipboard lewat portal (org.freedesktop.portal.Clipboard), menempel pada
// sesi RemoteDesktop yang sedang terbuka:
//   - isi clipboard laptop berubah: sinyal SelectionOwnerChanged, lalu
//     SelectionRead memberi fd untuk membaca isinya;
//   - teks dari HP: SetSelection mengumumkan kita sebagai pemilik clipboard;
//     saat aplikasi menempel, sinyal SelectionTransfer meminta isinya, yang
//     ditulis lewat fd dari SelectionWrite, diakhiri SelectionWriteDone.

import (
	"errors"
	"io"
	"log"
	"os"
	"time"

	"github.com/godbus/dbus/v5"
)

// portalClip: status clipboard sesi portal. Dilindungi Portal.mu.
type portalClip struct {
	state   string    // clipStateOn / Off / Unsupported; "" = belum ada sesi
	enabled bool      // sesi sekarang boleh memakai clipboard
	start   time.Time // sesi dibuka
	seen    bool      // sinyal isi clipboard pertama sudah diterima
	out     string    // teks dari HP yang sedang kita tawarkan sebagai isi clipboard
	fn      func(c clipText, init bool)
}

// started dipanggil setiap sesi baru dibuka; mengembalikan statusnya.
func (c *portalClip) started(asked, enabled bool) string {
	switch {
	case !asked:
		c.state = clipStateUnsupported
	case enabled:
		c.state = clipStateOn
	default:
		c.state = clipStateOff
	}
	c.enabled = asked && enabled
	c.start, c.seen, c.out = time.Now(), false, ""
	return c.state
}

var errClipOff = errors.New("clipboard belum diizinkan di laptop")

// ClipboardState: status clipboard dari sesi terakhir (untuk status.json).
func (p *Portal) ClipboardState() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.clip.state
}

// ClipState memenuhi clipboardBackend.
func (p *Portal) ClipState() (bool, string) {
	switch p.ClipboardState() {
	case clipStateOn:
		return true, ""
	case clipStateOff:
		return false, "Clipboard belum diizinkan di laptop. Di laptop, buka aplikasi kcgdesk lalu klik Izinkan di baris Clipboard."
	default:
		return false, "Clipboard belum didukung Ubuntu di laptop ini."
	}
}

func (p *Portal) SetClipboardHandler(fn func(c clipText, init bool)) {
	p.mu.Lock()
	p.clip.fn = fn
	p.mu.Unlock()
}

// WatchClipboard: di Ubuntu clipboard otomatis terpantau selama sesi portal terbuka.
func (p *Portal) WatchClipboard(bool) {}

// SetClipboard menjadikan teks dari HP isi clipboard laptop.
func (p *Portal) SetClipboard(text string) error {
	s, _, err := p.current()
	if err != nil {
		return err
	}
	p.mu.Lock()
	on := p.clip.enabled
	if on {
		p.clip.out = text
	}
	p.mu.Unlock()
	if !on {
		return errClipOff
	}
	return p.obj.Call(ifaceClip+".SetSelection", 0, s, map[string]dbus.Variant{
		"mime_types": dbus.MakeVariant(textMimes),
	}).Err
}

// clipOwnerChanged: isi clipboard laptop berubah.
func (p *Portal) clipOwnerChanged(sess dbus.ObjectPath, opts map[string]dbus.Variant) {
	p.mu.Lock()
	ok := sess == p.session && p.clip.enabled && p.clip.fn != nil
	fn := p.clip.fn
	// Sinyal pertama sesaat setelah sesi dibuka = isi yang sudah ada sebelumnya.
	init := !p.clip.seen && time.Since(p.clip.start) < 3*time.Second
	p.clip.seen = true
	p.mu.Unlock()
	if !ok {
		return
	}
	if v, has := opts["session_is_owner"]; has {
		if own, _ := v.Value().(bool); own {
			return // isinya teks dari HP sendiri
		}
	}
	var mimes []string
	if v, has := opts["mime_types"]; has {
		mimes, _ = v.Value().([]string)
	}
	mime := pickTextMime(mimes)
	if mime == "" {
		fn(clipText{}, false) // clipboard kosong atau bukan teks: lupakan teks lama
		return
	}
	text, cut, err := p.readSelection(sess, mime)
	if err != nil {
		log.Printf("clipboard: isi clipboard laptop tidak terbaca: %v", err)
		return
	}
	if text != "" {
		fn(clipText{Text: text, Secret: hasSecretHint(mimes), Cut: cut}, init)
	}
}

// readSelection membaca isi clipboard laptop (paling lama 3 detik).
func (p *Portal) readSelection(sess dbus.ObjectPath, mime string) (string, bool, error) {
	var fd dbus.UnixFD
	if err := p.obj.Call(ifaceClip+".SelectionRead", 0, sess, mime).Store(&fd); err != nil {
		return "", false, err
	}
	f := os.NewFile(uintptr(fd), "clipboard")
	defer f.Close()
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(f, maxClipBytes+4))
		ch <- result{b, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return "", false, r.err
		}
		text, cut := limitClip(string(r.b))
		return text, cut, nil
	case <-time.After(3 * time.Second):
		return "", false, errors.New("aplikasi sumber tidak mengirim isinya")
	}
}

// clipSessionEnded: sesi portal ditutup, isi clipboard tidak terpantau lagi.
func (p *Portal) clipSessionEnded() {
	p.mu.Lock()
	fn := p.clip.fn
	p.clip.enabled, p.clip.out = false, ""
	p.mu.Unlock()
	if fn != nil {
		fn(clipText{}, false)
	}
}

// clipTransfer: aplikasi di laptop menempel teks dari HP; kirim isinya.
func (p *Portal) clipTransfer(sess dbus.ObjectPath, serial uint32) {
	p.mu.Lock()
	text, current := p.clip.out, sess == p.session
	p.mu.Unlock()
	ok := false
	if current {
		var fd dbus.UnixFD
		if err := p.obj.Call(ifaceClip+".SelectionWrite", 0, sess, serial).Store(&fd); err == nil {
			f := os.NewFile(uintptr(fd), "clipboard")
			_, werr := io.WriteString(f, text)
			cerr := f.Close()
			ok = werr == nil && cerr == nil
		} else {
			log.Printf("clipboard: SelectionWrite: %v", err)
		}
	}
	_ = p.obj.Call(ifaceClip+".SelectionWriteDone", 0, sess, serial, ok).Err
}

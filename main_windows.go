//go:build windows

package main

// kcgdesk untuk Windows: aplikasi di system tray. Selama "Aktif" menyala,
// agent (port viewer di alamat Tailscale, WebRTC, capture FFmpeg) jalan di
// dalam proses ini. Pengaturan lewat panel kontrol lokal (control.go) yang
// dibuka di browser dari ikon tray.
//
// File per pengguna:
//   %AppData%\kcgdesk\env            hash password (sama formatnya dengan Linux)
//   %LocalAppData%\kcgdesk\kcgdesk.log  log, untuk melacak masalah

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

const (
	defaultAddr    = "tailscale:8090"
	defaultEncoder = "auto"
	encoderHelp    = "encoder H.264: auto, nvenc, qsv, amf, mf, x264, mf-sw, openh264"
)

// instanceMutex dipegang selama kcgdesk jalan: satu kcgdesk per pengguna.
var instanceMutex windows.Handle

func run(o options) {
	setDPIAware()
	dataDir, err := os.UserCacheDir() // %LocalAppData%
	if err != nil {
		dataDir = os.TempDir()
	}
	dataDir = filepath.Join(dataDir, "kcgdesk")
	_ = os.MkdirAll(dataDir, 0o700)
	panelFile := filepath.Join(dataDir, "panel.url")

	// Sudah jalan? Buka panelnya saja (mis. ikon Start Menu diklik lagi).
	h, err := windows.CreateMutex(nil, false, utf16Ptr(`Local\kcgdesk`))
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if !o.autostart {
			if b, err := os.ReadFile(panelFile); err == nil {
				shellOpen(strings.TrimSpace(string(b)))
			}
		}
		return
	}
	instanceMutex = h

	setupLog(dataDir)
	log.Printf("kcgdesk %s mulai", version)
	if o.setPassword {
		messageBox("kcgdesk", "Di Windows, password diatur dari panel kcgdesk: klik ikon kcgdesk di system tray (pojok kanan bawah).", mbIconInfo)
		return
	}

	cfgDir, err := os.UserConfigDir() // %AppData%
	if err != nil {
		fatalBox(err)
		return
	}
	a := &winApp{o: o, cfgDir: filepath.Join(cfgDir, "kcgdesk"), dataDir: dataDir, panelFile: panelFile,
		kick: make(chan struct{}, 1), want: true, state: "starting"}
	a.envPath = filepath.Join(a.cfgDir, "env")
	// Ikon dibuat paling awal: status dari bagian lain langsung tercermin di sana.
	a.tray = newTray()
	a.tray.IconFiles = iconFiles(dataDir)
	a.tray.OnClick = a.openPanel
	a.tray.OnBalloonClick = a.openPanel
	a.tray.Menu = a.menu
	a.tray.OnEndSession = a.shutdown
	a.desk = &winDesktop{OnSharing: a.setSharing}
	if a.starter, err = newFFmpegStarter(a.desk, o.encoder); err != nil {
		fatalBox(err)
		return
	}
	a.firstRun()
	if a.ctrl, err = startControl(a); err != nil {
		fatalBox(err)
		return
	}
	_ = writeAtomic(panelFile, []byte(a.ctrl.URL()))

	go a.supervise()

	if !a.hasPassword() {
		if o.autostart {
			a.tray.Notify("kcgdesk belum siap", "Password belum diatur. Klik di sini untuk mengatur.")
		} else {
			a.openPanel()
		}
	}
	if err := a.tray.Run(); err != nil {
		log.Printf("tray: %v", err)
		fatalBox(fmt.Errorf("ikon system tray tidak bisa dibuat: %w", err))
	}
	a.shutdown()
}

func setupLog(dir string) {
	p := filepath.Join(dir, "kcgdesk.log")
	if fi, err := os.Stat(p); err == nil && fi.Size() > 5<<20 {
		_ = os.Rename(p, p+".1")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		log.SetOutput(io.Discard)
		return
	}
	log.SetOutput(f)
	log.SetFlags(log.Ldate | log.Ltime)
}

func fatalBox(err error) {
	log.Printf("berhenti: %v", err)
	messageBox("kcgdesk", "kcgdesk tidak bisa jalan:\n\n"+err.Error(), mbIconError)
}

type winApp struct {
	o                  options
	cfgDir, envPath    string
	dataDir, panelFile string
	desk               *winDesktop
	starter            *ffmpegStarter
	ctrl               *controlServer
	tray               *tray
	kick               chan struct{}

	// Hanya dipakai goroutine supervise.
	agentHost string
	tsSince   time.Time

	mu       sync.Mutex
	want     bool // pengguna ingin kcgdesk menyala
	agent    *viewerAgent
	state    string
	msg      string
	url      string
	viewers  int
	sharing  bool
	restart  bool
	locked   bool
	retryAt  time.Time
	quitting bool
	stopOnce sync.Once
}

// firstRun: saat pertama kali dipakai, nyalakan otomatis saat login.
func (a *winApp) firstRun() {
	marker := filepath.Join(a.cfgDir, "windows-setup")
	if _, err := os.Stat(marker); err == nil {
		return
	}
	if err := setAutostart(true); err != nil {
		log.Printf("autostart: %v", err)
	}
	_ = os.MkdirAll(a.cfgDir, 0o700)
	_ = os.WriteFile(marker, []byte("autostart diatur saat pertama dipakai\n"), 0o600)
}

func (a *winApp) hasPassword() bool {
	return readEnvFile(a.envPath)["DESK_PASSWORD_HASH"] != ""
}

func (a *winApp) wake() {
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

func (a *winApp) supervise() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		a.reconcile()
		select {
		case <-a.kick:
		case <-t.C:
		}
		a.mu.Lock()
		q := a.quitting
		a.mu.Unlock()
		if q {
			return
		}
	}
}

// reconcile menyamakan agent dengan keadaan yang diinginkan: dinyalakan,
// dimatikan, atau dinyalakan ulang (password baru, alamat Tailscale berubah).
func (a *winApp) reconcile() {
	hash := readEnvFile(a.envPath)["DESK_PASSWORD_HASH"]
	host, port, err := net.SplitHostPort(a.o.addr)
	if err != nil {
		a.setState("error", "alamat -addr tidak valid: "+err.Error())
		return
	}
	tsMode := host == "tailscale"
	if tsMode {
		host = ""
		if ip := tailscaleIPv4(); ip != nil {
			host = ip.String()
		}
	}

	a.mu.Lock()
	want := a.want && !a.quitting
	restart := a.restart
	a.restart = false
	ag := a.agent
	retryAt := a.retryAt
	a.mu.Unlock()

	if ag != nil {
		select {
		case err := <-ag.Served:
			log.Printf("port viewer berhenti: %v", err)
			restart = true
		default:
		}
		if !want || restart || hash == "" || (tsMode && host != a.agentHost) {
			a.stopAgent()
			ag = nil
		}
	}

	// Layar dikunci: putuskan viewer (seperti di GNOME). Mereka tersambung
	// lagi sendiri setelah layar dibuka.
	locked := sessionLocked()
	a.mu.Lock()
	justLocked := locked && !a.locked
	a.locked = locked
	viewers := a.viewers
	a.mu.Unlock()
	if ag != nil && justLocked && viewers > 0 {
		log.Println("layar terkunci: viewer diputus sampai layar dibuka")
		ag.DisconnectAll()
	}

	if !tsMode || host != "" {
		a.tsSince = time.Time{}
	}
	switch {
	case !want:
		a.setState("off", "")
	case hash == "":
		a.setState("no-password", "")
	case ag != nil:
		a.setState("ready", "")
	case tsMode && host == "":
		a.setState("waiting-tailscale", "")
		if a.tsSince.IsZero() {
			a.tsSince = time.Now()
		} else if time.Since(a.tsSince) > time.Minute {
			a.tsSince = time.Now().Add(time.Hour) // ingatkan lagi sejam kemudian
			a.tray.Notify("kcgdesk menunggu Tailscale",
				"Buka aplikasi Tailscale dan login dengan akun yang sama seperti di HP-mu.")
		}
	case time.Now().Before(retryAt):
		// baru gagal; tunggu sebentar sebelum mencoba lagi
	default:
		a.setState("starting", "")
		if err := a.startAgent(hash, host, port, tsMode); err != nil {
			log.Printf("gagal menyalakan kcgdesk: %v", err)
			a.mu.Lock()
			a.retryAt = time.Now().Add(10 * time.Second)
			a.mu.Unlock()
			a.setState("error", err.Error())
		} else {
			a.setState("ready", "")
		}
	}
}

func (a *winApp) startAgent(hash, host, port string, tsMode bool) error {
	access, err := newAuth("", hash)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		return fmt.Errorf("port %s tidak bisa dibuka: %w", port, err)
	}
	ag, err := startViewerAgent(agentParams{ln: ln, tsOnly: tsMode, access: access, desk: a.desk,
		starter: a.starter, bitrate: a.o.bitrate, fps: a.o.fps, audio: newAudioBackend(), clip: newWinClipboard(a.tray.Window),
		battery: readBattery, lan: sameNetwork, onViewers: a.setViewers, onConnect: a.viewerConnected})
	if err != nil {
		ln.Close()
		return err
	}
	url := ""
	if eps := viewerEndpoints(ln.Addr().(*net.TCPAddr), "", ""); len(eps) > 0 {
		url = eps[0].link
	}
	a.mu.Lock()
	a.agent, a.url = ag, url
	a.mu.Unlock()
	a.agentHost = host
	log.Printf("kcgdesk siap: %s", url)
	return nil
}

func (a *winApp) stopAgent() {
	a.mu.Lock()
	ag := a.agent
	a.agent, a.url, a.viewers = nil, "", 0
	a.mu.Unlock()
	if ag != nil {
		ag.Close()
		log.Println("kcgdesk dimatikan")
	}
	a.refreshTray()
}

func (a *winApp) setState(state, msg string) {
	a.mu.Lock()
	a.state, a.msg = state, msg
	a.mu.Unlock()
	a.refreshTray()
}

// setViewers: jumlah dibaca ulang dari capturer, karena pemberitahuan datang
// dari goroutine terpisah dan bisa tiba tidak berurutan.
func (a *winApp) setViewers(int) {
	a.mu.Lock()
	n := 0
	if a.agent != nil {
		n = a.agent.capt.Viewers()
	}
	a.viewers = n
	a.mu.Unlock()
	a.refreshTray()
}

func (a *winApp) setSharing(on bool) {
	a.mu.Lock()
	a.sharing = on
	a.mu.Unlock()
	a.refreshTray()
}

func (a *winApp) viewerConnected(remote string) {
	log.Printf("viewer tersambung dari %s", remote)
	a.tray.Notify("PC ini sedang di-remote",
		"Tersambung dari "+remote+" lewat kcgdesk. Klik kanan ikon kcgdesk untuk menghentikan.")
}

func (a *winApp) refreshTray() {
	if a.tray == nil {
		return
	}
	a.mu.Lock()
	text, active := shortState(a.state, a.viewers), a.viewers > 0
	a.mu.Unlock()
	a.tray.SetState(active, "kcgdesk: "+text)
}

func shortState(state string, viewers int) string {
	switch state {
	case "off":
		return "mati"
	case "no-password":
		return "password belum diatur"
	case "waiting-tailscale":
		return "menunggu Tailscale"
	case "starting":
		return "menyalakan…"
	case "ready":
		if viewers > 0 {
			return fmt.Sprintf("sedang di-remote (%d perangkat)", viewers)
		}
		return "siap"
	case "error":
		return "gagal, dicoba lagi"
	}
	return state
}

func (a *winApp) openPanel() { shellOpen(a.ctrl.URL()) }

func (a *winApp) menu() []trayMenuItem {
	st := a.Status()
	items := []trayMenuItem{
		{Label: "kcgdesk: " + shortState(st.State, st.Viewers), Disabled: true},
		{Label: "Buka pengaturan", Default: true, Action: a.openPanel},
	}
	if st.Viewers > 0 {
		items = append(items, trayMenuItem{Label: "Hentikan remote sekarang", Action: a.StopRemote})
	}
	return append(items,
		trayMenuItem{Separator: true},
		trayMenuItem{Label: "Aktif", Checked: st.Active, Action: func() { a.SetActive(!st.Active) }},
		trayMenuItem{Label: "Nyalakan otomatis saat login", Checked: st.Autostart,
			Action: func() { _ = a.SetAutostart(!st.Autostart) }},
		trayMenuItem{Separator: true},
		trayMenuItem{Label: "Keluar", Action: a.quit},
	)
}

func (a *winApp) quit() {
	a.shutdown()
	a.tray.Quit()
}

func (a *winApp) shutdown() {
	a.stopOnce.Do(func() {
		a.mu.Lock()
		a.quitting = true
		a.mu.Unlock()
		a.stopAgent()
		if a.ctrl != nil {
			a.ctrl.Close()
		}
		_ = os.Remove(a.panelFile)
		log.Println("kcgdesk berhenti")
	})
}

// ---- controlBackend (panel kontrol) ----

func (a *winApp) Status() controlStatus {
	auto := autostartEnabled()
	pass := a.hasPassword()
	a.mu.Lock()
	defer a.mu.Unlock()
	return controlStatus{Active: a.want, Autostart: auto, State: a.state, Message: a.msg, URL: a.url,
		Viewers: a.viewers, Sharing: a.sharing, Password: pass, Encoder: a.starter.Encoder(), Version: version}
}

func (a *winApp) SetActive(on bool) {
	a.mu.Lock()
	a.want, a.retryAt = on, time.Time{}
	a.mu.Unlock()
	if on {
		log.Println("dinyalakan dari PC")
	} else {
		log.Println("dimatikan dari PC")
		a.stopAgent()
	}
	a.wake()
}

func (a *winApp) SetAutostart(on bool) error {
	if err := setAutostart(on); err != nil {
		log.Printf("autostart: %v", err)
		return err
	}
	log.Printf("nyala otomatis saat login: %v", on)
	return nil
}

func (a *winApp) SetPassword(pw string) error {
	if err := savePassword(a.envPath, []byte(pw)); err != nil {
		return err
	}
	log.Println("password diubah; kcgdesk dinyalakan ulang")
	a.mu.Lock()
	a.restart, a.retryAt = true, time.Time{}
	a.mu.Unlock()
	a.wake()
	return nil
}

// StopRemote: seperti tombol Stop di indikator GNOME. Semua yang me-remote
// diputus dan kcgdesk dimatikan sampai dinyalakan lagi dari PC ini.
func (a *winApp) StopRemote() {
	log.Println("remote dihentikan dari PC")
	a.SetActive(false)
	a.tray.Notify("kcgdesk dimatikan", "Remote dihentikan. Nyalakan lagi dari ikon kcgdesk kalau perlu.")
}

func (a *winApp) OpenLogs() { shellOpen(a.dataDir) }

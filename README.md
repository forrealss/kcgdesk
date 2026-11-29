# desk

Remote desktop sederhana untuk **Ubuntu GNOME di Wayland**. desk lewat jalur resmi (xdg-desktop-portal + PipeWire), jadi tidak diblokir dan tidak perlu mematikan Wayland. Viewer-nya cukup browser (WebRTC).

## Cara kerja

```
Ubuntu (agent "desk", jalan di sesi user yang sudah login)
  portal RemoteDesktop + ScreenCast ── izin sekali, lalu restore token disimpan
     │
     ├─ PipeWire ─► gst-launch: vapostproc ─► vah264enc ─► rtph264pay ─► pipe ─► Go/Pion ─► WebRTC (video)
     └─ NotifyPointer*/NotifyKeyboardKeycode ◄────────────── data channel WebRTC (input) ◄──┐
                                                                                            │
Browser: http://<ip>:8090/#token=...  ── video H.264, mouse, scroll, keyboard ──────────────┘
```

| File | Isi |
|---|---|
| `portal.go` | Sesi portal (D-Bus): CreateSession → SelectDevices → SelectSources → Start, restore token, injeksi input |
| `capture.go` | Menjalankan pipeline GStreamer selama ada viewer dan meneruskan paket RTP ke WebRTC |
| `input.go` | Menerjemahkan pesan input dari browser ke keycode/keysym evdev |
| `viewer.go` | Satu koneksi WebRTC per viewer; HTTP `/config`, `/offer`, `/bye` untuk jalur LAN |
| `quality.go` | Preset kualitas (hemat/seimbang/tajam) yang dipilih dari viewer |
| `auth.go` | Token atau password (bcrypt), pembatas tebakan, `-set-password` |
| `status.go` | File status + QR (SVG) untuk aplikasi desk di laptop |
| `ui/` | Aplikasi desk di laptop (hidup/mati, otomatis saat login, QR, password) + installer menu |
| `relay_client.go` | Mode internet: koneksi WebSocket keluar ke desk-relay di VPS |
| `main.go`, `qr.go` | Flag, alamat + QR code untuk HP, perilaku saat sesi ditutup GNOME |
| `web/` | Viewer di browser (dipakai agent dan relay) |
| `relay/` | **desk-relay**, server di VPS: HTTPS, signaling, TURN |
| `deploy/` | Unit systemd, contoh env, dan konfigurasi nginx untuk VPS |

## Kebutuhan

- Ubuntu dengan GNOME di Wayland (sudah dites di Ubuntu 26.04 / GNOME 50)
- GStreamer: `gstreamer1.0-pipewire`, `gstreamer1.0-plugins-bad` (vah264enc/openh264enc), `gstreamer1.0-plugins-good`
- Go 1.22+ untuk build
- Browser yang bisa H.264 di WebRTC: Chrome, Chromium, atau Edge. Firefox butuh plugin OpenH264.

## Build & jalan

```bash
go build -o desk .
./desk
```

Pada run pertama, GNOME menampilkan dialog izin remote desktop. **Aktifkan "Allow Remote Interaction"** (tanpa ini hanya bisa melihat, tidak bisa mengontrol), centang *Remember* kalau ada, lalu klik **Share**. Token izinnya disimpan di `~/.config/desk/restore_token`, jadi run berikutnya tidak memunculkan dialog lagi. Kalau log menulis `kontrol keyboard/mouse tidak diizinkan`, jalankan `./desk -reset` untuk memunculkan dialog lagi.

Izin tersimpan itu terikat pada identitas aplikasi, yang ditebak portal dari cara agent dijalankan. Agent yang dijalankan dari app lain, terminal, atau systemd dianggap aplikasi berbeda. Jadi saat pindah cara menjalankan, dialog muncul **sekali** lagi.

Terminal lalu mencetak alamat seperti `http://192.168.1.10:8090/#token=...` dan **QR code** untuk di-scan HP. Buka alamat itu dari perangkat lain di jaringan yang sama. Klik gambar layar supaya keyboard terkirim ke Ubuntu.

Kalau berjalan sebagai service, tampilkan lagi alamat dan QR-nya dengan:

```bash
journalctl --user -u desk.service -o cat --no-pager | tac | sed '/desk siap/q' | tac
```

### Akses dengan password (disarankan)

Secara bawaan, akses memakai token acak yang ikut di alamat dan QR (`#token=...`), jadi siapa pun yang melihat QR atau bookmark-nya bisa masuk. Dengan mode password, alamat dan QR tidak memuat rahasia apa pun, dan viewer selalu meminta password.

```bash
~/Documents/kerja/upylon/desk/desk -set-password
systemctl --user restart desk
```

- Password **hanya diatur di laptop**, minimal 8 karakter, diketik di terminal tanpa ditampilkan. Yang disimpan hanya hash bcrypt-nya (`DESK_PASSWORD_HASH` di `~/.config/desk/env`), dan `DESK_TOKEN` dihapus.
- Di viewer ada pilihan **Ingat di perangkat ini** (default mati), yang menyimpan password di browser perangkat itu.
- **Ganti password**: jalankan lagi kedua perintah di atas. Password lama, termasuk yang tersimpan di HP, langsung tidak berlaku.
- Tebakan dibatasi: 5 kali salah dari satu alamat diblokir 1 menit, dan blokirnya berlipat dua setiap salah lagi (maks ±30 menit).
- desk-relay (mode VPS) belum mendukung password; mode itu tetap memakai token.

### Kontrol

Pola kontrolnya diadaptasi dari klien remote desktop seperti RustDesk dan AnyDesk (hanya pola UX-nya; kodenya ditulis sendiri).

**Menu (desktop: bar atas; HP: tombol Menu/Pintasan di bar bawah)**

| Menu | Isi |
|---|---|
| **Kualitas** | Hemat data (720p, 15 fps, ±1,5 Mbps), Seimbang (1080p, 30 fps, ±4 Mbps), Tajam (asli, 60 fps, ±10 Mbps). Diterapkan langsung tanpa memutus sesi, dan diingat per perangkat. |
| **Pintasan** | Kombinasi yang biasanya "dimakan" browser/OS lokal: Activities (Super), Alt+Tab, Alt+F4, Ctrl+Alt+T, salin/tempel/potong, urungkan, pilih semua, simpan, cari, tab baru/tutup, screenshot, Esc. |
| **Kirim teks** | Tempel teks panjang (URL, kata sandi, kode); diketik ke jendela yang aktif di Ubuntu. |
| **Tampilan** (desktop) | Pas layar, atau Ukuran asli 1:1 (lebih tajam; tampilan bergeser mengikuti mouse). |

**HP / tablet:** ada dua mode, dan bisa diganti lewat tombol paling kiri di bar bawah.

| Gestur | Mode **Mouse** (default, seperti touchpad) | Mode **Sentuh** |
|---|---|---|
| Geser 1 jari | Gerakkan kursor | Seret (drag) |
| Ketuk | Klik kiri di kursor | Klik kiri di titik itu |
| Ketuk 2 kali | Klik ganda | Klik ganda |
| Ketuk 2 kali, tahan, geser | Seret (drag) | – |
| Tekan lama / ketuk 2 jari | Klik kanan | Klik kanan |
| Geser 2 jari | Scroll halus (kinetik) | Scroll halus (kinetik) |
| Cubit | Zoom di kursor; saat di-zoom kursor terkunci di tengah dan tampilan yang ikut bergeser, sampai mentok di tepi | Zoom & geser tampilan |
| Ketuk 3 jari | Activities | Activities |

Scroll memakai **dua** jari (bukan tiga seperti di RustDesk), karena geser tiga jari dipakai sebagian HP untuk screenshot, misalnya di HyperOS.

- **Keyboard** membuka keyboard HP. **Tombol** menampilkan baris Ctrl, Alt, Shift, Super, Esc, Tab, panah, Home/End, PgUp/PgDn, Del, ⌫, Enter, dan F1–F12.
- Ctrl/Alt/Shift/Super di baris itu bersifat "lengket": ketuk sekali = berlaku untuk tombol, karakter, atau klik berikutnya; ketuk lagi = terkunci; ketuk ketiga = mati. Contohnya Ctrl lalu ketik `c` di keyboard HP menghasilkan Ctrl+C.
- Kecepatan kursor mode Mouse diatur di **Menu → Bantuan gestur**.
- Putar HP ke landscape dan pakai **Layar penuh** supaya gambar lebih besar.

| Flag | Default | Keterangan |
|---|---|---|
| `-addr` | `:8090` | Alamat HTTP. `tailscale:8090` = hanya bisa diakses lewat Tailscale (HTTP dan video); `127.0.0.1:8090` = hanya dari laptop/proxy. |
| `-token` | acak | Token akses. Bisa juga diisi lewat env `DESK_TOKEN`. |
| `-encoder` | `va` | `va` = GPU (VA-API), `openh264` = CPU (cadangan) |
| `-bitrate` | `8000` | Bitrate maksimum (kbps) |
| `-fps` | `30` | Batas frame per detik (layar 144 Hz tidak perlu dikirim 144 fps) |
| `-relay` | `$DESK_RELAY_URL` | URL desk-relay, mis. `wss://desk.domainmu.com/agent`; kuncinya di env `DESK_RELAY_KEY` |
| `-reset` | | Lupakan izin tersimpan dan tampilkan dialog GNOME lagi |
| `-set-password` | | Atur password akses (disimpan sebagai hash), lalu keluar |

## Aplikasi desk di laptop

Panel kontrol kecil (GTK4 + libadwaita, Python bawaan sistem) untuk mengatur desk tanpa terminal:

| Bagian | Fungsi |
|---|---|
| **desk aktif** | Saklar hidup/mati (`systemctl --user start/stop desk`), plus jumlah perangkat yang sedang terhubung |
| **Nyalakan otomatis** | Menyala sendiri setiap kali login (`systemctl --user enable/disable desk`) |
| **Akses dari HP** | Alamat (dengan tombol salin) dan QR untuk di-scan HP |
| **Password** | Atur atau ganti password; desk langsung dinyalakan ulang supaya password baru berlaku |

Pasang ke menu aplikasi, lalu cari **desk**:

```bash
sh ui/install.sh
```

- Menutup jendela tidak mematikan desk, karena desk berjalan sebagai service.
- "Nyalakan otomatis" berarti menyala saat kamu **login** setelah laptop dinyalakan. Sebelum login, layar memang tidak bisa dijangkau portal GNOME. Kalau ingin langsung jalan tanpa mengetik password login, aktifkan *Automatic Login* di Settings → Users (dengan risiko: siapa pun yang menyalakan laptop langsung masuk).
- Status dan QR dibaca dari `$XDG_RUNTIME_DIR/desk/` yang ditulis agent (hanya bisa dibaca akunmu). Password dikirim ke `desk -set-password` lewat stdin, jadi tidak muncul di daftar proses.

## Jalan otomatis saat login (systemd user service)

```bash
mkdir -p ~/.config/desk ~/.config/systemd/user
echo "DESK_TOKEN=$(head -c 16 /dev/urandom | xxd -p)" > ~/.config/desk/env
chmod 600 ~/.config/desk/env
```

`~/.config/systemd/user/desk.service`:

```ini
[Unit]
Description=desk remote desktop agent
After=graphical-session.target
PartOf=graphical-session.target

[Service]
ExecStart=%h/Documents/kerja/upylon/desk/desk
EnvironmentFile=%h/.config/desk/env
Restart=on-failure
RestartSec=3

[Install]
WantedBy=graphical-session.target
```

```bash
systemctl --user daemon-reload
systemctl --user enable --now desk
journalctl --user -u desk -f
```

Perilaku saat sesi ditutup GNOME:

- **Stop ditekan di indikator top bar**: agent berhenti dengan kode 0 dan **tidak** dinyalakan ulang, karena orang di depan layar berhak menghentikan remote. Nyalakan lagi dengan `systemctl --user start desk`.
- **Layar terkunci**: GNOME menutup semua sesi remote. Agent menunggu sampai layar dibuka, lalu keluar dengan kode 1. systemd menyalakannya lagi dan sesi pulih tanpa dialog.

## Akses dari luar rumah: Tailscale (cara yang dipakai)

Tailscale menghubungkan laptop dan HP dalam satu jaringan pribadi terenkripsi (WireGuard). Port desk tidak pernah terbuka ke internet, tidak perlu port forwarding, dan tetap jalan di balik CGNAT. Gratis untuk pemakaian pribadi.

1. **Laptop** (Ubuntu 26.04; ganti `resolute` dengan codename rilis lain):

   ```bash
   curl -fsSL https://pkgs.tailscale.com/stable/ubuntu/resolute.noarmor.gpg | sudo tee /usr/share/keyrings/tailscale-archive-keyring.gpg >/dev/null
   curl -fsSL https://pkgs.tailscale.com/stable/ubuntu/resolute.tailscale-keyring.list | sudo tee /etc/apt/sources.list.d/tailscale.list
   sudo apt-get update && sudo apt-get install -y tailscale
   sudo tailscale up
   ```

2. **HP**: pasang aplikasi Tailscale, login dengan **akun yang sama**, lalu izinkan koneksi VPN.
3. **Kunci desk ke Tailscale saja.** Ubah `ExecStart` di `~/.config/systemd/user/desk.service` menjadi:

   ```ini
   ExecStart=%h/Documents/kerja/upylon/desk/desk -addr tailscale:8090
   ```

   Lalu `systemctl --user daemon-reload && systemctl --user restart desk`. Agent mencari sendiri alamat Tailscale laptop (dan menunggu sampai 60 detik kalau Tailscale belum aktif saat login). HTTP maupun video hanya lewat Tailscale; dari Wi-Fi mana pun, port 8090 tertutup.

   Output-nya menampilkan alamat dan QR berlabel **(Tailscale)**, mis. `http://100.x.y.z:8090/#token=...`. Alamat itu bisa dibuka dari jaringan mana saja selama Tailscale di HP berstatus Connected, termasuk dari Wi-Fi rumah (Tailscale otomatis memakai jalur lokal).
4. Agar laptop tidak keluar dari tailnet setiap 180 hari: admin console Tailscale → Machines → laptop ini → **Disable key expiry**.

Cek jalur dari laptop: `tailscale ping <ip-hp>`. Tulisan `via <ip publik>` berarti koneksi langsung; `via DERP(...)` berarti lewat relay Tailscale, dan bisa lebih lambat.

Kalau di Android koneksi sering putus saat layar mati, matikan penghemat baterai untuk aplikasi Tailscale.

## Alternatif: desk-relay di VPS

Untuk akses tanpa aplikasi VPN di HP (cukup buka `https://domainmu`), arsitekturnya mirip AnyDesk/RustDesk: ada server perantara di internet. Butuh VPS dan domain.

```
HP (browser) ──HTTPS──► desk-relay di VPS ◄── WebSocket KELUAR ── agent desk di laptop
     └────── video WebRTC: langsung kalau bisa, lewat TURN di VPS kalau terhalang CGNAT ──────┘
```

- Laptop tidak perlu IP publik atau port forwarding, karena koneksinya keluar ke VPS.
- Token viewer tidak pernah tersimpan di VPS: agent hanya mengirim sha256-nya. Agent juga memeriksa ulang token di setiap koneksi.
- TURN hanya memberi kredensial sementara (2 jam) ke viewer yang lolos token, dan menolak relay ke alamat internal VPS.
- Video lewat relay hanya kalau koneksi langsung gagal. Bar statistik viewer menulis **langsung** atau **lewat relay**.

### Pilihan: TURN dari Cloudflare (VPS tanpa port UDP)

Kalau VPS di belakang NAT atau relay dijalankan di balik Cloudflare Tunnel, isi
`DESK_CF_TURN_KEY_ID` dan `DESK_CF_TURN_TOKEN` (Cloudflare → Realtime → TURN Server).
Relay lalu tidak menjalankan TURN sendiri dan memberi viewer kredensial TURN Cloudflare
(UDP, TCP, dan TLS 443). Firewall VPS tidak perlu dibuka, cukup `DESK_TLS=off` di belakang tunnel.
Langkah DNS dan firewall di bawah hanya untuk TURN bawaan.

### 1. Siapkan VPS

1. **DNS**: A record `desk.domainmu.com` → IP publik VPS. Kalau pakai Cloudflare, set **DNS only** (awan abu-abu), karena TURN butuh UDP langsung.
2. **Firewall** (ufw dan firewall di panel provider): TCP 80 dan 443, TCP+UDP 3478, UDP 49160–49200.

   ```bash
   sudo ufw allow 80,443/tcp && sudo ufw allow 3478 && sudo ufw allow 49160:49200/udp
   ```

3. **Pasang relay.** Salin dari laptop (`dist/` berisi binary amd64 dan arm64, pilih sesuai `uname -m` di VPS):

   ```bash
   scp dist/desk-relay-linux-amd64 deploy/desk-relay.service deploy/desk-relay.env vps:/tmp/
   ```

   Lalu di VPS:

   ```bash
   sudo install -m 755 /tmp/desk-relay-linux-amd64 /usr/local/bin/desk-relay
   sudo install -m 600 /tmp/desk-relay.env /etc/desk-relay.env
   sudo install -m 644 /tmp/desk-relay.service /etc/systemd/system/desk-relay.service
   sudo systemctl daemon-reload && sudo systemctl enable --now desk-relay
   journalctl -u desk-relay -f
   ```

   Isi `desk-relay.env` mengikuti [deploy/desk-relay.env.example](deploy/desk-relay.env.example). Dengan `DESK_TLS=auto`, relay mengurus HTTPS sendiri lewat Let's Encrypt, dan dengan begitu menyetujui Subscriber Agreement Let's Encrypt atas nama pemilik domain. Kalau port 80/443 sudah dipakai nginx, pakai `DESK_TLS=off` dan [deploy/nginx-desk.conf](deploy/nginx-desk.conf).

### 2. Sambungkan laptop

Tambahkan ke `~/.config/desk/env`, lalu `systemctl --user restart desk`:

```
DESK_RELAY_URL=wss://desk.domainmu.com/agent
DESK_RELAY_KEY=<sama dengan DESK_AGENT_KEY di VPS>
```

Output agent sekarang menampilkan `https://desk.domainmu.com/#token=...` beserta QR-nya. Untuk menguji jalur TURN, buka dengan `?relay=1` (`https://desk.domainmu.com/?relay=1#token=...`).

Build ulang relay untuk VPS:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/desk-relay-linux-amd64 ./relay
```

## Keamanan

- Siapa pun yang punya token atau password bisa mengendalikan layar sepenuhnya. Mode password lebih aman karena QR dan bookmark tidak memuat rahasia.
- Token dikirim di fragmen URL (`#`) dan header `Authorization`, jadi tidak tercatat di log server. Password tidak pernah ditulis ke URL.
- Video dan input WebRTC terenkripsi (DTLS/SRTP). Di LAN, halaman dan signaling masih **HTTP biasa**. Dari internet, selalu lewat **Tailscale** (seluruh lalu lintas terenkripsi WireGuard) atau **desk-relay dengan HTTPS**. Jangan membuka port 8090 laptop ke publik.
- Lewat Tailscale, semua perangkat di tailnet-mu bisa menjangkau port 8090; token tetap wajib. Kalau tailnet dipakai bersama orang lain, batasi lewat ACL Tailscale.

## Batasan saat ini

- Hanya jalan di sesi yang sudah login **dan tidak terkunci**. Layar login GDM dan lock screen tidak terjangkau portal. Ini pembatasan GNOME/Wayland, bukan bug.
- Satu monitor (stream pertama), tanpa audio, clipboard, dan transfer file.
- desk-relay melayani satu komputer. TURN lewat TCP/TLS 443 hanya tersedia dengan TURN Cloudflare.
- Shortcut browser seperti Ctrl+W tidak bisa ditangkap, kecuali di layar penuh dengan Keyboard Lock (Chrome, di localhost/HTTPS).
- Input memakai method D-Bus portal `Notify*`. Bisa ditingkatkan ke libei (`ConnectToEIS`) supaya overhead lebih kecil.

## Ide langkah berikutnya

- Clipboard lewat portal `org.freedesktop.portal.Clipboard` (`RequestClipboard` sebelum `Start`)
- Audio: monitor sink PipeWire → Opus → track WebRTC kedua
- Bitrate adaptif (TWCC/REMB) dan pilihan resolusi
- Pilih monitor, multi-monitor
- Banyak komputer per relay (ID per mesin, seperti ID AnyDesk)

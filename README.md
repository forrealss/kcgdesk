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

### Dari HP / tablet

| Gerakan | Hasil di Ubuntu |
|---|---|
| Tap | Klik kiri |
| Geser satu jari | Drag (tahan klik kiri sambil bergerak) |
| Tekan lama | Klik kanan |
| Geser dua jari | Scroll |
| Tombol **Keyboard** di bar atas | Membuka keyboard HP; teks yang diketik dikirim ke Ubuntu |

Putar HP ke mode landscape dan pakai **Layar penuh** supaya gambar lebih besar.

| Flag | Default | Keterangan |
|---|---|---|
| `-addr` | `:8090` | Alamat HTTP. Pakai `127.0.0.1:8090` kalau hanya lewat VPN/proxy. |
| `-token` | acak | Token akses. Bisa juga diisi lewat env `DESK_TOKEN`. |
| `-encoder` | `va` | `va` = GPU (VA-API), `openh264` = CPU (cadangan) |
| `-bitrate` | `8000` | Bitrate maksimum (kbps) |
| `-fps` | `30` | Batas frame per detik (layar 144 Hz tidak perlu dikirim 144 fps) |
| `-relay` | `$DESK_RELAY_URL` | URL desk-relay, mis. `wss://desk.domainmu.com/agent`; kuncinya di env `DESK_RELAY_KEY` |
| `-reset` | | Lupakan izin tersimpan dan tampilkan dialog GNOME lagi |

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

## Akses dari internet: desk-relay di VPS

Arsitekturnya mirip AnyDesk/RustDesk: ada server perantara di internet.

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

- Siapa pun yang punya token bisa mengendalikan layar sepenuhnya. Pakai token panjang dan jangan dibagikan.
- Token dikirim di fragmen URL (`#`) dan header `Authorization`, jadi tidak tercatat di log server.
- Video dan input WebRTC terenkripsi (DTLS/SRTP). Di LAN, halaman dan signaling masih **HTTP biasa**. Dari internet, selalu lewat **desk-relay dengan HTTPS**; jangan membuka port 8090 laptop ke publik.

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

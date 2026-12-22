# kcgdesk

Remote desktop sederhana untuk **Ubuntu GNOME di Wayland** dan **Windows 10/11**. Di Ubuntu, kcgdesk lewat jalur resmi (xdg-desktop-portal + PipeWire), jadi tidak diblokir dan tidak perlu mematikan Wayland. Di Windows, kcgdesk berupa aplikasi tray dengan installer `.exe` (lihat [Versi Windows](#versi-windows)). Viewer-nya cukup browser (WebRTC), jadi di HP tidak perlu memasang aplikasi kcgdesk.

<p align="center">
  <img src="docs/img/viewer-hp-landscape.png" width="720" alt="Layar laptop Ubuntu tampil di browser HP lewat kcgdesk, dengan tombol Mouse, Keyboard, Tombol, Pintasan, dan Menu di bawahnya">
</p>

## Download

Versi terbaru: **0.1.0**. Klik nama file untuk mengunduh; semua versi ada di halaman [Releases](../../releases).

| Untuk | File | Detail |
|---|---|---|
| Ubuntu (GNOME, Wayland), 64-bit | [`kcgdesk_0.1.0_amd64.deb`](../../releases/download/v0.1.0/kcgdesk_0.1.0_amd64.deb) | [Paket .deb](#pasang-di-ubuntu-paket-deb) |
| Windows 10/11, 64-bit | [`kcgdesk-setup-0.1.0.exe`](../../releases/download/v0.1.0/kcgdesk-setup-0.1.0.exe) | [Versi Windows](#versi-windows) |

Langkah dari pasang sampai bisa dipakai dari HP ada di [Cara setup](#cara-setup). Kalau repositori ini privat, halaman Releases hanya bisa dibuka akun GitHub yang punya akses ke repositori.

## Cara setup

Butuh: laptop Ubuntu (GNOME, Wayland) atau PC Windows 10/11, HP dengan Chrome, dan akun [Tailscale](https://tailscale.com) (gratis untuk pemakaian pribadi). Setup ini cukup sekali.

### 1. Sambungkan laptop dan HP lewat Tailscale

Tailscale menghubungkan laptop dan HP dalam jaringan pribadi, jadi kcgdesk bisa dibuka dari mana saja tanpa membuka port ke internet.

- **Laptop Ubuntu**: pasang Tailscale (perintahnya ada di [Akses dari luar rumah](#akses-dari-luar-rumah-tailscale-cara-yang-dipakai)), lalu jalankan `sudo tailscale up` dan login.
- **PC Windows**: unduh dari [tailscale.com/download](https://tailscale.com/download), pasang, lalu login.
- **HP**: pasang aplikasi Tailscale dari Play Store atau App Store, login dengan **akun yang sama**, lalu izinkan koneksi VPN.

Supaya laptop atau PC tidak keluar sendiri dari Tailscale setiap 180 hari: buka admin console Tailscale → **Machines** → laptop/PC itu → **Disable key expiry**.

### 2. Pasang kcgdesk

Unduh file untuk sistemmu di bagian [Download](#download).

- **Ubuntu**: dependensinya (GStreamer, portal GNOME, GTK4/libadwaita, PipeWire) ikut terpasang.

  ```bash
  sudo apt install ./kcgdesk_0.1.0_amd64.deb
  ```

- **Windows**: jalankan `kcgdesk-setup-0.1.0.exe`. Installer belum bertanda tangan digital, jadi SmartScreen bisa menampilkan *"Windows protected your PC"*: klik **More info → Run anyway**, lalu izinkan akses admin.

### 3. Atur password dan nyalakan

**Ubuntu**: buka aplikasi **kcgdesk** dari menu aplikasi.

1. Di bagian **Keamanan**, klik **Atur…**, lalu buat password (minimal 8 karakter).
2. Nyalakan **kcgdesk aktif**. Saat pertama kali, GNOME menampilkan dialog izin: aktifkan **Allow Remote Interaction** dan **Allow Clipboard Access**, lalu klik **Share**.
3. Nyalakan **Nyalakan otomatis** supaya kcgdesk menyala setiap kali login.

**Windows**: di halaman terakhir installer, biarkan **Jalankan kcgdesk sekarang** tercentang. Panel pengaturan terbuka di browser: klik **Atur password**, isi dua kali, lalu **Simpan**. Panel ini bisa dibuka lagi dengan klik ikon kcgdesk di system tray.

Setelah kcgdesk menyala, alamat dan QR untuk HP muncul di aplikasi (Ubuntu) atau panel (Windows).

<p align="center">
  <img src="docs/img/app-ubuntu.png" width="303" alt="Aplikasi kcgdesk di Ubuntu: saklar kcgdesk aktif dan Nyalakan otomatis, alamat, QR, dan password">
  <img src="docs/img/app-windows.png" width="391" alt="Panel pengaturan kcgdesk di Windows: saklar, alamat untuk HP, QR, dan password">
</p>
<p align="center"><em>Kiri: aplikasi kcgdesk di Ubuntu. Kanan: panel pengaturan di Windows. Alamat dan QR di gambar hanya contoh.</em></p>

### 4. Buka dari HP

1. Pastikan Tailscale di HP berstatus **Connected**.
2. Scan QR tadi dengan kamera HP dan buka alamatnya di **Chrome**, atau ketik alamatnya (`http://100.x.y.z:8090/`).
3. Masukkan password, lalu **Masuk**. Centang **Ingat di perangkat ini** hanya di HP pribadi.
4. Layar laptop atau PC muncul. Tombol paling kiri di bar bawah memilih mode kontrol (Touchpad, Mouse, atau Sentuh), lihat [Kontrol](#kontrol). Supaya gambarnya lebih besar, putar HP ke landscape dan ketuk ikon layar penuh (empat sudut) di bar atas; ketuk tombol bulat untuk memunculkan bar lagi. Lihat [Layar penuh](#layar-penuh).
5. Kalau HP sempat terkunci, buka lagi halamannya: kcgdesk langsung menyambung ulang sendiri.

<p align="center">
  <img src="docs/img/viewer-hp.png" width="760" alt="Tiga layar HP: halaman masukkan password, layar laptop tampil di HP, dan Menu berisi suara, mic, dan kualitas gambar">
</p>
<p align="center"><em>Masuk dengan password → layar laptop di HP → Menu (suara, mic, kualitas gambar).</em></p>

Simpan alamatnya sebagai bookmark supaya lain kali tinggal dibuka. Viewer yang sama juga bisa dibuka dari browser laptop atau PC lain yang tersambung ke Tailscale (Chrome atau Edge). Di sana, menunya ada di bar atas.

<p align="center">
  <img src="docs/img/viewer-pc.png" width="760" alt="Viewer kcgdesk di browser laptop: bar atas berisi Kualitas, Tampilan, Pintasan, Kirim teks, Layar penuh, Sambung ulang, suara, mic, dan Keluar">
</p>

### 5. Suara dan mic (opsional, Ubuntu)

- **Suara laptop**: ketuk ikon speaker di bar atas viewer.
- **Mic HP**: mic butuh HTTPS. Ketuk ikon mic, lalu **Buka lewat HTTPS**. Browser memperingatkan bahwa sertifikatnya tidak dikenal (wajar, lihat [Keamanan](#keamanan)): pilih **Lanjutan → Lanjutkan ke situs**, masukkan password lagi, ketuk ikon mic, lalu izinkan mikrofon.
- Di laptop, pilih **Mic HP (kcgdesk)** sebagai mic di aplikasi yang dipakai (Meet, Zoom, dan lainnya).

Penjelasan lengkapnya ada di [Suara dan mic](#suara-dan-mic).

## Cara kerja

```
Ubuntu (agent "kcgdesk", jalan di sesi user yang sudah login)
  portal RemoteDesktop + ScreenCast ── izin sekali, lalu restore token disimpan
     │
     ├─ PipeWire ─► gst-launch: vapostproc ─► vah264enc ─► rtph264pay ─► pipe ─► Go/Pion ─► WebRTC (video)
     └─ NotifyPointer*/NotifyKeyboardKeycode ◄────────────── data channel WebRTC (input) ◄──┐
  suara laptop (saat Suara nyala):                                                          │
     PipeWire (speaker) ─► gst-launch: opusenc ─► rtpopuspay ─► pipe ─► Go/Pion ─► WebRTC   │
  mic HP (saat Mic nyala):                                                                  │
     "Mic HP (kcgdesk)" ◄─ module-rtp-source ◄─ UDP 127.0.0.1 ◄─ Go/Pion ◄─ WebRTC          │
                                                                                            │
Browser: http(s)://<ip>:8090/  ── video H.264, suara, mic, mouse, scroll, keyboard ─────────┘

Windows (aplikasi tray "kcgdesk.exe", jalan sebagai pengguna yang login)
  ffmpeg.exe: ddagrab (DXGI) ─► encoder GPU/CPU ─► RTP ─► UDP 127.0.0.1 ─► Go/Pion ─► WebRTC
  SendInput (mouse, keyboard, teks Unicode) ◄─────────────────────────── data channel WebRTC
```

| File | Isi |
|---|---|
| `desktop.go` | Antarmuka layar + input yang diisi per OS (portal di Linux, SendInput di Windows) |
| `portal.go` | Linux: sesi portal (D-Bus): CreateSession → SelectDevices → SelectSources → Start, restore token, injeksi input |
| `capture.go` | Menjalankan proses encoder selama ada viewer dan meneruskan paket RTP ke WebRTC (nomor urut disambung antar-proses). Encoder yang macet dinyalakan ulang |
| `capture_linux.go` | Linux: pipeline GStreamer (PipeWire → VA-API/openh264 → RTP lewat pipe) |
| `ffmpeg.go` | Windows: perintah FFmpeg (ddagrab/gdigrab, pilihan encoder, uji encoder), RTP lewat UDP lokal |
| `input.go` | Menerjemahkan pesan input dari browser ke keycode evdev / teks |
| `agent.go` | Port viewer, WebRTC (hanya Tailscale), dan capture; dipakai kedua OS |
| `main_linux.go`, `main_windows.go` | Alur program per OS: layanan systemd di Linux, aplikasi tray di Windows |
| `control.go`, `web/control.html` | Windows: panel pengaturan lokal (127.0.0.1) yang dibuka dari ikon tray |
| `*_windows.go`, `wintypes.go` | Windows: SendInput, deteksi layar terkunci, ikon tray, autostart, job object FFmpeg |
| `windows/` | Installer NSIS, skrip build, ikon (`windows/icons/gen.go`) |
| `viewer.go` | Satu koneksi WebRTC per viewer; HTTP `/config`, `/offer`, `/bye` untuk jalur LAN |
| `audio.go` | Suara laptop ke viewer dan mic HP ke laptop: track Opus, tombol nyala/mati, hanya satu HP yang didengar |
| `audio_linux.go` | Linux: penangkap suara (GStreamer) dan mic virtual "Mic HP (kcgdesk)" (PipeWire module-rtp-source) |
| `clipboard.go` | Clipboard teks HP ↔ komputer: pesan di data channel, batas ukuran, Tempel (Ctrl+V) |
| `notice_linux.go` | Linux: notifikasi "Nyalakan lagi" setelah berbagi layar dihentikan dari GNOME |
| `portal_clipboard.go`, `clipboard_windows.go` | Clipboard per OS: portal GNOME (`RequestClipboard`, `SelectionRead`/`SelectionWrite`) dan Win32 |
| `tlsmux.go` | HTTP dan HTTPS di port yang sama (HTTPS dibutuhkan browser untuk mic), sertifikat buatan sendiri |
| `quality.go` | Preset kualitas (hemat/seimbang/tajam) yang dipilih dari viewer |
| `auth.go` | Token atau password (bcrypt), pembatas tebakan, `-set-password` |
| `status.go` | File status + QR (SVG) untuk aplikasi kcgdesk di laptop |
| `sharing.go` | Berbagi layar on-demand: sesi portal dibuka saat ada viewer, ditutup setelah viewer terakhir pergi |
| `ui/` | Aplikasi kcgdesk di laptop (hidup/mati, otomatis saat login, QR, password) + installer menu |
| `linux/` | Paket .deb Ubuntu: layanan systemd untuk lokasi sistem dan skrip build |
| `relay_client.go` | Mode internet: koneksi WebSocket keluar ke kcgdesk-relay di VPS |
| `main.go`, `qr.go` | Flag, alamat + QR code untuk HP, deteksi alamat Tailscale |
| `web/` | Viewer di browser (dipakai agent dan relay) |
| `relay/` | **kcgdesk-relay**, server di VPS: HTTPS, signaling, TURN |
| `.github/workflows/release.yml` | Rilis otomatis: tes, build `.deb` dan installer Windows, lalu terbitkan saat tag versi di-push |
| `deploy/` | Unit systemd, contoh env, dan konfigurasi nginx untuk VPS |

## Pasang di Ubuntu (paket .deb)

Langkah pemasangan dan pengaturannya ada di [Cara setup](#cara-setup). Bagian ini berisi detail paketnya.

Isi paket:

| Lokasi | Isi |
|---|---|
| `/usr/bin/kcgdesk` | Agent |
| `/usr/bin/kcgdesk-control` | Aplikasi pengaturan (menu **kcgdesk**) |
| `/usr/lib/systemd/user/kcgdesk.service` | Layanan per pengguna; port hanya dibuka di alamat Tailscale (`-addr tailscale:8090`) |

Layanannya tidak menyala sendiri setelah paket dipasang. Setiap akun di laptop mengatur password dan menyalakannya sendiri dari aplikasi. Encoder dipilih otomatis: VA-API (GPU) kalau GPU-nya bisa meng-encode H.264, selain itu openh264 (CPU).

Menghapus (pengaturan di `~/.config/kcgdesk` tidak ikut terhapus):

```bash
systemctl --user disable --now kcgdesk
sudo apt remove kcgdesk
```

Kalau kcgdesk sebelumnya dipasang manual dari source, hapus dulu layanan dan launcher lamanya. File layanan di `~/.config/systemd/user` selalu didahulukan systemd daripada versi paket:

```bash
systemctl --user disable --now kcgdesk
rm ~/.config/systemd/user/kcgdesk.service ~/.local/share/applications/local.kcgdesk.Control.desktop
systemctl --user daemon-reload
```

### Build paket .deb

```bash
VERSION=0.1.0 linux/build-deb.sh
```

Hasilnya `dist/kcgdesk_0.1.0_amd64.deb` (pakai `ARCH=arm64` untuk laptop ARM). Cukup `go` dan `dpkg-deb`, tanpa sudo.

### Menerbitkan rilis

Ganti dulu nomor versi lama di README ini dengan yang baru lalu commit, kemudian push tag versinya. GitHub Actions (`.github/workflows/release.yml`) lalu menjalankan tes, membangun `.deb` dan installer Windows, dan menerbitkannya di halaman Releases repo itu:

```bash
git tag v0.2.0
git push origin v0.2.0
```

Nomor versi paket diambil dari tag, dan prosesnya terlihat di tab **Actions**. Kalau Actions dimatikan di repo itu, build sendiri lalu unggah dengan [GitHub CLI](https://cli.github.com):

```bash
gh release create v0.2.0 dist/kcgdesk_0.2.0_amd64.deb dist/kcgdesk-setup-0.2.0.exe --title "kcgdesk 0.2.0"
```

## Kebutuhan

- Ubuntu dengan GNOME di Wayland (sudah dites di Ubuntu 26.04 / GNOME 50)
- GStreamer: `gstreamer1.0-pipewire`, `gstreamer1.0-plugins-bad` (vah264enc/openh264enc), `gstreamer1.0-plugins-good` (paket .deb memasangnya sendiri)
- Suara dan mic: plugin Opus/RTP GStreamer (`gstreamer1.0-plugins-base`/`-good`) dan PipeWire 1.x (`pipewire-bin`, `libpipewire-0.3-modules`), semuanya bawaan Ubuntu. Dengan PipeWire lama, mic memakai jalur GStreamer cadangan.
- Go 1.26+ untuk build
- Browser yang bisa H.264 di WebRTC: Chrome, Chromium, atau Edge. Firefox butuh plugin OpenH264.

## Build & jalan

```bash
go build -o kcgdesk .
./kcgdesk
```

Pada run pertama, GNOME menampilkan dialog izin remote desktop. **Aktifkan "Allow Remote Interaction"** (tanpa ini hanya bisa melihat, tidak bisa mengontrol) dan **"Allow Clipboard Access"** (untuk [Clipboard](#clipboard)), centang *Remember* kalau ada, lalu klik **Share**. Token izinnya disimpan di `~/.config/kcgdesk/restore_token`, jadi run berikutnya tidak memunculkan dialog lagi. Kalau log menulis `kontrol keyboard/mouse tidak diizinkan`, jalankan `./kcgdesk -reset` untuk memunculkan dialog lagi.

Izin tersimpan itu terikat pada identitas aplikasi, yang ditebak portal dari cara agent dijalankan. Agent yang dijalankan dari app lain, terminal, atau systemd dianggap aplikasi berbeda. Jadi saat pindah cara menjalankan, dialog muncul **sekali** lagi.

Terminal lalu mencetak alamat seperti `http://192.168.1.10:8090/#token=...` dan **QR code** untuk di-scan HP. Buka alamat itu dari perangkat lain di jaringan yang sama. Klik gambar layar supaya keyboard terkirim ke Ubuntu.

Kalau berjalan sebagai service, tampilkan lagi alamat dan QR-nya dengan:

```bash
journalctl --user -u kcgdesk.service -o cat --no-pager | tac | sed '/kcgdesk siap/q' | tac
```

### Akses dengan password (disarankan)

Secara bawaan, akses memakai token acak yang ikut di alamat dan QR (`#token=...`), jadi siapa pun yang melihat QR atau bookmark-nya bisa masuk. Dengan mode password, alamat dan QR tidak memuat rahasia apa pun, dan viewer selalu meminta password.

```bash
~/Documents/kerja/upylon/desk/kcgdesk -set-password
systemctl --user restart kcgdesk
```

- Password **hanya diatur di laptop**, minimal 8 karakter, diketik di terminal tanpa ditampilkan. Yang disimpan hanya hash bcrypt-nya (`DESK_PASSWORD_HASH` di `~/.config/kcgdesk/env`), dan `DESK_TOKEN` dihapus.
- Di viewer ada pilihan **Ingat di perangkat ini** (default mati), yang menyimpan password di browser perangkat itu.
- **Ganti password**: jalankan lagi kedua perintah di atas. Password lama, termasuk yang tersimpan di HP, langsung tidak berlaku.
- Tebakan dibatasi: 5 kali salah dari satu alamat diblokir 1 menit, dan blokirnya berlipat dua setiap salah lagi (maks ±30 menit).
- kcgdesk-relay (mode VPS) belum mendukung password; mode itu tetap memakai token.

### Kontrol

Pola kontrolnya diadaptasi dari klien remote desktop seperti RustDesk dan AnyDesk (hanya pola UX-nya; kodenya ditulis sendiri).

**Menu (desktop: bar atas; HP: tombol Menu/Pintasan di bar bawah)**

| Menu | Isi |
|---|---|
| **Kualitas** | Hemat data (720p, 15 fps, ±1,5 Mbps), Seimbang (1080p, 30 fps, ±4 Mbps), Tajam (asli, 60 fps, ±10 Mbps). Diterapkan langsung tanpa memutus sesi, dan diingat per perangkat. |
| **Pintasan** | Kombinasi yang biasanya "dimakan" browser/OS lokal: Activities (Super), Alt+Tab, Alt+F4, Ctrl+Alt+T, salin/tempel/potong, urungkan, pilih semua, simpan, cari, tab baru/tutup, screenshot, Esc. |
| **Kirim teks** | Teks dari HP ke laptop: **Tempel** (lewat clipboard laptop, lalu Ctrl+V) atau **Ketik** (huruf demi huruf). Di atasnya ada teks terakhir yang disalin di laptop. Lihat [Clipboard](#clipboard). |
| **Pemakaian data** (HP) | Data terpakai sesi ini dan hari ini, plus perkiraan per jam. Di desktop, angka sesi ini ada di baris statistik. Lihat [Pemakaian data](#pemakaian-data). |
| **Tampilan** (desktop) | Pas layar, atau Ukuran asli 1:1 (lebih tajam; tampilan bergeser mengikuti mouse). |
| **Layar penuh** | Bar disembunyikan, jadi layar remote memenuhi layar. Di HP juga lewat ikon empat sudut di bar atas. Lihat [Layar penuh](#layar-penuh). |

**HP / tablet:** ada tiga mode. Ketuk tombol paling kiri di bar bawah untuk memilih.

<p align="center">
  <img src="docs/img/viewer-hp-kontrol.png" width="520" alt="Dua layar HP: pilihan Mode kontrol (Touchpad, Mouse, Sentuh) dan baris tombol Ctrl, Alt, Shift, Super, Esc, Tab">
</p>
<p align="center"><em>Kiri: memilih mode kontrol. Kanan: baris tombol dari <b>Tombol</b> (Ctrl, Alt, Shift, Super, Esc, Tab, panah, F1–F12).</em></p>

| Gestur | Mode **Touchpad** (seperti touchpad laptop) | Mode **Mouse** (default) | Mode **Sentuh** |
|---|---|---|---|
| Geser 1 jari | Gerakkan kursor | Gerakkan kursor | Seret (drag) |
| Ketuk | Klik kiri di kursor | Klik kiri di kursor | Klik kiri di titik itu |
| Ketuk 2 kali | Klik ganda | Klik ganda | Klik ganda |
| Ketuk 2 kali, tahan, geser | Seret (drag) | Seret (drag) | – |
| Tekan lama / ketuk 2 jari | Klik kanan | Klik kanan | Klik kanan |
| Geser 2 jari | Scroll halus (kinetik) | Scroll halus (kinetik) | Scroll halus (kinetik) |
| Cubit | Zoom di kursor; kursor terkunci di tengah dan tampilan yang ikut bergeser, sampai mentok di tepi | Sama seperti Touchpad | Zoom & geser tampilan |
| Ketuk 3 jari | Klik tengah | Activities (Windows: Start) | Activities (Windows: Start) |
| Geser 3–4 jari | Gestur sistem, lihat tabel di bawah | – | – |

Gestur tiga dan empat jari di mode Touchpad mengikuti bawaan touchpad di OS yang di-remote:

| Gestur | Ubuntu | Windows |
|---|---|---|
| Geser 3 jari ke atas | Activities | Task View (semua jendela) |
| Geser 3 jari ke bawah | Tutup Activities, atau tampilkan desktop | Tampilkan desktop |
| Geser 3 jari ke kiri / kanan | Workspace berikutnya / sebelumnya | Aplikasi berikutnya / sebelumnya |
| Geser 4 jari ke kiri / kanan | Jendela berikutnya / sebelumnya | Desktop virtual berikutnya / sebelumnya |

Satu gestur menjalankan satu aksi, dan di HP muncul keterangan aksinya. Scroll memakai **dua** jari (bukan tiga seperti di RustDesk). Kalau HP ikut mengambil screenshot saat menggeser tiga jari (misalnya di HyperOS), matikan gestur screenshot tiga jari di pengaturan HP, atau pakai mode Mouse.

- **Keyboard** membuka keyboard HP. **Tombol** menampilkan baris Ctrl, Alt, Shift, Super, Esc, Tab, panah, Home/End, PgUp/PgDn, Del, ⌫, Enter, dan F1–F12.
- Ctrl/Alt/Shift/Super di baris itu bersifat "lengket": ketuk sekali = berlaku untuk tombol, karakter, atau klik berikutnya; ketuk lagi = terkunci; ketuk ketiga = mati. Contohnya Ctrl lalu ketik `c` di keyboard HP menghasilkan Ctrl+C.
- Kecepatan kursor mode Touchpad dan Mouse diatur di **Menu → Bantuan gestur**.
- Supaya gambar lebih besar, putar HP ke landscape dan pakai [Layar penuh](#layar-penuh).

| Flag | Default | Keterangan |
|---|---|---|
| `-addr` | `:8090` | Alamat HTTP. `tailscale:8090` = hanya bisa diakses lewat Tailscale (HTTP dan video); `127.0.0.1:8090` = hanya dari laptop/proxy. |
| `-token` | acak | Token akses. Bisa juga diisi lewat env `DESK_TOKEN`. |
| `-encoder` | `auto` | `auto` = VA-API kalau GPU bisa, selain itu openh264; `va` = GPU (VA-API); `openh264` = CPU |
| `-bitrate` | `8000` | Bitrate maksimum (kbps). Layar yang diam memakai jauh lebih sedikit |
| `-fps` | `30` | Batas frame per detik (layar 144 Hz tidak perlu dikirim 144 fps) |
| `-relay` | `$DESK_RELAY_URL` | URL kcgdesk-relay, mis. `wss://kcgdesk.domainmu.com/agent`; kuncinya di env `DESK_RELAY_KEY` |
| `-reset` | | Lupakan izin tersimpan dan tampilkan dialog GNOME lagi |
| `-set-password` | | Atur password akses (disimpan sebagai hash), lalu keluar |

### Layar penuh

Layar penuh menyembunyikan bar atas dan bawah kcgdesk, jadi layar laptop memenuhi layar HP. Di HP Android, bar alamat browser serta bar status dan navigasi HP ikut hilang.

<p align="center">
  <img src="docs/img/viewer-hp-layar-penuh.png" width="720" alt="Layar penuh di HP mendatar: layar laptop memenuhi layar, hanya ada tombol bulat kecil di tepi kanan">
</p>

- **Masuk**: di HP, ketuk ikon layar penuh (empat sudut) di bar atas, atau **Menu → Layar penuh**. Di laptop/PC, klik **Layar penuh** di bar atas.
- **Munculkan bar**: ketuk tombol bulat. Bar tampil di atas gambar tanpa mengecilkannya; ketuk tombol bulat lagi untuk menyembunyikannya. Keyboard HP yang sedang terbuka tetap terbuka.
- **Pindahkan tombol bulat**: geser ke tepi kiri atau kanan kalau menutupi sesuatu. Posisinya diingat, terpisah untuk HP tegak dan mendatar.
- **Keluar**: munculkan bar lalu ketuk ikon layar penuh lagi (atau **Menu → Keluar layar penuh**), atau pakai tombol/gestur Kembali di HP. Di laptop/PC, tekan Esc. Kalau kcgdesk dibuka lewat HTTPS, Esc ikut dikirim ke laptop, jadi tahan Esc untuk keluar.
- Browser di iPhone belum mendukung layar penuh untuk halaman web, jadi di iPhone yang disembunyikan hanya bar kcgdesk.

### Clipboard

Teks yang disalin bisa dibawa antara HP dan laptop, dua arah (hanya teks, maksimal 60 KB).

- **Laptop → HP**: begitu ada teks disalin di laptop, muncul bar kecil di atas layar, misalnya *Laptop menyalin: “https://…”*. Ketuk **Salin ke HP**, lalu tempel di aplikasi mana pun di HP. Teks terakhir dari laptop juga ada di **Menu → Clipboard**. Bar ini bisa dimatikan lewat **Kabari saat laptop menyalin**.
- **HP → laptop**: buka **Kirim teks** (Menu → Clipboard, atau di desktop dari bar atas), tempel teksnya di kotak teks, lalu:
  - **Tempel ke laptop**: teks masuk ke clipboard laptop lalu ditekan Ctrl+V. Cepat, cocok untuk teks panjang, emoji, dan huruf non-Latin.
  - **Ketik**: diketik huruf demi huruf, untuk terminal (yang menempel dengan Ctrl+Shift+V) atau kolom yang menolak tempel.
- Teks dari pengelola password (misalnya KeePassXC) tetap bisa disalin, tapi isinya tidak ditampilkan di bar.
- Clipboard hanya dipakai selama ada HP tersambung, lewat koneksi yang sama dengan video (terenkripsi), dan isinya tidak pernah ditulis ke log.

**Izin sekali di Ubuntu.** GNOME menyimpan pilihan clipboard bersama izin berbagi layar. Izin yang dibuat sebelum fitur ini ada belum mencakup clipboard, jadi aplikasi kcgdesk menampilkan **Clipboard HP ↔ laptop: Belum diizinkan**. Di depan laptop, klik **Izinkan…** di baris itu: kcgdesk dinyalakan ulang dan dialog GNOME muncul. Pastikan **Allow Remote Interaction** dan **Allow Clipboard Access** menyala, lalu klik **Share**. Di Windows tidak perlu izin apa pun.

### Pemakaian data

**Menu → Pemakaian data** di HP menampilkan:

- **Sesi ini**: sejak halaman kcgdesk dibuka, termasuk saat tersambung ulang.
- **Hari ini**: disimpan di browser HP, mulai dari nol setiap ganti hari.
- **Sekarang**: kecepatan saat ini dan perkiraan per jam dengan kualitas gambar yang sedang dipakai.

Angkanya dihitung dari koneksi kcgdesk (video, suara, mic, dan input). Hitungan operator bisa sedikit lebih besar karena tambahan dari Tailscale tidak terhitung.

Layar yang diam memakai ±0,2–0,4 GB per jam (diukur dengan layar penuh teks di GPU AMD). Kalau layarnya terus bergerak, misalnya memutar video, pemakaiannya mendekati batas kualitasnya: **Hemat data** ±0,7 GB, **Seimbang** ±1,8 GB, dan **Tajam** ±4,5 GB per jam.

### Suara dan mic

Dua tombol ikon di bar atas viewer, di dekat **Keluar** (juga ada di **Menu → Suara**). Keduanya bisa dinyalakan dan dimatikan kapan saja tanpa memutus sesi.

| Tombol | Fungsi |
|---|---|
| **Suara** (ikon speaker) | Suara yang sedang diputar laptop ikut terdengar di HP (Opus 96 kbps stereo); speaker laptop tetap bunyi. Pilihan ini diingat per perangkat. Penangkap suara di laptop hanya jalan selama ada HP yang menyalakan Suara. |
| **Mic** (ikon mic) | Mic HP jadi mic di laptop bernama **Mic HP (kcgdesk)**. Pilih mic itu di aplikasinya (Meet, Zoom, Discord, perekam suara) atau di Settings → Sound → Input. Mic selalu mati setiap halaman viewer dibuka. Hanya satu HP yang didengar: HP yang terakhir menyalakan Mic mengambil alih. |

- **Mic butuh HTTPS** (aturan browser). kcgdesk melayani HTTP dan HTTPS di port yang sama, jadi cukup ganti awalan alamatnya: `https://<ip-tailscale>:8090/`. Kalau Mic diketuk di halaman HTTP, viewer menjelaskan ini dan menyediakan tombol **Buka lewat HTTPS**.
- Sertifikat HTTPS-nya dibuat sendiri oleh kcgdesk (`~/.config/kcgdesk/tls-cert.pem`), jadi browser memperingatkan bahwa sertifikatnya tidak dikenal: pilih **Lanjutan → Lanjutkan ke situs**. Bagi browser, alamat HTTPS itu situs lain, jadi password perlu dimasukkan sekali lagi di sana.
- Peringatan itu muncul lagi sesekali, dan itu wajar: Chrome hanya mengingat pilihan **Lanjutkan ke situs** selama seminggu, dan sertifikat diganti otomatis kalau alamat laptop berubah atau masa berlakunya hampir habis. Kapan aman dilanjutkan ada di [Keamanan](#keamanan).
- "Mic HP (kcgdesk)" tidak pernah dipilih otomatis jadi mic utama laptop. Saat HP tidak mengirim suara, isinya hening. Mic virtual ini menyesuaikan diri dengan jam HP, jadi suaranya tidak putus-putus walau dipakai lama.
- Kalau Suara dan Mic nyala bersamaan, pakai earphone di HP supaya suara laptop tidak masuk lagi ke mic (gema).
- Kalau browser menahan suara (aturan autoplay), muncul pesan **Ketuk layar untuk menyalakan suara**.
- Versi Windows belum mendukung suara dan mic; tombolnya tidak muncul.

## Aplikasi kcgdesk di laptop

Panel kontrol kecil (GTK4 + libadwaita, Python bawaan sistem) untuk mengatur kcgdesk tanpa terminal (gambarnya ada di [Cara setup](#3-atur-password-dan-nyalakan)):

| Bagian | Fungsi |
|---|---|
| **kcgdesk aktif** | Saklar hidup/mati (`systemctl --user start/stop kcgdesk`), plus jumlah perangkat yang sedang terhubung, dan apakah suara laptop sedang dikirim ke HP atau mic HP sedang dipakai |
| **Nyalakan otomatis** | Menyala sendiri setiap kali login (`systemctl --user enable/disable kcgdesk`) |
| **Akses dari HP** | Alamat (dengan tombol salin) dan QR untuk di-scan HP |
| **Password** | Atur atau ganti password; kcgdesk langsung dinyalakan ulang supaya password baru berlaku |
| **Clipboard HP ↔ laptop** | Status clipboard. Kalau **Belum diizinkan**, tombol **Izinkan…** meminta izin GNOME yang baru (lihat [Clipboard](#clipboard)) |

Paket .deb sudah memasangnya ke menu aplikasi. Kalau menjalankan kcgdesk dari folder proyek (source), pasang ke menu dengan perintah ini, lalu cari **kcgdesk**:

```bash
sh ui/install.sh
```

- Menutup jendela tidak mematikan kcgdesk, karena kcgdesk berjalan sebagai service.
- "Nyalakan otomatis" berarti menyala saat kamu **login** setelah laptop dinyalakan. Sebelum login, layar memang tidak bisa dijangkau portal GNOME. Kalau ingin langsung jalan tanpa mengetik password login, aktifkan *Automatic Login* di Settings → Users (dengan risiko: siapa pun yang menyalakan laptop langsung masuk).
- Status dan QR dibaca dari `$XDG_RUNTIME_DIR/kcgdesk/` yang ditulis agent (hanya bisa dibaca akunmu). Password dikirim ke `kcgdesk -set-password` lewat stdin, jadi tidak muncul di daftar proses.

## Jalan otomatis saat login (systemd user service)

```bash
mkdir -p ~/.config/kcgdesk ~/.config/systemd/user
echo "DESK_TOKEN=$(head -c 16 /dev/urandom | xxd -p)" > ~/.config/kcgdesk/env
chmod 600 ~/.config/kcgdesk/env
```

`~/.config/systemd/user/kcgdesk.service`:

```ini
[Unit]
Description=kcgdesk remote desktop agent
After=graphical-session.target
PartOf=graphical-session.target

[Service]
ExecStart=%h/Documents/kerja/upylon/desk/kcgdesk
EnvironmentFile=%h/.config/kcgdesk/env
Restart=on-failure
RestartSec=3

[Install]
WantedBy=graphical-session.target
```

```bash
systemctl --user daemon-reload
systemctl --user enable --now kcgdesk
journalctl --user -u kcgdesk -f
```

### Berbagi layar hanya saat ada yang tersambung

kcgdesk tidak membagikan layar terus-menerus. Indikator "berbagi layar" di top bar GNOME hanya menyala selama ada yang me-remote:

- **Saat kcgdesk menyala** (biasanya tepat setelah login), izin dicek sekali: sesi dibuka lalu langsung ditutup, sehingga indikator hanya berkedip sekejap. Kalau izin belum ada atau sudah tidak berlaku, dialog izin GNOME muncul saat itu, selagi kamu ada di depan laptop.
- **Saat ada yang tersambung**, sesi dibuka lewat restore token: tanpa dialog, dan hanya butuh sepersekian detik.
- **±10 detik setelah orang terakhir putus**, sesi ditutup dan indikator hilang. Jeda ini supaya sambung ulang singkat (ganti kualitas, sinyal sempat putus) tidak membuka sesi baru.
- **Saat HP terkunci**, halaman viewer berhenti dan kcgdesk memutusnya setelah ±11 detik tanpa kabar, jadi layar tidak terus dibagikan. Begitu halamannya dibuka lagi, viewer langsung menyambung ulang. Selama halaman tidak dilihat, viewer tidak menyambung ulang sendiri, kecuali Suara atau Mic sedang nyala.

Perilaku saat GNOME menutup sesi yang sedang berjalan:

- **Stop ditekan di indikator top bar**: kcgdesk berhenti dan **tidak** menyala lagi sendiri, karena orang di depan layar berhak menghentikan remote. Tombol Stop GNOME menghentikan **semua** berbagi layar sekaligus, termasuk milik Discord atau Meet, jadi kcgdesk bisa ikut berhenti tanpa disengaja. Karena itu laptop menampilkan notifikasi **kcgdesk dimatikan** dengan tombol **Nyalakan lagi**, dan HP menampilkan sebabnya lalu tersambung sendiri setelah kcgdesk menyala. Bisa juga dinyalakan dari aplikasi kcgdesk atau `systemctl --user start kcgdesk`. Perubahan susunan monitor (mis. mencolok monitor eksternal) juga bisa menutup sesi dengan cara yang sama.
- **Layar terkunci**: GNOME menutup semua sesi remote, dan viewer terputus. kcgdesk tetap jalan. Selama layar terkunci, viewer menampilkan "layar laptop sedang terkunci" dan mencoba lagi sendiri sampai layar dibuka.
- **Izin tidak berlaku lagi** (jarang): sambungan dari HP ditolak dengan pesan untuk menyetujui ulang izin di laptop. Matikan lalu nyalakan kcgdesk di laptop, dan dialog izin akan muncul.

## Versi Windows

kcgdesk untuk Windows 10/11 (64-bit) berupa **aplikasi di system tray** dengan installer `kcgdesk-setup-0.1.0.exe`. Viewer-nya sama persis: browser di HP lewat Tailscale, wajib password.

### Pasang

Langkahnya ada di [Cara setup](#cara-setup). Installer meminta izin admin untuk memasang ke `C:\Program Files\kcgdesk` dan membuat aturan firewall.

### Pemakaian

- **Ikon tray** (pojok kanan bawah): klik kiri = buka pengaturan. Klik kanan = menu **Aktif**, **Nyalakan otomatis saat login**, **Hentikan remote sekarang** (muncul saat ada yang tersambung), dan **Keluar**.
- **Panel pengaturan** (`http://127.0.0.1:<port acak>/`, hanya dari PC itu, butuh kunci acak dari ikon tray): nyala/mati, nyala otomatis, alamat + QR untuk HP, ubah password. Tidak ada fitur lupa password; password hanya bisa diatur di PC itu.
- Setiap ada yang tersambung, Windows menampilkan **notifikasi** berisi alamat Tailscale HP-nya, dan ikon tray diberi **titik merah** selama di-remote. **Hentikan remote sekarang** memutus semua koneksi dan mematikan kcgdesk (seperti tombol Stop di indikator GNOME).
- Layar baru dibagikan saat ada yang tersambung. Kalau PC dikunci, semua koneksi diputus; HP tersambung lagi sendiri setelah PC dibuka.
- Saat pertama dipakai, kcgdesk mengatur dirinya **menyala otomatis saat login** (bisa dimatikan di panel). Port viewer hanya dibuka di alamat Tailscale (`-addr tailscale:8090` adalah bawaan di Windows).

### Encoder

`ffmpeg.exe` (dibawa installer) menangkap layar utama dengan `ddagrab` (Desktop Duplication). Saat kcgdesk menyala, encoder H.264 diuji berurutan dan yang pertama berhasil dipakai: NVIDIA NVENC → Intel Quick Sync → AMD AMF → Media Foundation (GPU) → x264 (CPU) → Media Foundation (CPU). Kalau satu encoder gagal dua kali saat dipakai, kcgdesk pindah ke encoder berikutnya; kalau `ddagrab` tidak jalan (mis. VM tanpa GPU), pindah ke `gdigrab`. Encoder yang dipakai tertulis di bagian bawah panel. Memaksa satu encoder: jalankan `kcgdesk.exe -encoder x264` (pilihan: `nvenc`, `qsv`, `amf`, `mf`, `x264`, `mf-sw`).

NVENC dan x264 sudah disetel supaya layar yang diam hemat kuota. Encoder lain masih memakai bitrate tetap karena belum bisa diuji.

### File

| Lokasi | Isi |
|---|---|
| `C:\Program Files\kcgdesk\` | `kcgdesk.exe`, `ffmpeg\ffmpeg.exe`, ikon, `uninstall.exe` |
| `%AppData%\kcgdesk\env` | Hash password (format sama dengan Linux) |
| `%LocalAppData%\kcgdesk\kcgdesk.log` | Log, buka dari panel → **Buka folder log** |

Uninstall lewat **Settings → Apps → kcgdesk**. Aturan firewall dan nyala otomatis ikut dihapus; hash password di `%AppData%\kcgdesk` dibiarkan supaya pasang ulang tidak perlu mengatur lagi.

### Build installer (dari Linux)

```bash
sudo apt install nsis
VERSION=0.1.0 windows/build.sh
```

Hasilnya `dist/kcgdesk-setup-0.1.0.exe`. Skrip mengunduh FFmpeg 9.1 build *essentials* gyan.dev (versi dan SHA-256 dikunci, disimpan di `~/.cache/kcgdesk-build`), cross-compile `kcgdesk.exe` (`GOOS=windows`, tanpa cgo), lalu membungkus semuanya dengan NSIS. Ikon dibuat ulang dengan `go run windows/icons/gen.go`.

### Batasan versi Windows

kcgdesk berjalan sebagai program biasa milik pengguna yang login, bukan layanan sistem seperti AnyDesk. Akibatnya:

- Layar kunci, layar login, dan jendela izin admin (UAC) tidak bisa ditangkap atau diklik dari HP.
- Jendela program yang jalan sebagai administrator (mis. Task Manager) terlihat, tapi tidak bisa diklik atau diketik.
- Hanya layar utama yang dibagikan.
- Belum ada suara dan mic HP.
- Exe dan installer belum bertanda tangan digital, jadi SmartScreen/antivirus bisa memberi peringatan.

## Akses dari luar rumah: Tailscale (cara yang dipakai)

Tailscale menghubungkan laptop dan HP dalam satu jaringan pribadi terenkripsi (WireGuard). Port kcgdesk tidak pernah terbuka ke internet, tidak perlu port forwarding, dan tetap jalan di balik CGNAT. Gratis untuk pemakaian pribadi.

1. **Laptop** (Ubuntu 26.04; ganti `resolute` dengan codename rilis lain):

   ```bash
   curl -fsSL https://pkgs.tailscale.com/stable/ubuntu/resolute.noarmor.gpg | sudo tee /usr/share/keyrings/tailscale-archive-keyring.gpg >/dev/null
   curl -fsSL https://pkgs.tailscale.com/stable/ubuntu/resolute.tailscale-keyring.list | sudo tee /etc/apt/sources.list.d/tailscale.list
   sudo apt-get update && sudo apt-get install -y tailscale
   sudo tailscale up
   ```

2. **HP**: pasang aplikasi Tailscale, login dengan **akun yang sama**, lalu izinkan koneksi VPN.
3. **Kunci kcgdesk ke Tailscale saja.** Paket .deb dan versi Windows sudah begini, jadi langkah ini hanya untuk kcgdesk yang dijalankan dari source. Ubah `ExecStart` di `~/.config/systemd/user/kcgdesk.service` menjadi:

   ```ini
   ExecStart=%h/Documents/kerja/upylon/desk/kcgdesk -addr tailscale:8090
   ```

   Lalu `systemctl --user daemon-reload && systemctl --user restart kcgdesk`. Agent mencari sendiri alamat Tailscale laptop (dan menunggu sampai 60 detik kalau Tailscale belum aktif saat login). HTTP maupun video hanya lewat Tailscale; dari Wi-Fi mana pun, port 8090 tertutup.

   Output-nya menampilkan alamat dan QR berlabel **(Tailscale)**, mis. `http://100.x.y.z:8090/#token=...`. Alamat itu bisa dibuka dari jaringan mana saja selama Tailscale di HP berstatus Connected, termasuk dari Wi-Fi rumah (Tailscale otomatis memakai jalur lokal).
4. Agar laptop tidak keluar dari tailnet setiap 180 hari: admin console Tailscale → Machines → laptop ini → **Disable key expiry**.

Cek jalur dari laptop: `tailscale ping <ip-hp>`. Tulisan `via <ip publik>` berarti koneksi langsung; `via DERP(...)` berarti lewat relay Tailscale, dan bisa lebih lambat.

Kalau di Android koneksi sering putus saat layar mati, matikan penghemat baterai untuk aplikasi Tailscale.

## Alternatif: kcgdesk-relay di VPS

Untuk akses tanpa aplikasi VPN di HP (cukup buka `https://domainmu`), arsitekturnya mirip AnyDesk/RustDesk: ada server perantara di internet. Butuh VPS dan domain.

```
HP (browser) ──HTTPS──► kcgdesk-relay di VPS ◄── WebSocket KELUAR ── agent kcgdesk di laptop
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

1. **DNS**: A record `kcgdesk.domainmu.com` → IP publik VPS. Kalau pakai Cloudflare, set **DNS only** (awan abu-abu), karena TURN butuh UDP langsung.
2. **Firewall** (ufw dan firewall di panel provider): TCP 80 dan 443, TCP+UDP 3478, UDP 49160–49200.

   ```bash
   sudo ufw allow 80,443/tcp && sudo ufw allow 3478 && sudo ufw allow 49160:49200/udp
   ```

3. **Pasang relay.** Salin dari laptop (`dist/` berisi binary amd64 dan arm64, pilih sesuai `uname -m` di VPS):

   ```bash
   scp dist/kcgdesk-relay-linux-amd64 deploy/kcgdesk-relay.service deploy/kcgdesk-relay.env vps:/tmp/
   ```

   Lalu di VPS:

   ```bash
   sudo install -m 755 /tmp/kcgdesk-relay-linux-amd64 /usr/local/bin/kcgdesk-relay
   sudo install -m 600 /tmp/kcgdesk-relay.env /etc/kcgdesk-relay.env
   sudo install -m 644 /tmp/kcgdesk-relay.service /etc/systemd/system/kcgdesk-relay.service
   sudo systemctl daemon-reload && sudo systemctl enable --now kcgdesk-relay
   journalctl -u kcgdesk-relay -f
   ```

   Isi `kcgdesk-relay.env` mengikuti [deploy/kcgdesk-relay.env.example](deploy/kcgdesk-relay.env.example). Dengan `DESK_TLS=auto`, relay mengurus HTTPS sendiri lewat Let's Encrypt, dan dengan begitu menyetujui Subscriber Agreement Let's Encrypt atas nama pemilik domain. Kalau port 80/443 sudah dipakai nginx, pakai `DESK_TLS=off` dan [deploy/nginx-kcgdesk.conf](deploy/nginx-kcgdesk.conf).

### 2. Sambungkan laptop

Tambahkan ke `~/.config/kcgdesk/env`, lalu `systemctl --user restart kcgdesk`:

```
DESK_RELAY_URL=wss://kcgdesk.domainmu.com/agent
DESK_RELAY_KEY=<sama dengan DESK_AGENT_KEY di VPS>
```

Output agent sekarang menampilkan `https://kcgdesk.domainmu.com/#token=...` beserta QR-nya. Untuk menguji jalur TURN, buka dengan `?relay=1` (`https://kcgdesk.domainmu.com/?relay=1#token=...`).

Build ulang relay untuk VPS:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/kcgdesk-relay-linux-amd64 ./relay
```

## Keamanan

- Siapa pun yang punya token atau password bisa mengendalikan layar sepenuhnya. Mode password lebih aman karena QR dan bookmark tidak memuat rahasia.
- Token dikirim di fragmen URL (`#`) dan header `Authorization`, jadi tidak tercatat di log server. Password tidak pernah ditulis ke URL.
- Video, suara, mic, dan input WebRTC terenkripsi (DTLS/SRTP). Di LAN, halaman dan signaling memakai **HTTP biasa**, atau HTTPS dengan sertifikat buatan kcgdesk (wajib untuk mic HP). Dari internet, selalu lewat **Tailscale** (seluruh lalu lintas terenkripsi WireGuard) atau **kcgdesk-relay dengan HTTPS**. Jangan membuka port 8090 laptop ke publik.
- Lewat Tailscale, semua perangkat di tailnet-mu bisa menjangkau port 8090; token tetap wajib. Kalau tailnet dipakai bersama orang lain, batasi lewat ACL Tailscale.
- Peringatan sertifikat HTTPS berarti sertifikatnya tidak diterbitkan lembaga sertifikat, bukan berarti enkripsinya lemah, dan peringatan itu muncul lagi sesekali (lihat [Suara dan mic](#suara-dan-mic)). Lewat Tailscale, aman dilanjutkan selama Tailscale di HP sedang tersambung dan alamatnya alamat Tailscale laptop (diawali `100.`, sama dengan di QR): Tailscale yang menjamin alamat itu memang laptopmu.
- Tanpa Tailscale (di LAN), peringatan yang sama juga muncul kalau ada perangkat lain yang menyamar jadi laptopmu, jadi lanjutkan hanya di jaringan yang kamu percaya.
- Suara laptop hanya dikirim ke HP yang menyalakan Suara, dan mic HP hanya terbuka selama tombol Mic nyala. Aplikasi kcgdesk di laptop menampilkan keduanya saat sedang dipakai.

## Batasan saat ini

- Hanya jalan di sesi yang sudah login **dan tidak terkunci**. Di Ubuntu, layar login GDM dan lock screen tidak terjangkau portal (pembatasan GNOME/Wayland, bukan bug). Batasan versi Windows ada di [bagiannya sendiri](#batasan-versi-windows).
- Satu monitor (stream pertama), dan belum ada transfer file. Clipboard hanya untuk teks. Suara dan mic HP baru ada di Ubuntu.
- kcgdesk-relay melayani satu komputer. TURN lewat TCP/TLS 443 hanya tersedia dengan TURN Cloudflare.
- Shortcut browser seperti Ctrl+W tidak bisa ditangkap, kecuali di layar penuh dengan Keyboard Lock (Chrome, di localhost/HTTPS).
- Input memakai method D-Bus portal `Notify*`. Bisa ditingkatkan ke libei (`ConnectToEIS`) supaya overhead lebih kecil.

## Ide langkah berikutnya

- Suara dan mic HP di Windows (WASAPI loopback, driver mic virtual)
- Bitrate adaptif (TWCC/REMB) dan pilihan resolusi
- Pilih monitor, multi-monitor
- Banyak komputer per relay (ID per mesin, seperti ID AnyDesk)

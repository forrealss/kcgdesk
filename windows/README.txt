kcgdesk untuk Windows
=====================

kcgdesk membuat PC ini bisa di-remote dari HP lewat browser. Koneksinya hanya
lewat jaringan Tailscale milikmu, dan setiap HP wajib memasukkan password.

Cara pakai
----------
1. Pasang aplikasi Tailscale di PC ini dan di HP (https://tailscale.com/download),
   lalu login dengan akun yang sama di keduanya.
2. Klik ikon kcgdesk di system tray (pojok kanan bawah) > Buka pengaturan.
3. Atur password (minimal 8 karakter).
4. Scan QR di pengaturan dengan HP, lalu masukkan password.

Selama ada yang me-remote, ikon kcgdesk diberi titik merah dan Windows
menampilkan notifikasi. Klik kanan ikon > "Hentikan remote sekarang" untuk
memutus semua koneksi dan mematikan kcgdesk.

Yang belum bisa (batasan program biasa di Windows)
--------------------------------------------------
- Layar kunci / layar login: koneksi diputus sampai layar dibuka di PC.
- Jendela izin admin (UAC): tidak terlihat dan tidak bisa diklik dari HP.
- Jendela program yang jalan sebagai administrator (mis. Task Manager):
  terlihat, tapi tidak bisa diklik atau diketik dari HP.
- Hanya layar utama yang dibagikan.

File
----
- Password (hash, bukan password aslinya): %AppData%\kcgdesk\env
- Log, kalau ada masalah:                  %LocalAppData%\kcgdesk\kcgdesk.log

Pihak ketiga
------------
Folder ffmpeg berisi FFmpeg (https://ffmpeg.org), build dari
https://www.gyan.dev/ffmpeg/builds/, berlisensi GPL v3 (lihat
ffmpeg\LICENSE.txt). Kode sumbernya tersedia di https://ffmpeg.org/download.html.
FFmpeg dipakai untuk menangkap dan meng-encode layar.

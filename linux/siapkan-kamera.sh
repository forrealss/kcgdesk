#!/bin/sh
# Kamera virtual "Kamera HP (kcgdesk)": kamera HP yang dikirim lewat kcgdesk
# tampil sebagai kamera biasa di Zoom, Meet, Discord, dan OBS. Modulnya
# (v4l2loopback) sudah ikut di Ubuntu; skrip ini hanya mengaktifkannya, juga
# untuk setiap kali laptop dinyalakan.
#
#   sudo sh linux/siapkan-kamera.sh          # aktifkan
#   sudo sh linux/siapkan-kamera.sh lepas    # batalkan
#   sh linux/siapkan-kamera.sh tulis FOLDER  # hanya tulis berkasnya (untuk paket .deb)
set -eu
umask 022

tulis() {
  mkdir -p "$1/modprobe.d" "$1/modules-load.d"
  # card_label sama dengan cameraLabel di camera.go. exclusive_caps: tanpa ini
  # Chrome dan Zoom tidak menganggapnya kamera. video_nr: supaya tidak merebut
  # nomor kamera bawaan laptop.
  printf '%s\n' '# kcgdesk: kamera virtual untuk kamera HP' \
    'options v4l2loopback devices=1 video_nr=42 exclusive_caps=1 card_label="Kamera HP (kcgdesk)"' >"$1/modprobe.d/kcgdesk.conf"
  printf '%s\n' '# kcgdesk: kamera virtual untuk kamera HP' v4l2loopback >"$1/modules-load.d/kcgdesk.conf"
}

case "${1:-pasang}" in
  pasang)
    tulis /etc
    # Sudah dimuat dengan pengaturan lain (mis. oleh OBS)? Muat ulang; gagal kalau sedang dipakai.
    if [ -d /sys/module/v4l2loopback ] && ! grep -qsF 'Kamera HP (kcgdesk)' /sys/class/video4linux/*/name; then
      modprobe -r v4l2loopback || { echo "Kamera virtual sedang dipakai aplikasi lain (mis. OBS). Tutup dulu, lalu coba lagi." >&2; exit 1; }
    fi
    modprobe v4l2loopback
    ;;
  lepas)
    rm -f /etc/modprobe.d/kcgdesk.conf /etc/modules-load.d/kcgdesk.conf
    modprobe -r v4l2loopback || true
    ;;
  tulis) tulis "$2" ;;
  *) echo "pakai: siapkan-kamera.sh [pasang|lepas|tulis FOLDER]" >&2; exit 2 ;;
esac

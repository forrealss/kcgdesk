#!/usr/bin/env bash
# Membuat paket Ubuntu kcgdesk: dist/kcgdesk_<versi>_<arsitektur>.deb
#
#   VERSION=0.2.0 linux/build-deb.sh
#   ARCH=arm64 VERSION=0.2.0 linux/build-deb.sh   # untuk laptop ARM64
#
# Butuh: go dan dpkg-deb (bawaan Ubuntu). Tidak perlu sudo.
#
# Isi paket:
#   /usr/bin/kcgdesk                      agent (Go, tanpa cgo)
#   /usr/bin/kcgdesk-control              aplikasi pengaturan (GTK4 + libadwaita)
#   /usr/lib/systemd/user/kcgdesk.service layanan per pengguna, tidak menyala sendiri
#   /usr/lib/modprobe.d, modules-load.d   mengaktifkan kamera virtual untuk kamera HP
#   /usr/share/gnome-shell/extensions     slider mic yang selalu tampil; tidak menyala sendiri
#   /usr/share/applications, icons, doc
set -euo pipefail
umask 022
cd "$(dirname "$0")/.."

VERSION="${VERSION:-0.2.0}"
ARCH="${ARCH:-amd64}"
MAINTAINER="${MAINTAINER:-kcgdesk <noreply@localhost>}"

case "$ARCH" in
  amd64 | arm64) ;;
  *) echo "ARCH harus amd64 atau arm64 (dapat: $ARCH)" >&2; exit 1 ;;
esac
if ! [[ "$VERSION" =~ ^[0-9]+(\.[0-9]+){0,3}$ ]]; then
  echo "VERSION harus angka, mis. 0.2.0 (dapat: $VERSION)" >&2
  exit 1
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
PKG="$WORK/kcgdesk"

echo "==> kcgdesk $VERSION ($ARCH)"
install -d "$PKG/DEBIAN" "$PKG/usr/bin" "$PKG/usr/lib/systemd/user" "$PKG/usr/share/applications" \
  "$PKG/usr/share/icons/hicolor/scalable/apps" "$PKG/usr/share/doc/kcgdesk"
CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath \
  -ldflags "-X main.version=$VERSION" -o "$PKG/usr/bin/kcgdesk" .
install -m 755 ui/kcgdesk-control.py "$PKG/usr/bin/kcgdesk-control"
install -m 644 linux/kcgdesk.service "$PKG/usr/lib/systemd/user/kcgdesk.service"
sed -e "s|@EXEC@|kcgdesk-control|" -e "s|@ICON@|local.kcgdesk.Control|" \
  ui/local.kcgdesk.Control.desktop.in >"$PKG/usr/share/applications/local.kcgdesk.Control.desktop"
install -m 644 ui/kcgdesk.svg "$PKG/usr/share/icons/hicolor/scalable/apps/local.kcgdesk.Control.svg"
install -m 644 linux/copyright "$PKG/usr/share/doc/kcgdesk/copyright"
# Kamera virtual (lihat linux/siapkan-kamera.sh); modulnya sudah ikut di kernel Ubuntu.
install -D -m 755 linux/siapkan-kamera.sh "$PKG/usr/lib/kcgdesk/siapkan-kamera.sh"
sh linux/siapkan-kamera.sh tulis "$PKG/usr/lib"
install -D -m 644 -t "$PKG/usr/share/gnome-shell/extensions/slider-mic@kcgdesk" linux/slider-mic@kcgdesk/*
cat >"$PKG/DEBIAN/postinst" <<'EOF2'
#!/bin/sh
set -e
if [ "$1" = configure ]; then
  modprobe v4l2loopback 2>/dev/null || true # tanpa modul ini, hanya fitur kamera HP yang tidak ada
fi
EOF2
chmod 755 "$PKG/DEBIAN/postinst"

# Dependensi: GStreamer (tangkap layar + encode), portal GNOME (izin layar dan
# input), dan GTK4/libadwaita lewat Python untuk aplikasi pengaturan.
# Tailscale tidak ada di repositori Ubuntu, jadi hanya disarankan.
cat >"$PKG/DEBIAN/control" <<EOF
Package: kcgdesk
Version: $VERSION
Architecture: $ARCH
Maintainer: $MAINTAINER
Installed-Size: $(du -sk --exclude=DEBIAN "$PKG" | cut -f1)
Depends: gstreamer1.0-tools, gstreamer1.0-pipewire, gstreamer1.0-plugins-base, gstreamer1.0-plugins-good, gstreamer1.0-plugins-bad, gstreamer1.0-x, pipewire-bin, libpipewire-0.3-modules, xdg-desktop-portal, xdg-desktop-portal-gnome, python3, python3-gi, gir1.2-gtk-4.0, gir1.2-adw-1, librsvg2-common
Recommends: gstreamer1.0-gl, gstreamer1.0-gtk4, gir1.2-gstreamer-1.0
Suggests: tailscale
Section: net
Priority: optional
Homepage: https://github.com/rescom-software/kcgdesk
Description: remote desktop Ubuntu GNOME (Wayland) dari browser HP
 kcgdesk membuat laptop Ubuntu bisa di-remote dari HP lewat browser (WebRTC).
 Layar dan input lewat xdg-desktop-portal, jadi jalan di Wayland tanpa perlu
 mematikan apa pun. Akses hanya lewat Tailscale dan wajib password.
 .
 Setelah dipasang, buka aplikasi "kcgdesk" dari menu untuk mengatur password,
 menyalakan kcgdesk, dan melihat QR untuk HP.
EOF

mkdir -p dist
OUT="dist/kcgdesk_${VERSION}_${ARCH}.deb"
dpkg-deb --root-owner-group -Zxz --build "$PKG" "$OUT" >/dev/null
ls -lh "$OUT"
sha256sum "$OUT"

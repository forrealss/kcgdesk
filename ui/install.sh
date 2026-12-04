#!/bin/sh
# Pasang aplikasi kcgdesk ke menu aplikasi GNOME (hanya untuk user ini), untuk
# kcgdesk yang dijalankan dari folder proyek. Paket .deb memasangnya sendiri.
set -e
DIR=$(cd "$(dirname "$0")" && pwd)
APPS="${XDG_DATA_HOME:-$HOME/.local/share}/applications"
mkdir -p "$APPS"
rm -f "$APPS/local.desk.Control.desktop" # launcher lama (sebelum ganti nama ke kcgdesk)
sed -e "s|@EXEC@|/usr/bin/python3 $DIR/kcgdesk-control.py|" -e "s|@ICON@|$DIR/kcgdesk.svg|" \
  "$DIR/local.kcgdesk.Control.desktop.in" > "$APPS/local.kcgdesk.Control.desktop"
chmod +x "$DIR/kcgdesk-control.py"
update-desktop-database "$APPS" 2>/dev/null || true
echo "Terpasang. Cari \"kcgdesk\" di menu aplikasi."

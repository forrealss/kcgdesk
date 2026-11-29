#!/bin/sh
# Pasang aplikasi desk ke menu aplikasi GNOME (hanya untuk user ini).
set -e
DIR=$(cd "$(dirname "$0")" && pwd)
APPS="${XDG_DATA_HOME:-$HOME/.local/share}/applications"
mkdir -p "$APPS"
sed "s|@DIR@|$DIR|g" "$DIR/local.desk.Control.desktop.in" > "$APPS/local.desk.Control.desktop"
chmod +x "$DIR/desk-control.py"
update-desktop-database "$APPS" 2>/dev/null || true
echo "Terpasang. Cari \"desk\" di menu aplikasi."

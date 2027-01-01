#!/bin/sh
# Slider mic yang selalu tampil di menu kanan atas GNOME, di bawah slider volume.
# GNOME sendiri menyembunyikannya selama tidak ada aplikasi yang memakai mic.
# Ini memasang ekstensi linux/slider-mic@kcgdesk, hanya untuk akun ini, tanpa sudo.
#
#   sh linux/slider-mic.sh          # pasang dan nyalakan
#   sh linux/slider-mic.sh lepas    # batalkan
#
# GNOME hanya membaca ekstensi baru saat login, jadi setelah memasangnya nyalakan
# ulang laptopnya, atau Log Out lalu masuk lagi. Mengunci layar tidak cukup.
set -eu
UUID=slider-mic@kcgdesk
DIR=$(cd "$(dirname "$0")" && pwd)
DEST="${XDG_DATA_HOME:-$HOME/.local/share}/gnome-shell/extensions/$UUID"

# atur nyala|mati: ubah daftar ekstensi yang dinyalakan, tanpa menyentuh yang lain.
# (gnome-extensions enable menolak ekstensi yang belum dibaca GNOME.)
atur() {
  /usr/bin/python3 - "$UUID" "$1" <<'PY'
import sys
from gi.repository import Gio

uuid, on = sys.argv[1], sys.argv[2] == "nyala"
s = Gio.Settings.new("org.gnome.shell")
for key, want in (("enabled-extensions", on), ("disabled-extensions", False)):
    now = s.get_strv(key)
    if want != (uuid in now):
        s.set_strv(key, now + [uuid] if want else [u for u in now if u != uuid])
Gio.Settings.sync()
PY
}

case "${1:-pasang}" in
  pasang)
    mkdir -p "$DEST"
    cp "$DIR/$UUID/metadata.json" "$DIR/$UUID/extension.js" "$DEST/"
    atur nyala
    echo "Terpasang. Nyalakan ulang laptopnya, atau Log Out lalu masuk lagi (mengunci layar tidak cukup). Setelah itu slider mic selalu ada di bawah slider volume."
    ;;
  lepas)
    atur mati
    rm -f "$DEST/metadata.json" "$DEST/extension.js"
    rmdir "$DEST" 2>/dev/null || true
    echo "Dilepas. Slider mic kembali mengikuti aturan GNOME: hanya tampil selama ada yang memakai mic."
    ;;
  *) echo "pakai: slider-mic.sh [pasang|lepas]" >&2; exit 2 ;;
esac

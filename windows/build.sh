#!/usr/bin/env bash
# Membuat installer Windows kcgdesk dari Linux: dist/kcgdesk-setup-<versi>.exe
#
#   VERSION=0.2.0 windows/build.sh
#
# Butuh: go, curl, unzip, sha256sum, dan makensis (sudo apt install nsis).
# Tanpa sudo: MAKENSIS=/path/ke/makensis NSISDIR=/path/ke/share/nsis windows/build.sh
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION="${VERSION:-0.2.0}"
MAKENSIS="${MAKENSIS:-makensis}"

# FFmpeg untuk Windows (build "essentials" dari gyan.dev): menangkap layar
# (ddagrab/gdigrab) dan encoder H.264 (NVENC, Quick Sync, AMF, Media
# Foundation, x264). Versi dan checksum dikunci.
FFMPEG_VER="9.1"
FFMPEG_ZIP="ffmpeg-${FFMPEG_VER}-essentials_build.zip"
FFMPEG_URL="https://github.com/GyanD/codexffmpeg/releases/download/${FFMPEG_VER}/${FFMPEG_ZIP}"
FFMPEG_SHA256="b9bbbb3acece000cbeec994f856649354e52c773807841e78908374b24d658fd"

CACHE="${XDG_CACHE_HOME:-$HOME/.cache}/kcgdesk-build"
OUT="dist/windows"

if ! command -v "$MAKENSIS" >/dev/null; then
  echo "makensis tidak ditemukan. Pasang dengan: sudo apt install nsis" >&2
  exit 1
fi
if ! [[ "$VERSION" =~ ^[0-9]+(\.[0-9]+){0,3}$ ]]; then
  echo "VERSION harus angka, mis. 0.2.0 (dapat: $VERSION)" >&2
  exit 1
fi

echo "==> FFmpeg $FFMPEG_VER"
mkdir -p "$CACHE" "$OUT/ffmpeg"
if [ ! -f "$CACHE/$FFMPEG_ZIP" ]; then
  curl -fL --retry 3 -o "$CACHE/$FFMPEG_ZIP.part" "$FFMPEG_URL"
  mv "$CACHE/$FFMPEG_ZIP.part" "$CACHE/$FFMPEG_ZIP"
fi
echo "$FFMPEG_SHA256  $CACHE/$FFMPEG_ZIP" | sha256sum -c --quiet -
unzip -o -j -q "$CACHE/$FFMPEG_ZIP" "ffmpeg-${FFMPEG_VER}-essentials_build/bin/ffmpeg.exe" -d "$OUT/ffmpeg"
unzip -o -j -q "$CACHE/$FFMPEG_ZIP" "ffmpeg-${FFMPEG_VER}-essentials_build/LICENSE" -d "$OUT/ffmpeg"
mv -f "$OUT/ffmpeg/LICENSE" "$OUT/ffmpeg/LICENSE.txt"

echo "==> kcgdesk.exe $VERSION"
# -H windowsgui: aplikasi tray, tanpa jendela konsol.
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath \
  -ldflags "-H windowsgui -X main.version=$VERSION" -o "$OUT/kcgdesk.exe" .
cp windows/README.txt "$OUT/README.txt"

echo "==> installer"
QUAD="$VERSION"
while [ "$(tr -cd . <<<"$QUAD" | wc -c)" -lt 3 ]; do QUAD="$QUAD.0"; done
SETUP="dist/kcgdesk-setup-$VERSION.exe"
"$MAKENSIS" -V2 -DVERSION="$VERSION" -DVERSION_QUAD="$QUAD" -DSRCDIR="$PWD/$OUT" \
  -DOUTFILE="$PWD/$SETUP" windows/installer.nsi

ls -lh "$SETUP"
sha256sum "$SETUP"

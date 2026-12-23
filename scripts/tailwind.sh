#!/usr/bin/env bash
# Kompilasi web/src/app.css -> web/static/app.css dengan Tailwind CSS
# standalone CLI dan plugin daisyUI (tanpa Node.js). Jalankan dari root repo.
# Unduhan disimpan di .tools/ (tidak dikomit) dan dilewati bila sudah ada.
# daisyui-theme.js dipakai app.css untuk dua tema panel (dbpanel-gelap,
# dbpanel-terang); huruf di web/static/fonts tidak dibangun di sini.
set -euo pipefail

TAILWIND_VERSION="${TAILWIND_VERSION:-v4.1.14}"
DAISYUI_VERSION="${DAISYUI_VERSION:-v5.1.29}"
# sha256 berkas rilis di atas (untuk Tailwind sama dengan sha256sums.txt
# rilisnya). Ganti bersama versinya.
TAILWIND_SHA256_X64="${TAILWIND_SHA256_X64:-bc34c301b080b6e6b98ed24118419833f966f6f347e556945d6557d36a44a56e}"
TAILWIND_SHA256_ARM64="${TAILWIND_SHA256_ARM64:-314941f5f6e143e74e740c587ad1fbaaede5462572dd330bbe0937e611e966db}"
DAISYUI_SHA256="${DAISYUI_SHA256:-5ce4da3c0b5aa26d801e87841eb5f1af299a9ce5f0204edecb229cfea03f815e}"
DAISYUI_THEME_SHA256="${DAISYUI_THEME_SHA256:-1db73365a7474c25dca653e8557d1e9939176af60b79e4dd3378939845741e6f}"
TOOLS=.tools

case "$(uname -m)" in
	x86_64 | amd64) TW_ARCH=x64 TW_SHA256=$TAILWIND_SHA256_X64 ;;
	aarch64 | arm64) TW_ARCH=arm64 TW_SHA256=$TAILWIND_SHA256_ARM64 ;;
	*) echo "arsitektur tidak didukung: $(uname -m)" >&2; exit 1 ;;
esac

download() { # url target sha256; juga memeriksa berkas yang sudah ada
	if [ ! -f "$2" ]; then
		curl -fsSL -o "$2.tmp" "$1"
		mv "$2.tmp" "$2"
	fi
	local got
	got="$(sha256sum "$2" | cut -d' ' -f1)"
	if [ "$got" != "$3" ]; then
		rm -f "$2"
		echo "Integritas $1 tidak cocok: $got" >&2
		exit 1
	fi
}

mkdir -p "$TOOLS"
TW="$TOOLS/tailwindcss-${TAILWIND_VERSION}-linux-${TW_ARCH}"
download "https://github.com/tailwindlabs/tailwindcss/releases/download/${TAILWIND_VERSION}/tailwindcss-linux-${TW_ARCH}" "$TW" "$TW_SHA256"
chmod +x "$TW"

# Plugin daisyUI dikunci ke versinya lewat penanda; ganti versi = unduh ulang.
if [ "$(cat "$TOOLS/daisyui.version" 2>/dev/null)" != "$DAISYUI_VERSION" ]; then
	rm -f "$TOOLS/daisyui.js" "$TOOLS/daisyui-theme.js"
fi
DAISYUI_URL="https://github.com/saadeghi/daisyui/releases/download/${DAISYUI_VERSION}"
download "$DAISYUI_URL/daisyui.js" "$TOOLS/daisyui.js" "$DAISYUI_SHA256"
download "$DAISYUI_URL/daisyui-theme.js" "$TOOLS/daisyui-theme.js" "$DAISYUI_THEME_SHA256"
echo "$DAISYUI_VERSION" > "$TOOLS/daisyui.version"

"$TW" -i web/src/app.css -o web/static/app.css --minify
echo "Tailwind ${TAILWIND_VERSION} + daisyUI ${DAISYUI_VERSION} -> web/static/app.css"

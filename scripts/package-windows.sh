#!/usr/bin/env bash
# Cross-builds the Windows app (CGO_ENABLED=0): $DIST/Knoll-<v>-windows-<arch>-setup.exe (NSIS) and .zip.
# Needs makensis (brew install makensis, or apt install nsis). ARCH=amd64 (default) or arm64.
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "$0")/lib.sh"
require_ui

ARCH="${ARCH:-amd64}"
WEBVIEW2_BOOTSTRAPPER="https://go.microsoft.com/fwlink/p/?LinkId=2124703" # Evergreen bootstrapper
command -v makensis >/dev/null || { echo "makensis is missing (brew install makensis, or apt install nsis)" >&2; exit 1; }
work="$(mktemp -d "${TMPDIR:-/tmp}/knoll-windows.XXXXXX")"
trap 'rm -rf "$work"; rm -f "$ROOT"/desktop/rsrc_windows_*.syso' EXIT
stage="$work/stage"
mkdir -p "$stage"

log "Windows resources (icon, manifest, version $VERSION)"
go run ./desktop/tools/assets winres -version "$VERSION"
log "building knoll-desktop.exe (windows/$ARCH)"
CGO_ENABLED=0 GOOS=windows GOARCH="$ARCH" go build -tags "$DESKTOP_TAGS" -trimpath \
	-ldflags "$LDFLAGS -H windowsgui" -o "$stage/knoll-desktop.exe" ./desktop
log "building knoll.exe (windows/$ARCH)"
CGO_ENABLED=0 GOOS=windows GOARCH="$ARCH" go build -tags "$CLI_TAGS" -trimpath -ldflags "$LDFLAGS" -o "$stage/knoll.exe" ./cmd/knoll
dist_readme "$stage/README.md"
cp desktop/build/icon.ico LICENSE NOTICE THIRD_PARTY_LICENSES "$stage/"

zip="$DIST/Knoll-${VERSION#v}-windows-$ARCH.zip"
rm -f "$zip"
(cd "$stage" && zip -qX "$zip" knoll-desktop.exe knoll.exe README.md LICENSE NOTICE THIRD_PARTY_LICENSES)
log "built $zip"

# The installer runs the bootstrapper only when the WebView2 runtime is missing.
# A stalled connection fails in 30 s and is tried again, not after 15 min (seen on a VPN link).
curl -fsSL --connect-timeout 30 --max-time 300 --retry 5 --retry-all-errors -o "$stage/MicrosoftEdgeWebview2Setup.exe" "$WEBVIEW2_BOOTSTRAPPER"
setup="$DIST/Knoll-${VERSION#v}-windows-$ARCH-setup.exe"
rm -f "$setup"
makensis -V2 -DVERSION="${VERSION#v}" -DVERSION_NUM="$SHORT_VERSION.0" -DSRCDIR="$stage" \
	-DOUTFILE="$setup" desktop/packaging/windows/installer.nsi
log "built $setup"

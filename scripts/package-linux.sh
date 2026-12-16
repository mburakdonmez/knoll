#!/usr/bin/env bash
# Builds the Linux desktop app for the host arch (GTK 3 + WebKitGTK 4.1) and the knoll CLI, and packs
# dist/Knoll-<version>-linux-<arch>.AppImage (CLI in usr/bin) and dist/knoll_<version>_<arch>.deb (/usr/bin/knoll).
# Build deps (Debian/Ubuntu): build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev file
# SKIP_APPIMAGE=1 builds only the .deb.
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "$0")/lib.sh"
require_ui

WAILS3="github.com/wailsapp/wails/v3/cmd/wails3@v3.0.0"
NFPM="github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.48.0"
arch="$(go env GOARCH)"
work="$(mktemp -d "${TMPDIR:-/tmp}/knoll-linux.XXXXXX")"
trap 'rm -rf "$work"' EXIT
stage="$work/stage"
mkdir -p "$stage"

log "building knoll-desktop for linux/$arch"
CGO_ENABLED=1 go build -tags "${DESKTOP_TAGS/desktop,/desktop,gtk3,}" -trimpath -ldflags "$LDFLAGS" \
	-o "$stage/knoll-desktop" ./desktop
log "building knoll CLI for linux/$arch"
CGO_ENABLED=0 go build -tags "$CLI_TAGS" -trimpath -ldflags "$LDFLAGS" -o "$stage/knoll" ./cmd/knoll
cli_version="$("$stage/knoll" --version)"
[[ "$cli_version" == *" $VERSION" ]] || { echo "knoll reports '$cli_version', want $VERSION" >&2; exit 1; }
# The root helper runs this knoll as root: a release build must not trust a test key.
if [ "$UPDATETEST" = 0 ] && grep -q KNOLL_UPDATE_TEST_PUBKEY "$stage/knoll"; then
	echo "knoll trusts a test key in a release build" >&2
	exit 1
fi

# Debian versions must start with a digit and "~" sorts a pre-release before its release.
deb_version="${VERSION#v}"
[[ "$deb_version" =~ ^[0-9] ]] || deb_version="0.0.0~${deb_version}"
deb_version="${deb_version//-/\~}"
log "packing .deb ($deb_version)"
# nfpm does not expand variables in file paths, so fill in the config here.
sed -e "s|\${VERSION}|$deb_version|g" -e "s|\${ARCH}|$arch|g" -e "s|\${STAGE}|$stage|g" \
	desktop/packaging/linux/nfpm.yaml >"$work/nfpm.yaml"
# The file name keeps "-": GitHub release assets cannot hold the "~" of the package version.
go run "$NFPM" package --config "$work/nfpm.yaml" --packager deb --target "$DIST/knoll_${VERSION#v}_$arch.deb"

[ "${SKIP_APPIMAGE:-0}" = 1 ] && exit 0

# linuxdeploy wants the icon file named after the desktop file's Icon= key.
icon="$work/com.mburakdonmez.knoll.png"
cp desktop/build/hicolor/256x256.png "$icon"
log "packing AppImage"
# The wails3 tool links GTK too; gtk3 matches the build deps above (its default is GTK 4).
go run -tags gtk3 "$WAILS3" generate appimage -binary "$stage/knoll-desktop" -icon "$icon" \
	-desktopfile desktop/packaging/linux/com.mburakdonmez.knoll.desktop \
	-outputdir "$work" -builddir "$work/appimage"
case "$arch" in
amd64) aarch=x86_64 ;;
arm64) aarch=aarch64 ;;
*) aarch="$arch" ;;
esac
# wails3 packs only the app binary. Add the CLI to the AppDir it left behind and pack again.
appdir="$work/appimage/knoll-desktop-$aarch.AppDir"
install -m 0755 "$stage/knoll" "$appdir/usr/bin/knoll"
install -D -m 0644 -t "$appdir/usr/share/doc/knoll" LICENSE NOTICE THIRD_PARTY_LICENSES
# The AppDir has libraries of this system (GTK, WebKitGTK, mostly LGPL): add their license files and sources.
bundled=()
while IFS= read -r f; do
	pkg="$(dpkg -S "*/$(basename "$f")" 2>/dev/null | head -n 1 | cut -d: -f1 | cut -d, -f1)" || true
	[ -z "$pkg" ] || bundled+=("$pkg")
done < <(find "$appdir/usr/lib" -type f)
[ "${#bundled[@]}" -gt 0 ] || { echo "no Ubuntu package owns a library of $appdir/usr/lib" >&2; exit 1; }
mapfile -t bundled < <(printf '%s\n' "${bundled[@]}" | LC_ALL=C sort -u)
for p in "${bundled[@]}"; do
	install -D -m 0644 "/usr/share/doc/$p/copyright" "$appdir/usr/share/doc/$p/copyright"
done
sh images/shell/knoll-sources "$appdir/usr/share/doc/knoll-sources.txt" "${bundled[@]}"
log "AppImage: ${#bundled[@]} Ubuntu packages of bundled libraries in usr/share/doc/knoll-sources.txt"
rm -f "$work/knoll-desktop-$aarch.AppImage"
(cd "$work/appimage" && OUTPUT="knoll-desktop-$aarch.AppImage" NO_STRIP=1 \
	"./linuxdeploy-$aarch.AppImage" --appimage-extract-and-run --appdir "$appdir" --output appimage)
out="$DIST/Knoll-${VERSION#v}-linux-$aarch.AppImage"
mv "$work/appimage/knoll-desktop-$aarch.AppImage" "$out"
log "built $out"

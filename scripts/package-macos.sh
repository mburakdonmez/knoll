#!/usr/bin/env bash
# Builds the macOS desktop app on a Mac: a universal (arm64 + x86_64) Knoll.app with the
# knoll CLI in Contents/Resources/bin, ad-hoc signed, packed as
# dist/Knoll-<version>-macos-universal.dmg and .zip.
# APP_ONLY=1 stops after Knoll.app (no dmg/zip). ARCHS="arm64" builds one arch.
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "$0")/lib.sh"
require_ui

ARCHS="${ARCHS:-arm64 amd64}"
export MACOSX_DEPLOYMENT_TARGET="${MACOSX_DEPLOYMENT_TARGET:-11.0}" # same minimum the Go linker uses
work="$(mktemp -d "${TMPDIR:-/tmp}/knoll-macos.XXXXXX")"
trap 'rm -rf "$work"' EXIT

bins=()
clis=()
for arch in $ARCHS; do
	log "building desktop app for darwin/$arch"
	CGO_ENABLED=1 GOOS=darwin GOARCH="$arch" go build -tags "$DESKTOP_TAGS" -trimpath \
		-ldflags "$LDFLAGS" -o "$work/Knoll-$arch" ./desktop
	bins+=("$work/Knoll-$arch")
	log "building knoll CLI for darwin/$arch"
	CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build -tags "$CLI_TAGS" -trimpath -ldflags "$LDFLAGS" -o "$work/cli-$arch" ./cmd/knoll
	clis+=("$work/cli-$arch") # not "knoll-$arch": that is "Knoll-$arch" on a case-insensitive disk
done

app="$DIST/Knoll.app"
rm -rf "$app"
# The CLI is not in Contents/MacOS: on a case-insensitive disk "knoll" is the same name as "Knoll".
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources/bin"
lipo -create -output "$app/Contents/MacOS/Knoll" "${bins[@]}"
lipo -create -output "$app/Contents/Resources/bin/knoll" "${clis[@]}"
cp desktop/build/icon.icns "$app/Contents/Resources/icon.icns"
if cmp -s "$app/Contents/MacOS/Knoll" "$app/Contents/Resources/bin/knoll"; then
	echo "the app and the CLI are the same binary" >&2
	exit 1
fi
cp LICENSE NOTICE THIRD_PARTY_LICENSES "$app/Contents/Resources/"
sed -e "s/@SHORT_VERSION@/$SHORT_VERSION/g" -e "s/@VERSION@/$VERSION/g" \
	desktop/packaging/darwin/Info.plist >"$app/Contents/Info.plist"
plutil -lint "$app/Contents/Info.plist" >/dev/null
# Ad-hoc signature: required to run on Apple silicon. Developer ID signing and notarization: desktop/README.md.
# Nested code is signed first, then the bundle seals it.
codesign --force --sign - --timestamp=none "$app/Contents/Resources/bin/knoll"
codesign --force --sign - --timestamp=none "$app"
codesign --verify --strict "$app"
cli_version="$("$app/Contents/Resources/bin/knoll" --version)"
[[ "$cli_version" == *" $VERSION" ]] || { echo "bundled knoll reports '$cli_version', want $VERSION" >&2; exit 1; }
log "built $app ($(lipo -archs "$app/Contents/MacOS/Knoll"); $cli_version)"

[ "${APP_ONLY:-0}" = 1 ] && exit 0

suffix="macos-universal"
[ "$(wc -w <<<"$ARCHS")" -eq 1 ] && suffix="macos-$(tr -d ' ' <<<"$ARCHS")"
dmg="$DIST/Knoll-${VERSION#v}-$suffix.dmg"
zip="$DIST/Knoll-${VERSION#v}-$suffix.zip"
mkdir -p "$work/dmg"
cp -R "$app" "$work/dmg/"
ln -s /Applications "$work/dmg/Applications"
rm -f "$dmg" "$zip"
hdiutil create -quiet -volname "Knoll" -srcfolder "$work/dmg" -fs HFS+ -format UDZO -ov "$dmg"
ditto -c -k --keepParent "$app" "$zip"
log "built $dmg and $zip"

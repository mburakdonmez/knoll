#!/usr/bin/env bash
# Cross-builds the knoll CLI/server (CGO_ENABLED=0) for linux, darwin and windows on
# amd64 and arm64. Output: $DIST/knoll_<version>_<os>_<arch>.tar.gz (.zip for windows), each
# with the binary, LICENSE, NOTICE, THIRD_PARTY_LICENSES and a short README.md (dist_readme in lib.sh).
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "$0")/lib.sh"
require_ui

TARGETS="${TARGETS:-linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64}"
work="$(mktemp -d "${TMPDIR:-/tmp}/knoll-dist.XXXXXX")"
trap 'rm -rf "$work"' EXIT
dist_readme "$work/README.md"

for target in $TARGETS; do
	os="${target%/*}"
	arch="${target#*/}"
	exe=""
	[ "$os" = windows ] && exe=".exe"
	name="knoll_${VERSION#v}_${os}_${arch}"
	stage="$work/$name"
	mkdir -p "$stage"
	log "building $name"
	CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -tags "$CLI_TAGS" -trimpath -ldflags "$LDFLAGS" -o "$stage/knoll$exe" ./cmd/knoll
	cp "$work/README.md" LICENSE NOTICE THIRD_PARTY_LICENSES "$stage/"
	if [ "$os" = windows ]; then
		rm -f "$DIST/$name.zip"
		(cd "$work" && zip -qrX "$DIST/$name.zip" "$name")
	else
		tar "${TAR_OPTS[@]}" -C "$work" -czf "$DIST/$name.tar.gz" "$name"
	fi
done
log "archives in $DIST"

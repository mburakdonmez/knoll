#!/usr/bin/env bash
# Writes THIRD_PARTY_LICENSES for the Go modules of the shipped programs and the npm packages of the UI bundle,
# and NOTICE with the NOTICE files of these components.
# Usage: scripts/third-party-licenses.sh [--check]. Needs go, bun and ui/node_modules.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
OUT="$ROOT/THIRD_PARTY_LICENSES"
NOTICE_OUT="$ROOT/NOTICE"
MAIN_MODULE="$(go list -m)"

die() {
	printf 'third-party-licenses.sh: %s\n' "$*" >&2
	exit 1
}

check=0
case "${1:-}" in
--check) check=1 ;;
"") ;;
-h | --help) sed -n '2,4p' "$0" | sed 's/^# \{0,1\}//'; echo '--check: compare with the committed files, change nothing'; exit 0 ;;
*) die "unknown option $1 (see --help)" ;;
esac
[ -d ui/node_modules ] || die "ui/node_modules is missing: run cd ui && bun install --frozen-lockfile"

work="$(mktemp -d "${TMPDIR:-/tmp}/knoll-licenses.XXXXXX")"
trap 'rm -rf "$work"' EXIT

# spdx FILE prints the SPDX id of a license text, or "see the text" when it is not a known one.
spdx() {
	if grep -q 'Mozilla Public License' "$1" && grep -Eq 'Version 2\.0|version 2\.0' "$1"; then
		echo MPL-2.0
	elif grep -q 'Apache License' "$1" && grep -q 'Version 2.0' "$1"; then
		echo Apache-2.0
	elif grep -q 'Permission is hereby granted, free of charge' "$1"; then
		echo MIT
	elif grep -q 'Redistribution and use in source and binary forms' "$1"; then
		if grep -Eq 'Neither the name|names of its contributors' "$1"; then echo BSD-3-Clause; else echo BSD-2-Clause; fi
	elif grep -Eq 'Permission to use, copy, modify, and/or distribute|Permission to use, copy, modify, and distribute' "$1"; then
		echo ISC
	else
		echo "see the text"
	fi
}

# license_files DIR prints the license, copying, notice and patents files of DIR, sorted.
license_files() {
	find "$1" -maxdepth 1 -type f | LC_ALL=C sort |
		grep -Ei '/(licen[cs]e|copying|notice|patents)([._-][^/]*)?$' || true
}

# proxy_path PATH escapes the capital letters of a module path for proxy.golang.org (A -> !a).
proxy_path() {
	printf '%s' "$1" | awk '{
		out = ""
		for (i = 1; i <= length($0); i++) {
			c = substr($0, i, 1)
			if (c ~ /[A-Z]/) out = out "!" tolower(c); else out = out c
		}
		print out
	}'
}

# text FILE prints FILE as LF text without trailing blank lines. Vite lists the tools inside its own package
# after the cut line.
text() {
	tr -d '\r' <"$1" | sed '/^# Licenses of bundled dependencies/,$d' | sed -e :a -e '/^\n*$/{$d;N;ba' -e '}'
}

# entry KIND NAME VERSION LICENSE SOURCE FILE... appends one component to $work/entries, and its NOTICE
# files to $work/notices.
entry() {
	local kind="$1" name="$2" version="$3" license="$4" source="$5"
	shift 5
	{
		printf '%s\n' '================================================================================'
		printf '%s: %s%s\n' "$kind" "$name" "${version:+ $version}"
		printf 'License: %s\n' "$license"
		printf 'Source: %s\n' "$source"
		for f in "$@"; do
			printf '%s\n' '--------------------------------------------------------------------------------'
			printf '%s\n\n' "$(basename "$f")"
			text "$f"
			printf '\n'
		done
	} >>"$work/entries"
	# Section 4(d) of the Apache License 2.0: a redistribution keeps the NOTICE files of the components.
	for f in "$@"; do
		case "$(basename "$f")" in
		[Nn][Oo][Tt][Ii][Cc][Ee]*)
			printf -- '--- %s %s ---\n\n' "$name" "$version" >>"$work/notices"
			text "$f" >>"$work/notices"
			printf '\n' >>"$work/notices"
			;;
		esac
	done
	if [ "$license" = MPL-2.0 ]; then
		printf -- '- %s %s: %s\n' "$name" "$version" "$source" >>"$work/mpl"
	fi
}

: >"$work/entries"
: >"$work/mpl"
: >"$work/notices"

# Go: the modules that the release builds link (scripts/dist-cli.sh and scripts/package-*.sh).
targets=(
	"0 linux amd64 " "0 linux arm64 " "0 darwin amd64 " "0 darwin arm64 " "0 windows amd64 " "0 windows arm64 "
	"1 darwin amd64 desktop,production" "1 darwin arm64 desktop,production"
	"0 windows amd64 desktop,production" "1 linux amd64 desktop,gtk3,production"
)
for t in "${targets[@]}"; do
	read -r cgo os arch tags <<<"$t"
	pkg=./cmd/knoll
	[ -z "$tags" ] || pkg=./desktop
	CGO_ENABLED="$cgo" GOOS="$os" GOARCH="$arch" go list -deps -tags "$tags" \
		-f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}{{end}}{{end}}' "$pkg" >>"$work/go-mods"
done
LC_ALL=C sort -u "$work/go-mods" | sed '/^$/d' >"$work/go-mods.sorted"
cut -d' ' -f1 "$work/go-mods.sorted" | xargs go mod download

# Homebrew keeps the Go LICENSE one folder above GOROOT.
goroot="$(go env GOROOT)"
goroot_license="$goroot/LICENSE"
[ -f "$goroot_license" ] || goroot_license="$(dirname "$goroot")/LICENSE"
[ -f "$goroot_license" ] || die "no LICENSE in $goroot or its parent folder"
entry "Go" "Go standard library" "" "$(spdx "$goroot_license")" "https://go.dev/dl/" "$goroot_license"
while read -r path version; do
	[ "$path" != "$MAIN_MODULE" ] || continue
	dir="$(go list -m -f '{{.Dir}}' "$path")"
	[ -n "$dir" ] || die "no module folder for $path"
	files=()
	while IFS= read -r f; do files+=("$f"); done < <(license_files "$dir")
	[ "${#files[@]}" -gt 0 ] || die "no license file in $dir ($path $version)"
	entry "Go module" "$path" "$version" "$(spdx "${files[0]}")" \
		"https://proxy.golang.org/$(proxy_path "$path")/@v/$version.zip" "${files[@]}"
done <"$work/go-mods.sorted"

# npm: the dependency tree of ui/package.json (the bundle in internal/web/dist), and vite and rolldown
# alone: their runtime helpers are in the bundle. Optional dependencies are native build tools.
(cd ui && bun -e '
const fs = require("fs"), path = require("path")
const root = process.cwd()
const seen = new Map()
function resolve(from, name) {
  for (let dir = fs.realpathSync(from); ; dir = path.dirname(dir)) {
    const p = path.join(dir, "node_modules", name)
    if (fs.existsSync(path.join(p, "package.json"))) return fs.realpathSync(p)
    if (dir === path.dirname(dir)) return null
  }
}
function visit(from, name, deep) {
  const dir = resolve(from, name)
  if (!dir) throw new Error("cannot find " + name + " from " + from)
  if (seen.has(dir)) return
  const pkg = JSON.parse(fs.readFileSync(path.join(dir, "package.json"), "utf8"))
  seen.set(dir, pkg)
  if (deep) for (const d of Object.keys(pkg.dependencies ?? {})) visit(dir, d, true)
}
const app = JSON.parse(fs.readFileSync("package.json", "utf8"))
for (const d of Object.keys(app.dependencies ?? {})) visit(root, d, true)
for (const d of ["vite", "rolldown"]) visit(root, d, false)
const rows = [...seen].map(([dir, p]) => {
  const lic = typeof p.license === "string" ? p.license : (p.license?.type ?? "")
  return [p.name, p.version, lic, dir].join("\t")
}).sort()
console.log(rows.join("\n"))
') >"$work/npm"

while IFS=$'\t' read -r name version license dir; do
	files=()
	while IFS= read -r f; do files+=("$f"); done < <(license_files "$dir")
	if [ "${#files[@]}" = 0 ]; then
		# wouter (Unlicense) ships no license file: name the license of its package.json.
		[ -n "$license" ] || die "no license file and no license in package.json: $dir ($name $version)"
		files=("$work/package.json license")
		printf 'The package has no license file. Its package.json gives the license "%s".\n' "$license" >"${files[0]}"
	fi
	[ -n "$license" ] || license="$(spdx "${files[0]}")"
	entry "npm package" "$name" "$version" "$license" \
		"https://registry.npmjs.org/$name/-/${name##*/}-$version.tgz" "${files[@]}"
done <"$work/npm"

{
	cat <<'EOF'
Third-party software in Knoll
==============================

Knoll is licensed under the Apache License 2.0 (see LICENSE and NOTICE). The knoll and
knoll-desktop programs include the third-party software below: Go modules, and npm packages
in the web UI that the programs serve. Each entry gives the license, the source archive and
the license text.

Source code of the MPL-2.0 components
-------------------------------------

The Mozilla Public License 2.0 applies to the files of these components. Knoll uses them
without changes. Their source code is at these addresses:

EOF
	cat "$work/mpl"
	cat <<'EOF'

Programs in the packages
------------------------

The packages of Knoll also contain these programs and files of other projects. Knoll does not
change them.

- Windows setup (Knoll-<version>-windows-<arch>-setup.exe): the installer code of NSIS
  (https://nsis.sourceforge.io/License, zlib/libpng license, with the LZMA SDK, public domain), and
  MicrosoftEdgeWebview2Setup.exe, the Evergreen bootstrapper of the Microsoft Edge WebView2 Runtime
  (Microsoft software license terms, https://developer.microsoft.com/microsoft-edge/webview2/).
  The setup runs the bootstrapper only when the WebView2 Runtime is missing, and the bootstrapper
  downloads the runtime from Microsoft.
- AppImage (Knoll-<version>-linux-<arch>.AppImage): the AppImage runtime
  (https://github.com/AppImage/type2-runtime, MIT) and the GTK, WebKitGTK and other libraries of
  Ubuntu 22.04 that linuxdeploy (https://github.com/linuxdeploy/linuxdeploy, MIT) copies in. Most
  of these libraries use the LGPL. The AppImage lists them with their Ubuntu source packages and the
  written offer for their source code in usr/share/doc/knoll-sources.txt, and has their license
  files in usr/share/doc/<package>/copyright.

The den images and the server images on GHCR list their packages, the source of each, and the
written offer for the source code in /usr/share/doc/knoll-sources.txt.

Make this file again with scripts/third-party-licenses.sh.

EOF
	cat "$work/entries"
} >"$work/THIRD_PARTY_LICENSES"

# NOTICE: the notice of Knoll, then the NOTICE files of the components.
{
	cat <<'EOF'
Knoll
Copyright 2026 Mehmet Burak Dönmez

This product includes software developed by Mehmet Burak Dönmez
and the Knoll contributors (https://github.com/mburakdonmez/knoll).

If you redistribute Knoll or a work based on it, in source or binary form,
also commercially, keep this NOTICE file and the LICENSE file with it, as
section 4 of the Apache License, Version 2.0 requires.

Knoll includes third-party software. THIRD_PARTY_LICENSES has the license of
each component. The NOTICE files of these components follow.

EOF
	cat "$work/notices"
} | sed -e :a -e '/^\n*$/{$d;N;ba' -e '}' >"$work/NOTICE"

if [ "$check" = 1 ]; then
	diff -u "$OUT" "$work/THIRD_PARTY_LICENSES" >&2 || die "THIRD_PARTY_LICENSES is out of date: run scripts/third-party-licenses.sh"
	diff -u "$NOTICE_OUT" "$work/NOTICE" >&2 || die "NOTICE is out of date: run scripts/third-party-licenses.sh"
	echo "THIRD_PARTY_LICENSES and NOTICE are up to date"
else
	cp "$work/THIRD_PARTY_LICENSES" "$OUT"
	cp "$work/NOTICE" "$NOTICE_OUT"
	echo "wrote $OUT ($(grep -c '^Go module: \|^npm package: ' "$OUT") components) and $NOTICE_OUT"
fi

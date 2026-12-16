#!/usr/bin/env bash
# Makes a release mirror for UPDATETEST builds: den images, their manifest and SHA256SUMS signed
# with a test key. See docs/releasing.md, Test mirror.
set -euo pipefail

usage() {
	cat <<'EOF'
Usage: scripts/test-mirror.sh [options] <version> <mirror-dir>
       scripts/test-mirror.sh --serve <mirror-dir> [--port N]

Makes a release mirror for an UPDATETEST=1 build of <version>:
  <mirror-dir>/download/images-<imgver>/  the den images and their manifest
  <mirror-dir>/download/v<version>/       the --add files
  <mirror-dir>/latest/download/           the same files as download/v<version>/
Each folder has its own SHA256SUMS and SHA256SUMS.sig. A test key signs them.
The script refuses a key of internal/update/release_pub.key.

  --from DIR   copy the image files from DIR, do not build them
  --arch LIST  architectures, comma-separated (default: amd64)
  --key FILE   test key from "signtool keygen" (default: <mirror-dir>/test.key, made when missing)
  --add FILE   also put FILE in the release, e.g. a CLI archive of an UPDATETEST build (repeat it).
               latest/download/ needs one knoll_<version>_<os>_<arch> archive for app update tests.
  --old-layout put the images in download/v<version>/, as in the releases up to 0.2.7
  --dry-run    show the steps; build, copy and sign nothing
  --serve      serve download/ and latest/ of <mirror-dir> with bun (HTTP range requests work)
  --port N     port for --serve (default: 8765)
  -h, --help   show this help

Without --from, scripts/build-images.sh builds the images on KNOLL_LINUX_HOST
("local": the Docker engine of this machine). Then run the test build with the
KNOLL_UPDATE_BASE and KNOLL_UPDATE_TEST_PUBKEY values that the script prints.
EOF
}

die() {
	printf 'test-mirror.sh: %s\n' "$*" >&2
	exit 1
}

dry_run=0
serve=0
port=8765
from=""
arches="amd64"
key=""
old_layout=0
adds=()
args=()
while [ $# -gt 0 ]; do
	case "$1" in
	--from) from="${2:?--from needs a directory}"; shift ;;
	--arch) arches="${2:?--arch needs a list}"; shift ;;
	--key) key="${2:?--key needs a file}"; shift ;;
	--add) adds+=("${2:?--add needs a file}"); shift ;;
	--port) port="${2:?--port needs a number}"; shift ;;
	--dry-run) dry_run=1 ;;
	--old-layout) old_layout=1 ;;
	--serve) serve=1 ;;
	-h | --help) usage; exit 0 ;;
	-*) die "unknown option $1 (see --help)" ;;
	*) args+=("$1") ;;
	esac
	shift
done

if [ "$serve" = 1 ]; then
	[ ${#args[@]} = 1 ] || { usage >&2; exit 2; }
	[ -d "${args[0]}" ] || die "no directory ${args[0]}"
	command -v bun >/dev/null || die "bun is missing"
	printf 'Serving %s on http://127.0.0.1:%s (Ctrl-C stops)\n' "${args[0]}" "$port" >&2
	KNOLL_MIRROR="$(cd "${args[0]}" && pwd)" KNOLL_MIRROR_PORT="$port" exec bun -e '
		const root = process.env.KNOLL_MIRROR;
		Bun.serve({
			hostname: "127.0.0.1",
			port: Number(process.env.KNOLL_MIRROR_PORT),
			async fetch(req) {
				const path = decodeURIComponent(new URL(req.url).pathname);
				const ok = /^\/(download\/(v|images-)[^/]+|latest\/download)\/[^/]+$/.test(path) && !path.includes("..");
				const file = Bun.file(root + path);
				const found = ok && (await file.exists());
				console.log(req.method, path, req.headers.get("range") ?? "", found ? "sent" : "404");
				return found ? new Response(file) : new Response("not found\n", { status: 404 });
			},
		});'
fi

[ ${#args[@]} = 2 ] || { usage >&2; exit 2; }
version="${args[0]#v}"
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || die "version $version is not x.y.z or x.y.z-suffix"
mkdir -p "${args[1]}"
mirror="$(cd "${args[1]}" && pwd)"
rel="$mirror/download/v$version"
latest="$mirror/latest/download"
# lib.sh changes to the repository root: make the paths absolute first.
key="${key:-$mirror/test.key}"
[[ "$key" = /* ]] || key="$PWD/$key"
[ -z "$from" ] || from="$(cd "$from" && pwd)" || die "no directory $from"
add_files=()
for f in ${adds[@]+"${adds[@]}"}; do
	[ -s "$f" ] || die "no file $f"
	[[ "$f" = /* ]] || f="$PWD/$f"
	add_files+=("$f")
done

specs=()
IFS=, read -r -a arch_list <<<"$arches"
for a in "${arch_list[@]}"; do specs+=("desktop/$a" "shell/$a"); done

DIST="$rel"
export DIST
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "$0")/lib.sh"

image_list="$("$ROOT/scripts/build-images.sh" --list "${specs[@]}")" || die "cannot name the image files (go run ./images/build -version)"
read -r -a files <<<"$(tr '\n' ' ' <<<"$image_list")"
imgver="${files[${#files[@]}-1]#knoll-images-}"
imgver="${imgver%.json}"
img="$mirror/download/images-$imgver"
[ "$old_layout" = 1 ] && img="$rel"
mkdir -p "$img"
build_flags=()
if [ -n "$from" ]; then
	for f in "${files[@]:0:${#files[@]}-1}"; do
		[ -s "$from/$f" ] || die "$from has no $f"
		log "image: copy $f"
		[ "$dry_run" = 1 ] || cp -f "$from/$f" "$img/$f"
	done
	build_flags=(--no-build)
else
	[ -n "${KNOLL_LINUX_HOST:-}" ] || die "set KNOLL_LINUX_HOST (an ssh target, or local), or use --from"
	if [ "$KNOLL_LINUX_HOST" = local ]; then export KNOLL_LINUX_HOST=""; fi
fi
if [ "$dry_run" = 1 ]; then
	if [ -n "$from" ]; then
		log "dry run: build-images.sh --no-build writes the manifest of the copied files"
	else
		"$ROOT/scripts/build-images.sh" --dry-run "${specs[@]}"
	fi
	log "dry run: SHA256SUMS of ${files[*]} in $img, of ${add_files[*]-} in $rel, signed with $key"
	exit 0
fi
DIST="$img" "$ROOT/scripts/build-images.sh" ${build_flags[@]+"${build_flags[@]}"} "${specs[@]}"

signtool() { go run ./internal/update/signtool "$@"; }
if [ ! -s "$key" ]; then
	log "test key: new key in $key"
	(umask 077 && signtool keygen >"$key")
fi
pub="$(sed -n 2p "$key")"
[ -n "$pub" ] || pub="$(sed -n 1p "$key" | signtool public)"
! grep -qxF "$pub" "$ROOT/internal/update/release_pub.key" || die "$key is the release key: use a test key"

# sign_dir DIR FILE... writes DIR/SHA256SUMS of the files and signs it with the test key.
sign_dir() {
	local dir="$1"
	shift
	(cd "$dir" && shasum -a 256 "$@" >SHA256SUMS)
	sed -n 1p "$key" | signtool sign "$dir/SHA256SUMS" >"$dir/SHA256SUMS.sig"
}
app_files=()
for f in ${add_files[@]+"${add_files[@]}"}; do
	cp -f "$f" "$rel/"
	app_files+=("$(basename "$f")")
done
if [ "$old_layout" = 1 ]; then
	app_files=("${files[@]}" ${app_files[@]+"${app_files[@]}"})
else
	sign_dir "$img" "${files[@]}"
fi
if [ ${#app_files[@]} -gt 0 ]; then
	sign_dir "$rel" "${app_files[@]}"
	mkdir -p "$latest"
	for f in "${app_files[@]}" SHA256SUMS SHA256SUMS.sig; do
		ln -f "$rel/$f" "$latest/$f" 2>/dev/null || cp -f "$rel/$f" "$latest/$f"
	done
fi
log "mirror: images in $img, ${#app_files[@]} files in $rel and $latest, SHA256SUMS signed with the test key"
printf 'Serve it:  scripts/test-mirror.sh --serve %s --port %s\n' "$mirror" "$port"
printf 'Then run the UPDATETEST build with:\n'
printf '  KNOLL_UPDATE_BASE=http://127.0.0.1:%s\n  KNOLL_UPDATE_TEST_PUBKEY=%s\n' "$port" "$pub"

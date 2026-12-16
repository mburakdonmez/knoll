#!/usr/bin/env bash
# Runs package-linux.sh for HEAD in an Ubuntu 22.04 container: $DIST/knoll_<v>_amd64.deb and the AppImage.
# KNOLL_LINUX_HOST=<ssh target> uses the Docker engine of that host (KNOLL_LINUX_SSH, KNOLL_LINUX_DIR).
# shellcheck source-path=SCRIPTDIR source=lib.sh disable=SC2016 # on_host scripts expand on the build host
. "$(dirname "$0")/lib.sh"
require_ui

host="${KNOLL_LINUX_HOST:-}"
read -r -a ssh_cmd <<<"${KNOLL_LINUX_SSH:-ssh}"
dir="${KNOLL_LINUX_DIR:-knoll-release}" # relative to the home directory of the build host
go_version="$(go env GOVERSION)"
go_version="${go_version#go}"
image="knoll-release-builder:go$go_version"
# The label names the Dockerfile and the Go version of the image: a build only when one of them changed.
builder_key="$( (cat "$ROOT/scripts/linux-builder.Dockerfile"; echo "go$go_version") | shasum -a 256 | cut -d ' ' -f 1)"
job="$dir/${VERSION#v}"

# on_host SCRIPT [ARG...] runs SCRIPT with bash in the home directory of the build host.
on_host() {
	local script="cd && $1" q
	shift
	if [ -z "$host" ]; then
		(cd && bash -c "$script" _ "$@")
	else
		printf -v q '%q ' bash -c "$script" _ "$@"
		"${ssh_cmd[@]}" "$host" "$q"
	fi
}

log "sending the sources of $(git rev-parse --short HEAD) and the built UI to ${host:-this machine}:$job"
on_host 'set -e; rm -rf "$1"; mkdir -p "$1/src" "$1/out" "$2/cache"' "$job" "$dir" </dev/null
# Without docs/ (images) and ui/ (the built UI goes in internal/web/dist): 1.8 MB instead of 14 MB on a slow link.
git archive --format=tar HEAD -- . ':!docs' ':!ui' | gzip -6 | on_host 'tar -xz -C "$1/src"' "$job"
tar "${TAR_OPTS[@]}" -C "$ROOT" -c internal/web/dist | gzip -6 | on_host 'tar -xz -C "$1/src"' "$job"

# Empty Docker config: a failing credential helper of the host (docker-credential-desktop.exe over SSH) stops a build.
# A build asks the registry for ubuntu:22.04 even when it is cached, so it runs only when the label differs.
builder="$(on_host 'set -e; mkdir -p "$3/docker-config"; [ -f "$3/docker-config/config.json" ] || echo "{}" >"$3/docker-config/config.json"
	if [ "$4" != 1 ] && [ "$(docker image inspect -f "{{index .Config.Labels \"knoll.builder\"}}" "$1" 2>/dev/null)" = "$5" ]; then
		echo reuse
		exit
	fi
	DOCKER_CONFIG="$PWD/$3/docker-config" docker build -q -t "$1" --label "knoll.builder=$5" --build-arg GO_VERSION="$2" - >/dev/null
	echo build' "$image" "$go_version" "$dir" "${KNOLL_REBUILD_BUILDER:-0}" "$builder_key" <"$ROOT/scripts/linux-builder.Dockerfile")"
if [ "$builder" = reuse ]; then
	log "$image: built before from the same Dockerfile and Go version (KNOLL_REBUILD_BUILDER=1 builds it again)"
else
	log "built $image"
fi

log "running scripts/package-linux.sh in $image"
on_host 'set -e; cache="$(cd "$2/cache" && pwd)"; cd "$1"
	docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -e VERSION="$3" -e UPDATETEST="$5" -e DIST=/out \
		-e GOMODCACHE=/cache/gomod -e GOCACHE=/cache/gobuild \
		-v "$PWD/src:/src" -v "$PWD/out:/out" -v "$cache:/cache" -w /src "$4" scripts/package-linux.sh' \
	"$job" "$dir" "$VERSION" "$image" "$UPDATETEST" </dev/null

on_host 'tar -c -C "$1/out" .' "$job" </dev/null | tar -x -C "$DIST"
on_host 'rm -rf "$1"' "$job" </dev/null
log "built the Linux packages in $DIST"

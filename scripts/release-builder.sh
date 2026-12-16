#!/usr/bin/env bash
# Manages the arm64 build VM of the release: a Lima VM with native arm64 Docker on this Mac.
# scripts/build-images.sh builds the arm64 den images in it. See docs/releasing.md.
set -euo pipefail

usage() {
	cat <<'EOF'
Usage: scripts/release-builder.sh setup|start|stop|status|delete|env

The arm64 build VM is the Lima VM "knoll-release-builder" in ~/.lima (scripts/release-builder.yaml).
It has its own limactl in ~/.cache/knoll-release-builder. It never uses the Lima of the Knoll app.

  setup   download limactl, make the VM and start it (one time, about 5 minutes)
  start   start the VM and register QEMU for amd64 (for the smoke test of the amd64 images)
  stop    stop the VM: it keeps its disk
  status  show the state of the VM
  delete  stop and delete the VM (limactl stays in the cache)
  env     print KNOLL_ARM64_HOST and KNOLL_ARM64_SSH for scripts/build-images.sh
EOF
}

name="knoll-release-builder"
lima_version="2.2.1"
# SHA-256 from the SHA256SUMS of the Lima release, the same pin as internal/engine/versions.go.
lima_sha256="9e9eacce88f37e185c346bad73aa6136f738d8cdf8c3bb23cd42b071824bc66e"
lima_dir="${XDG_CACHE_HOME:-$HOME/.cache}/knoll-release-builder/lima-$lima_version"
limactl="$lima_dir/bin/limactl"
export LIMA_HOME="$HOME/.lima"
ssh_config="$LIMA_HOME/$name/ssh.config"
here="$(cd "$(dirname "$0")" && pwd)"

die() {
	printf 'release-builder.sh: %s\n' "$*" >&2
	exit 1
}
log() { printf '==> %s\n' "$*" >&2; }

[ "$(uname -s)/$(uname -m)" = Darwin/arm64 ] || die "the arm64 build VM needs a Mac with Apple silicon"

install_lima() {
	[ -x "$limactl" ] && return
	local tgz="$lima_dir.tar.gz" tmp="$lima_dir.tmp"
	log "download Lima $lima_version into $lima_dir"
	mkdir -p "$(dirname "$lima_dir")"
	curl -fsSL -o "$tgz" "https://github.com/lima-vm/lima/releases/download/v$lima_version/lima-$lima_version-Darwin-arm64.tar.gz"
	[ "$(shasum -a 256 "$tgz" | cut -d' ' -f1)" = "$lima_sha256" ] || { rm -f "$tgz"; die "the Lima download does not match its SHA-256"; }
	rm -rf "$tmp"
	mkdir -p "$tmp"
	tar -xzf "$tgz" -C "$tmp"
	rm -f "$tgz"
	rm -rf "$lima_dir"
	mv "$tmp" "$lima_dir"
}

# state prints Running, Stopped, or nothing when the VM does not exist.
state() {
	[ -x "$limactl" ] || return 0
	"$limactl" list --format '{{.Status}}' "$name" 2>/dev/null || true
}

vm() { ssh -F "$ssh_config" -o BatchMode=yes "lima-$name" "$@"; }

start() {
	case "$(state)" in
	"") die "no VM $name: run scripts/release-builder.sh setup" ;;
	Running) ;;
	*)
		log "start the VM $name"
		"$limactl" start --tty=false "$name" >&2
		;;
	esac
	# binfmt does not stay registered after a restart of the VM.
	if ! vm 'test -e /proc/sys/fs/binfmt_misc/qemu-x86_64'; then
		log "register QEMU for linux/amd64 in the VM"
		vm 'docker run --privileged --rm tonistiigi/binfmt --install amd64 >/dev/null'
	fi
}

case "${1:-}" in
setup)
	install_lima
	if [ -z "$(state)" ]; then
		log "make the VM $name ($here/release-builder.yaml)"
		"$limactl" create --tty=false --name "$name" "$here/release-builder.yaml" >&2
	fi
	start
	vm 'docker version --format "Docker {{.Server.Version}} {{.Server.Arch}}" && docker buildx version && zstd --version' >&2
	log "ready. build-images.sh finds the VM by itself. Environment for another shell:"
	"$0" env
	;;
start) start ;;
stop)
	[ "$(state)" = Running ] && "$limactl" stop "$name" >&2
	log "VM $name: $(state)"
	;;
status)
	s="$(state)"
	echo "${s:-missing}"
	;;
delete)
	[ -z "$(state)" ] || "$limactl" delete --force "$name" >&2
	log "VM $name deleted"
	;;
env)
	printf 'KNOLL_ARM64_HOST=lima-%s\nKNOLL_ARM64_SSH="ssh -F %s -o BatchMode=yes"\n' "$name" "$ssh_config"
	;;
-h | --help) usage ;;
*)
	usage >&2
	exit 2
	;;
esac

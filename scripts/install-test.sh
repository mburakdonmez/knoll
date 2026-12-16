#!/usr/bin/env bash
# Tests install.sh as a user runs it: piped to sh (cat install.sh | sh -s -- ...), as a user without
# admin rights. The workflows ci and release run it on Linux and macOS (docs/releasing.md).
set -euo pipefail

usage() {
	cat <<'EOF'
Usage: scripts/install-test.sh [--archives DIR | --no-github] [--want VERSION]

  --archives DIR  install from the knoll_<v>_<os>_<cpu>.tar.gz files in DIR, served on 127.0.0.1
                  with --base (the release workflow: the archives of the job cli). Default: the
                  newest release on GitHub, without a token.
  --no-github     skip the install from GitHub (a private repository has no anonymous download);
                  only the tampered archive and the no-admin checks run
  --want VERSION  knoll --version must print "knoll version v<VERSION>"

It checks that:
  - the piped install puts knoll in --bin-dir under a temporary HOME, and knoll --version runs
  - an archive whose SHA-256 does not match SHA256SUMS stops the install with "checksum mismatch",
    and installs nothing
  - the script never calls sudo (a fake sudo that fails is first on PATH and in KNOLL_SUDO), and
    writes nothing to /etc/knoll, /usr/local/bin/knoll, /usr/local/lib/knoll or the
    LaunchDaemons and PrivilegedHelperTools of macOS
Needs python3 (the HTTP server for the release files).
EOF
}

die() {
	printf 'install-test.sh: %s\n' "$*" >&2
	exit 1
}

archives=""
want=""
github=1
while [ $# -gt 0 ]; do
	case "$1" in
	--archives) [ $# -ge 2 ] || die "--archives needs a folder"; archives="$(cd "$2" && pwd)"; shift ;;
	--no-github) github=0 ;;
	--want) [ $# -ge 2 ] || die "--want needs a version"; want="${2#v}"; shift ;;
	-h | --help) usage; exit 0 ;;
	*) die "unknown option $1 (see --help)" ;;
	esac
	shift
done

cd "$(dirname "$0")/.."
script="$PWD/scripts/install.sh"
case "$(uname -s)" in
Darwin) os=darwin ;;
Linux) os=linux ;;
*) die "install.sh runs on macOS and Linux" ;;
esac
case "$(uname -m)" in
x86_64 | amd64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*) die "unsupported CPU $(uname -m)" ;;
esac

work="$(mktemp -d "${TMPDIR:-/tmp}/knoll-install-test.XXXXXX")"
server=""
cleanup() {
	if [ -n "$server" ]; then
		kill "$server" 2>/dev/null || true
		wait "$server" 2>/dev/null || true
	fi
	rm -rf "$work"
}
trap cleanup EXIT

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d ' ' -f 1; else shasum -a 256 "$1" | cut -d ' ' -f 1; fi
}

# The fake sudo logs and fails: the runners have a sudo without a password, which would hide a call.
mkdir -p "$work/fakebin" "$work/tmp"
printf '#!/bin/sh\necho "$*" >>"%s/sudo.log"\nexit 1\n' "$work" >"$work/fakebin/sudo"
chmod 755 "$work/fakebin/sudo"

system_paths=(/etc/knoll /usr/local/bin/knoll /usr/local/lib/knoll /etc/systemd/system/knoll-root.service
	/Library/LaunchDaemons/com.mburakdonmez.knoll.root.plist /Library/PrivilegedHelperTools/com.mburakdonmez.knoll.root)
snapshot() {
	local p
	for p in "${system_paths[@]}"; do
		if [ -e "$p" ] || [ -L "$p" ]; then ls -ld "$p"; else echo "$p: absent"; fi
	done
}
before="$(snapshot)"

# install HOME ARG... runs the piped install with HOME and the fake sudo. Output: $work/out.
install() {
	local home="$1"
	shift
	mkdir -p "$home"
	cat "$script" | env -u KNOLL_RELEASE_BASE -u KNOLL_RELEASE_TOKEN HOME="$home" TMPDIR="$work/tmp" \
		PATH="$work/fakebin:$PATH" KNOLL_SUDO="$work/fakebin/sudo" sh -s -- "$@" >"$work/out" 2>&1
}

# The release files on 127.0.0.1: latest/download/ with the archive of this machine (--archives), and
# download/v0.0.0-tampered/ with an archive that does not match its SHA256SUMS.
srv="$work/srv"
mkdir -p "$srv/latest/download" "$srv/download/v0.0.0-tampered"
tampered="$srv/download/v0.0.0-tampered/knoll_0.0.0-tampered_${os}_${arch}.tar.gz"
if [ -n "$archives" ]; then
	real="$(find "$archives" -maxdepth 1 -name "knoll_*_${os}_${arch}.tar.gz" | head -n 1)"
	[ -n "$real" ] || die "$archives has no knoll_*_${os}_${arch}.tar.gz"
	cp "$real" "$srv/latest/download/"
	(cd "$srv/latest/download" && printf '%s  %s\n' "$(sha256 "$(basename "$real")")" "$(basename "$real")" >SHA256SUMS)
	cp "$real" "$tampered"
else
	mkdir -p "$work/fake/knoll_0.0.0_${os}_${arch}"
	printf '#!/bin/sh\necho "knoll version v0.0.0"\n' >"$work/fake/knoll_0.0.0_${os}_${arch}/knoll"
	chmod 755 "$work/fake/knoll_0.0.0_${os}_${arch}/knoll"
	tar -C "$work/fake" -czf "$tampered" "knoll_0.0.0_${os}_${arch}"
fi
printf '%s  %s\n' "$(sha256 "$tampered")" "$(basename "$tampered")" >"$(dirname "$tampered")/SHA256SUMS"
printf 'tampered' >>"$tampered"

port="$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')"
python3 -m http.server "$port" --bind 127.0.0.1 --directory "$srv" >"$work/server.log" 2>&1 &
server="$!"
base="http://127.0.0.1:$port"
for _ in $(seq 50); do
	curl -fsS -o /dev/null "$base/download/v0.0.0-tampered/SHA256SUMS" 2>/dev/null && break
	sleep 0.2
done
curl -fsS -o /dev/null "$base/download/v0.0.0-tampered/SHA256SUMS" || die "the HTTP server does not answer: $(cat "$work/server.log")"

# 1. The piped install.
home="$work/home"
if [ -z "$archives" ] && [ "$github" = 0 ]; then
	echo "skip: the install from GitHub (--no-github)"
else
	args=(--bin-dir "$home/bin")
	from="the newest release on GitHub"
	if [ -n "$archives" ]; then
		args+=(--base "$base")
		from="$(basename "$real") on $base"
	fi
	start="$(date +%s)"
	install "$home" "${args[@]}" || die "the install of $from failed: $(cat "$work/out")"
	cat "$work/out"
	[ -x "$home/bin/knoll" ] || die "no $home/bin/knoll after the install"
	got="$("$home/bin/knoll" --version)"
	[ -z "$want" ] || [ "$got" = "knoll version v$want" ] || die "knoll --version prints $got, want knoll version v$want"
	grep -q "Root helper: not set up" "$work/out" || die "the install did not say that it left the root helper alone"
	echo "ok: the piped install of $from put $got in $home/bin in $(($(date +%s) - start)) s"
fi

# 2. A tampered archive.
home2="$work/home2"
if install "$home2" --bin-dir "$home2/bin" --base "$base" --version 0.0.0-tampered; then
	die "the install of a tampered archive passed: $(cat "$work/out")"
fi
grep -q "checksum mismatch for $(basename "$tampered")" "$work/out" || die "the tampered archive failed without a checksum message: $(cat "$work/out")"
[ ! -e "$home2/bin/knoll" ] || die "the tampered archive installed $home2/bin/knoll"
echo "ok: a tampered archive stops the install: $(grep 'checksum mismatch' "$work/out")"

# 3. No admin rights, no system path.
[ ! -s "$work/sudo.log" ] || die "install.sh called sudo: $(cat "$work/sudo.log")"
after="$(snapshot)"
[ "$before" = "$after" ] || die "install.sh changed a system path: before:
$before
after:
$after"
echo "ok: no sudo call, and no change in ${system_paths[*]}"

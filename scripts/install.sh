#!/bin/sh
# Installs the knoll CLI on macOS and Linux. Usage: sh install.sh [--help]
# Each release has this file as an asset:
#   curl -fsSL https://github.com/mburakdonmez/knoll/releases/latest/download/install.sh | sh
# A relay serves this file at <relay>/install.sh, and the release files of its
# version at <relay>/releases (see docs/relay.md#add-a-node).
set -eu

RELEASES="https://github.com/mburakdonmez/knoll/releases"
GITHUB_API="https://api.github.com/repos/mburakdonmez/knoll"

usage() {
	cat <<'EOF'
Install the knoll CLI (macOS, Linux).

Usage: install.sh [options]

  --version V        install version V (for example 0.3.0); default: the latest release, or the
                     newest pre-release when there is no release
  --from-file PATH   install from a local release archive (.tar.gz, .zip) or a knoll binary
  --checksums FILE   SHA256SUMS file to verify --from-file (default: SHA256SUMS next to it)
  --system           install to /usr/local/bin (uses sudo when needed), and set up the root helper
  --bin-dir DIR      install to DIR (default: ~/.local/bin)
  --force            replace a knoll that is a link (for example to a desktop app)
  --uninstall        remove the installed knoll (your data in ~/.knoll stays)
  --base URL         read the release files from URL, for example https://relay.example.org/releases
                     (same as KNOLL_RELEASE_BASE)

After the install:
  --relay URL        the relay for --pair
  --pair CODE        link this machine to the team of the pairing code (knoll link add)
  --service          run knoll serve at boot and login: a systemd user unit (Linux, with
                     lingering), a system unit as root, or a launchd agent (macOS)
  --root-helper      also set up the Knoll root helper: sudo asks for your password once, after
                     that Knoll never asks (see docs/security.md). Default: only with --system.
                     Without it, Knoll sets up the helper when a step needs root.
  --no-root-helper   do not set up the root helper, also with --system
  --skip-install     do not download: use the knoll that is installed (Homebrew, the app)
  --dry-run          show the steps, change nothing
  -h, --help         show this help

  Examples:
    curl -fsSL https://github.com/mburakdonmez/knoll/releases/latest/download/install.sh | sh
    curl -fsSL https://github.com/mburakdonmez/knoll/releases/latest/download/install.sh | sh -s -- --bin-dir ~/bin
    curl -fsSL https://relay.example.org/install.sh | sh -s -- \
      --base https://relay.example.org/releases --relay https://relay.example.org \
      --pair ABCD-EFGH --service

The script downloads from https://github.com/mburakdonmez/knoll/releases and needs no token.
When every release is a pre-release, it asks the GitHub API for the newest one.

Environment:
  KNOLL_RELEASE_BASE   base URL of a release mirror (same as --base). Files are read from
                        <base>/download/v<version>/ and <base>/latest/download/.
  KNOLL_RELEASE_TOKEN  optional GitHub token for the GitHub API (60 requests an hour for each IP
                        address without it). It is also sent to KNOLL_RELEASE_BASE.
EOF
}

say() { printf '%s\n' "$*"; }
die() {
	printf 'install.sh: %s\n' "$*" >&2
	exit 1
}

version=""
from_file=""
checksums=""
bin_dir=""
system=0
force=0
uninstall=0
relay=""
pair=""
service=0
skip_install=0
dry_run=0
root_helper=""
while [ $# -gt 0 ]; do
	case "$1" in
	--version) [ $# -ge 2 ] || die "--version needs a value"; version="${2#v}"; shift 2 ;;
	--version=*) version="${1#*=}"; version="${version#v}"; shift ;;
	--from-file) [ $# -ge 2 ] || die "--from-file needs a path"; from_file="$2"; shift 2 ;;
	--from-file=*) from_file="${1#*=}"; shift ;;
	--checksums) [ $# -ge 2 ] || die "--checksums needs a path"; checksums="$2"; shift 2 ;;
	--checksums=*) checksums="${1#*=}"; shift ;;
	--bin-dir) [ $# -ge 2 ] || die "--bin-dir needs a path"; bin_dir="$2"; shift 2 ;;
	--bin-dir=*) bin_dir="${1#*=}"; shift ;;
	--system) system=1; shift ;;
	--force) force=1; shift ;;
	--uninstall) uninstall=1; shift ;;
	--base) [ $# -ge 2 ] || die "--base needs a URL"; KNOLL_RELEASE_BASE="$2"; shift 2 ;;
	--base=*) KNOLL_RELEASE_BASE="${1#*=}"; shift ;;
	--relay) [ $# -ge 2 ] || die "--relay needs a URL"; relay="${2%/}"; shift 2 ;;
	--relay=*) relay="${1#*=}"; relay="${relay%/}"; shift ;;
	--pair) [ $# -ge 2 ] || die "--pair needs a code"; pair="$2"; shift 2 ;;
	--pair=*) pair="${1#*=}"; shift ;;
	--service) service=1; shift ;;
	--skip-install) skip_install=1; shift ;;
	--root-helper) root_helper=1; shift ;;
	--no-root-helper) root_helper=0; shift ;;
	--dry-run) dry_run=1; shift ;;
	-h | --help) usage; exit 0 ;;
	*) die "unknown option $1 (see --help)" ;;
	esac
done

# The root helper needs admin rights: only an install that uses them already (--system) sets it up by default.
[ -n "$root_helper" ] || root_helper="$system"
[ -z "$pair" ] || [ -n "$relay" ] || die "--pair needs --relay"
[ -z "$relay" ] || [ -n "$pair" ] || die "--relay needs --pair: copy both from the Add a node dialog of the relay"
case "$relay" in
"" | https://* | http://*) ;;
*) die "--relay must be a full URL, for example https://relay.example.org" ;;
esac

# run CMD... runs a command, or prints it with --dry-run.
run() {
	if [ "$dry_run" = 1 ]; then
		say "would run: $*"
	else
		"$@"
	fi
}

if [ -z "$bin_dir" ]; then
	if [ "$system" = 1 ]; then
		bin_dir=/usr/local/bin
	else
		[ -n "${HOME:-}" ] || die "HOME is not set: use --bin-dir"
		bin_dir="$HOME/.local/bin"
	fi
fi
target="$bin_dir/knoll"

# sudo is used only for a directory that this user cannot write, and for the root helper.
# KNOLL_SUDO replaces the sudo program (tests use a fake one).
SUDO_PROG="${KNOLL_SUDO:-sudo}"
SUDO=""
need_sudo() {
	probe="$bin_dir"
	while [ ! -d "$probe" ]; do probe=$(dirname "$probe"); done
	if [ ! -w "$probe" ]; then
		[ "$(id -u)" = 0 ] && return 0
		command -v "$SUDO_PROG" >/dev/null 2>&1 || die "$bin_dir is not writable and sudo is not available"
		SUDO="$SUDO_PROG"
	fi
}

# A link named knoll belongs to something else, for example the desktop app.
check_owner() {
	if [ -L "$target" ] && [ "$force" != 1 ]; then
		die "$target is a link to $(readlink "$target") (probably the Knoll desktop app). Use --force to replace it, or remove the app's link first."
	fi
}

if [ "$skip_install" = 1 ] && [ ! -e "$target" ]; then
	target=$(command -v knoll 2>/dev/null || true)
	[ -n "$target" ] || die "--skip-install: knoll is not installed (not in $bin_dir, not on PATH)"
fi

if [ "$uninstall" = 1 ]; then
	if [ ! -e "$target" ] && [ ! -L "$target" ]; then
		say "knoll is not installed in $bin_dir."
		exit 0
	fi
	check_owner
	need_sudo
	$SUDO rm -f "$target" "$bin_dir/.knoll.previous" # an update keeps the version that it replaced
	say "Removed $target. Your data in ~/.knoll is kept; delete that folder to remove it too."
	exit 0
fi

[ "$skip_install" = 1 ] || check_owner

case "$(uname -s)" in
Darwin) os=darwin ;;
Linux) os=linux ;;
*) die "unsupported OS $(uname -s): on Windows use install.ps1" ;;
esac
case "$(uname -m)" in
x86_64 | amd64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*) die "unsupported CPU $(uname -m): Knoll supports amd64 and arm64" ;;
esac

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | cut -d' ' -f1
	elif command -v openssl >/dev/null 2>&1; then
		openssl dgst -sha256 -r "$1" | cut -d' ' -f1
	else
		die "no sha256sum, shasum or openssl to verify the download"
	fi
}

# fetch URL DEST [ACCEPT] downloads URL. KNOLL_RELEASE_TOKEN goes only to the GitHub API and to
# KNOLL_RELEASE_BASE, never to the release downloads of github.com.
fetch() {
	set -- "$1" "$2" "${3:-*/*}"
	token=""
	case "$1" in "$GITHUB_API"/*) token="${KNOLL_RELEASE_TOKEN:-}" ;; esac
	if [ -n "${KNOLL_RELEASE_BASE:-}" ]; then
		case "$1" in "${KNOLL_RELEASE_BASE%/}"/*) token="${KNOLL_RELEASE_TOKEN:-}" ;; esac
	fi
	if command -v curl >/dev/null 2>&1; then
		# curl does not send the Authorization header on a redirect to another host.
		if [ -n "$token" ]; then
			curl -fsSL --proto '=https,http' -H "Accept: $3" -H "Authorization: Bearer $token" -o "$2" "$1" </dev/null
		else
			curl -fsSL --proto '=https,http' -H "Accept: $3" -o "$2" "$1" </dev/null
		fi
	elif command -v wget >/dev/null 2>&1; then
		if [ -n "$token" ]; then
			# wget sends the header to the redirect target too, and the GitHub file host refuses it.
			[ "$3" != application/octet-stream ] || die "curl is required to download a GitHub release with KNOLL_RELEASE_TOKEN"
			wget -q --header="Accept: $3" --header="Authorization: Bearer $token" -O "$2" "$1" </dev/null
		else
			wget -q --header="Accept: $3" -O "$2" "$1" </dev/null
		fi
	else
		die "curl or wget is required to download"
	fi
}

# plain_release sets $dir, the folder of the release files: <base>/download/v<version>/, else
# <base>/latest/download/. The base is KNOLL_RELEASE_BASE, else the releases of GitHub.
plain_release() {
	api=""
	base="${KNOLL_RELEASE_BASE:-$RELEASES}"
	base="${base%/}"
	if [ -n "$version" ]; then
		dir="$base/download/v$version"
		release="v$version"
		return
	fi
	dir="$base/latest/download"
	release="the latest release"
	[ -z "${KNOLL_RELEASE_BASE:-}" ] || return 0
	# GitHub's latest release skips pre-releases: with only pre-releases, take the newest one.
	if ! fetch "$dir/SHA256SUMS" "$work/SHA256SUMS" 2>/dev/null; then
		release=$(newest_tag)
		[ -n "$release" ] || die "there is no Knoll release yet"
		dir="$base/download/$release"
	fi
}

# api_release reads the release from the GitHub API into $work/release.json, with
# KNOLL_RELEASE_TOKEN (a private fork, or more API requests).
api_release() {
	api=1
	json="application/vnd.github+json"
	if [ -n "$version" ]; then
		release="v$version"
	else
		# The latest release that is not a pre-release, else the newest pre-release.
		release=""
		fetch "$GITHUB_API/releases/latest" "$work/latest.json" "$json" 2>/dev/null &&
			release=$(tag_names "$work/latest.json")
		[ -n "$release" ] || release=$(newest_tag)
		[ -n "$release" ] || die "there is no Knoll release yet"
	fi
	fetch "$GITHUB_API/releases/tags/$release" "$work/release.json" "$json" ||
		die "cannot read release $release from GitHub. Check the network, the version and KNOLL_RELEASE_TOKEN."
}

# get_file NAME DEST downloads the release file NAME.
get_file() {
	if [ -z "$api" ]; then
		[ -s "$2" ] && [ "$1" = SHA256SUMS ] && return 0
		fetch "$dir/$1" "$2" || die "cannot download $dir/$1: check the network and the version"
		return
	fi
	url=$(asset_url "$work/release.json" "$1")
	[ -n "$url" ] || die "$release has no file $1"
	fetch "$url" "$2" application/octet-stream || die "cannot download $1 of $release"
}

# asset_url RELEASE_JSON NAME prints the GitHub API URL of the release file NAME.
asset_url() {
	# shellcheck disable=SC2020 # each of , { } becomes a line break
	tr ',{}' '\n\n\n' <"$1" | sed 's/^[[:space:]]*//' | awk -v n="$2" '
		/^"url": *"https:\/\/api\.github\.com\/repos\/[^"]*\/releases\/assets\/[0-9]+"/ {
			u = $0; sub(/^"url": *"/, "", u); sub(/".*$/, "", u); next
		}
		/^"name": *"/ { v = $0; sub(/^"name": *"/, "", v); sub(/"[[:space:]]*$/, "", v); if (v == n && u != "") { print u; exit } }'
}

# newest_tag prints the tag of the newest v<version> release from the GitHub API, also a
# pre-release. The images-<imgver> releases have no CLI.
newest_tag() {
	fetch "$GITHUB_API/releases?per_page=30" "$work/releases.json" application/vnd.github+json ||
		die "cannot read the releases from GitHub. Check the network. GitHub allows 60 API requests an hour without a token: to raise the limit, set KNOLL_RELEASE_TOKEN to a GitHub token."
	tag_names "$work/releases.json"
}

# tag_names JSON prints the first v<version> tag_name in a GitHub API answer.
tag_names() {
	# shellcheck disable=SC2020 # each of , { } becomes a line break
	tr ',{}' '\n\n\n' <"$1" | sed -n 's/^[[:space:]]*"tag_name": *"\(v[0-9][^"]*\)".*/\1/p' | head -n 1
}

# expected_sum SUMS NAME prints the SHA-256 of NAME in a SHA256SUMS file.
expected_sum() {
	awk -v n="$2" '{ f = $2; sub(/^\*/, "", f); if (f == n) { print $1; exit } }' "$1"
}

verify() { # file sums name
	want=$(expected_sum "$2" "$3")
	[ -n "$want" ] || die "$3 is not listed in the checksums file"
	got=$(sha256 "$1")
	[ "$got" = "$want" ] || die "checksum mismatch for $3: expected $want, got $got"
	say "Checksum OK ($3)."
}

# install_binary downloads, checks and installs knoll to $target.
install_binary() {
	work=$(mktemp -d "${TMPDIR:-/tmp}/knoll-install.XXXXXX")
	trap 'rm -rf "$work"' EXIT INT TERM

	archive=""
	if [ -n "$from_file" ]; then
		[ -f "$from_file" ] || die "no file $from_file"
		name=$(basename "$from_file")
		[ -n "$checksums" ] || checksums="$(dirname "$from_file")/SHA256SUMS"
		if [ -f "$checksums" ] && [ -n "$(expected_sum "$checksums" "$name")" ]; then
			verify "$from_file" "$checksums" "$name"
		else
			say "Not verified: no checksum for $name (give --checksums SHA256SUMS to verify)."
		fi
		case "$name" in
		*.tar.gz | *.tgz | *.zip) archive="$from_file" ;;
		*) cp "$from_file" "$work/knoll" ;;
		esac
	else
		if [ -z "${KNOLL_RELEASE_BASE:-}" ] && [ -n "${KNOLL_RELEASE_TOKEN:-}" ]; then
			api_release
		else
			plain_release
		fi
		get_file SHA256SUMS "$work/SHA256SUMS"
		name=$(awk -v s="_${os}_${arch}.tar.gz" '{ f = $2; sub(/^\*/, "", f); if (substr(f, 1, 6) == "knoll_" && substr(f, length(f) - length(s) + 1) == s) { print f; exit } }' "$work/SHA256SUMS")
		[ -n "$name" ] || die "$release has no knoll archive for $os/$arch"
		say "Downloading $name..."
		get_file "$name" "$work/$name"
		verify "$work/$name" "$work/SHA256SUMS" "$name"
		archive="$work/$name"
	fi

	if [ -n "$archive" ]; then
		mkdir -p "$work/x"
		case "$archive" in
		*.zip)
			command -v unzip >/dev/null 2>&1 || die "unzip is required for $archive"
			unzip -q "$archive" -d "$work/x"
			;;
		*) tar -xzf "$archive" -C "$work/x" ;;
		esac
		found=$(find "$work/x" -type f -name knoll | head -n 1)
		[ -n "$found" ] || die "no knoll binary in $(basename "$archive")"
		mv "$found" "$work/knoll"
	fi
	chmod 755 "$work/knoll"

	new_version=$("$work/knoll" --version </dev/null 2>/dev/null || true)
	[ -n "$new_version" ] || die "the binary does not run on this machine ($os/$arch)"

	if [ -f "$target" ] && [ ! -L "$target" ] && [ "$(sha256 "$target")" = "$(sha256 "$work/knoll")" ]; then
		say "$new_version is already installed in $target."
	else
		need_sudo
		$SUDO mkdir -p "$bin_dir"
		$SUDO cp "$work/knoll" "$bin_dir/.knoll.new.$$"
		$SUDO chmod 755 "$bin_dir/.knoll.new.$$"
		$SUDO mv -f "$bin_dir/.knoll.new.$$" "$target"
		say "Installed $new_version to $target."
	fi

	case ":${PATH:-}:" in
	*":$bin_dir:"*) ;;
	*)
		say ""
		say "$bin_dir is not on your PATH. Add it:"
		case "$(basename "${SHELL:-sh}")" in
		zsh) say "  echo 'export PATH=\"$bin_dir:\$PATH\"' >> ~/.zshrc && exec zsh" ;;
		bash) say "  echo 'export PATH=\"$bin_dir:\$PATH\"' >> ~/.bashrc && exec bash" ;;
		fish) say "  fish_add_path $bin_dir" ;;
		*) say "  export PATH=\"$bin_dir:\$PATH\"   (add this line to your shell profile)" ;;
		esac
		;;
	esac
	other=$(command -v knoll 2>/dev/null || true)
	if [ -n "$other" ] && [ "$other" != "$target" ]; then
		say "Note: $other comes first on your PATH."
	fi
}

# pair_node links this machine to the team of the pairing code.
pair_node() {
	say "Linking this machine to $relay..."
	if [ "$dry_run" = 1 ]; then
		say "would run: $target link add --relay $relay --code <code>"
		return 0
	fi
	# </dev/null: with curl | sh, the rest of this script is on stdin.
	if out=$("$target" link add --relay "$relay" --code "$pair" </dev/null 2>&1); then
		say "$out"
		return 0
	fi
	if "$target" link ls --json </dev/null 2>/dev/null | tr -d ' ' | grep -F "\"relay_url\":\"$relay\"" >/dev/null 2>&1; then
		say "This machine already has a link to $relay. Kept it."
		return 0
	fi
	die "knoll link add failed: $out. A code works one time for 15 minutes: make a new code in the Add a node dialog."
}

# write_file PATH CONTENT writes a file, or prints it with --dry-run.
write_file() {
	if [ "$dry_run" = 1 ]; then
		say "would write $1:"
		printf '%s\n' "$2" | sed 's/^/    /'
		return 0
	fi
	mkdir -p "$(dirname "$1")"
	printf '%s\n' "$2" >"$1"
}

# unit_text BINARY user|system prints the systemd unit of knoll serve.
unit_text() {
	wanted=default.target
	[ "$2" = user ] || wanted=multi-user.target
	printf '%s\n' "[Unit]" "Description=Knoll (knoll serve)" "Wants=network-online.target" "After=network-online.target" "" \
		"[Service]" "ExecStart=\"$1\" serve" "Restart=always" "RestartSec=5" "Environment=\"HOME=$HOME\"" "Environment=\"PATH=${PATH:-/usr/local/bin:/usr/bin:/bin}\""
	[ -z "${KNOLL_HOME:-}" ] || printf '%s\n' "Environment=\"KNOLL_HOME=$KNOLL_HOME\""
	printf '%s\n' "" "[Install]" "WantedBy=$wanted"
}

service_linux() {
	if [ "$dry_run" != 1 ] && { ! command -v systemctl >/dev/null 2>&1 || [ ! -d /run/systemd/system ]; }; then
		die "--service needs systemd, and this machine does not run it. Start knoll serve yourself, for example in tmux."
	fi
	if [ "$(id -u)" = 0 ]; then
		write_file /etc/systemd/system/knoll.service "$(unit_text "$target" system)"
		run systemctl daemon-reload
		run systemctl enable knoll.service
		run systemctl restart knoll.service
		say "Service: knoll.service (system). Logs: journalctl -u knoll -f"
		return 0
	fi
	write_file "${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/knoll.service" "$(unit_text "$target" user)"
	user=$(id -un)
	if ! run loginctl enable-linger "$user" 2>/dev/null; then
		say "Note: loginctl enable-linger $user failed. knoll serve runs only while you are logged in. Ask an admin to run: sudo loginctl enable-linger $user"
	fi
	if [ "$dry_run" != 1 ] && ! systemctl --user show-environment >/dev/null 2>&1; then
		die "systemctl --user does not work in this session (no user manager). Log in again (not with su), then run: systemctl --user enable --now knoll.service"
	fi
	run systemctl --user daemon-reload
	run systemctl --user enable knoll.service
	run systemctl --user restart knoll.service
	say "Service: knoll.service (user). Logs: journalctl --user -u knoll -f"
}

LAUNCHD_LABEL=com.mburakdonmez.knoll.serve

# setup_root_helper installs the Knoll root helper for the user of this install: a root service with a
# closed list of operations. sudo asks for the password here once; Knoll never asks again.
setup_root_helper() {
	uid=$(id -u)
	name=$(id -un)
	if [ "$uid" = 0 ]; then
		uid="${SUDO_UID:-0}"
		name="${SUDO_USER:-root}"
	fi
	if [ "$uid" = 0 ]; then
		say "Root helper: not needed, knoll runs as root."
		return 0
	fi
	set -- "$target" root-helper install --user "$uid" --name "$name"
	[ "$system" != 1 ] || set -- "$@" --binary "$target"
	if [ "$(id -u)" != 0 ]; then
		if ! command -v "$SUDO_PROG" >/dev/null 2>&1; then
			say "Note: no sudo here. Run knoll root-helper setup as root once, so that Knoll can update itself and set up its engine."
			return 0
		fi
		say "Setting up the Knoll root helper: sudo asks for your password once."
		set -- "$SUDO_PROG" "$@"
	fi
	# sudo reads the password from the terminal, not from stdin.
	if ! run "$@" </dev/null; then
		say "Note: the root helper is not set up. Run knoll root-helper setup later."
	fi
}

service_darwin() {
	plist="$HOME/Library/LaunchAgents/$LAUNCHD_LABEL.plist"
	logs="$HOME/Library/Logs/Knoll"
	home_env=""
	[ -z "${KNOLL_HOME:-}" ] || home_env="<key>KNOLL_HOME</key><string>$KNOLL_HOME</string>"
	write_file "$plist" "<?xml version=\"1.0\" encoding=\"UTF-8\"?>
<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">
<plist version=\"1.0\">
<dict>
	<key>Label</key><string>$LAUNCHD_LABEL</string>
	<key>ProgramArguments</key>
	<array><string>$target</string><string>serve</string></array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key><string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>$home_env
	</dict>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>StandardOutPath</key><string>$logs/serve.log</string>
	<key>StandardErrorPath</key><string>$logs/serve.log</string>
</dict>
</plist>"
	run mkdir -p "$logs"
	uid=$(id -u)
	if [ "$dry_run" = 1 ]; then
		say "would run: launchctl bootout gui/$uid/$LAUNCHD_LABEL (when it is loaded)"
	else
		launchctl bootout "gui/$uid/$LAUNCHD_LABEL" 2>/dev/null || true
	fi
	run launchctl bootstrap "gui/$uid" "$plist"
	say "Service: launchd agent $LAUNCHD_LABEL. Logs: $logs/serve.log"
}

if [ "$skip_install" = 1 ]; then
	say "Using $target."
elif [ "$dry_run" = 1 ]; then
	if [ -n "$from_file" ]; then
		say "would install $from_file to $target"
	elif [ -n "${KNOLL_RELEASE_BASE:-}" ]; then
		say "would download knoll_<version>_${os}_${arch}.tar.gz from ${KNOLL_RELEASE_BASE%/}, check it with SHA256SUMS and install it to $target"
	else
		say "would download knoll_<version>_${os}_${arch}.tar.gz from $RELEASES, check it with SHA256SUMS and install it to $target"
	fi
else
	install_binary
fi
if [ "$root_helper" = 1 ]; then
	setup_root_helper
elif [ "$(id -u)" != 0 ]; then
	say "Root helper: not set up (no admin rights used). Knoll asks for it once when a step needs root, or run: knoll root-helper setup"
fi
[ -z "$pair" ] || pair_node
if [ "$service" = 1 ]; then
	case "$os" in
	linux) service_linux ;;
	darwin) service_darwin ;;
	esac
fi
if [ "$dry_run" = 1 ]; then
	say "Dry run: nothing changed."
elif [ -n "$pair" ] && [ "$service" = 1 ]; then
	say "Done. The node connects to $relay in a few seconds."
elif [ -n "$pair" ]; then
	say "Next: run knoll serve to connect this machine to $relay."
elif [ "$service" != 1 ]; then
	say "Next: knoll login --relay <relay URL>, or knoll serve to run dens on this machine."
fi

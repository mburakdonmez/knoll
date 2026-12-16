#!/usr/bin/env bash
# Manages the ed25519 key that signs SHA256SUMS of a release. The private key lives in the
# macOS Keychain, or in the file KNOLL_RELEASE_KEY_FILE on a GitHub runner; the public key is
# internal/update/release_pub.key. See docs/releasing.md.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
ITEM="Knoll release signing key"
NEXT_ITEM="Knoll release signing key (next)"
ACCOUNT="knoll-release"
PUB="${KNOLL_RELEASE_KEY_PUB:-$ROOT/internal/update/release_pub.key}"
KEY_FILE="${KNOLL_RELEASE_KEY_FILE:-}"
key_where="the Keychain item \"$ITEM\""
[ -z "$KEY_FILE" ] || key_where="KNOLL_RELEASE_KEY_FILE"

usage() {
	cat <<'EOF'
Usage: scripts/release-key.sh <command>

  init        make the signing key when the Keychain has none, and write its public key to
              internal/update/release_pub.key
  check       make sure the Keychain key is one of the keys in release_pub.key
  public      show the public key and its fingerprint
  sign FILE   write FILE.sig: the base64 ed25519 signature of FILE
  verify FILE check FILE.sig with the keys in release_pub.key
  rotate      make a next key, keep it in the Keychain as "Knoll release signing key (next)" and
              add its public key to release_pub.key (both keys are trusted)
  promote     make the next key the signing key and remove the old public key from release_pub.key

Environment:
  KNOLL_RELEASE_KEY_FILE  a file with the private key (the base64 ed25519 seed) instead of the
                           Keychain item: the release workflow. Only check, public, sign and verify.
  KNOLL_RELEASE_KEY_PUB   the public keys instead of internal/update/release_pub.key: tests and
                           dry runs with a throwaway key. Only check, public, sign and verify.
EOF
}

die() {
	printf 'release-key.sh: %s\n' "$*" >&2
	exit 1
}

signtool() { (cd "$ROOT" && go run ./internal/update/signtool "$@"); }

# secret ITEM prints the private key of a Keychain item, or of KNOLL_RELEASE_KEY_FILE.
secret() {
	if [ -n "$KEY_FILE" ]; then
		[ "$1" = "$ITEM" ] && [ -s "$KEY_FILE" ] && cat "$KEY_FILE"
		return
	fi
	security find-generic-password -s "$1" -a "$ACCOUNT" -w 2>/dev/null
}

# store ITEM KEY saves a private key. "security -i" reads the command on stdin, so the key is
# never an argument that other processes can see.
store() {
	printf 'add-generic-password -U -s "%s" -a "%s" -l "%s" -T /usr/bin/security -w "%s"\n' "$1" "$ACCOUNT" "$1" "$2" |
		security -i >/dev/null
	[ "$(secret "$1")" = "$2" ] || die "the Keychain did not keep $1"
}

remove_item() { security delete-generic-password -s "$1" -a "$ACCOUNT" >/dev/null 2>&1 || true; }

public_of() { secret "$1" | signtool public; }

write_keys() {
	{
		echo "# Public keys that sign SHA256SUMS of Knoll releases (scripts/release-key.sh)."
		echo "# One base64 ed25519 key per line. The updater trusts every key in this file."
		printf '%s\n' "$@"
	} >"$PUB"
}

keys_in_file() { grep -v '^#' "$PUB" | sed '/^[[:space:]]*$/d'; }

[ $# -ge 1 ] || { usage >&2; exit 2; }
cmd="$1"
shift
case "$cmd" in
check | public | sign | verify | -h | --help) ;;
*)
	if [ -n "$KEY_FILE" ] || [ -n "${KNOLL_RELEASE_KEY_PUB:-}" ]; then
		die "$cmd needs the Keychain key and internal/update/release_pub.key: unset KNOLL_RELEASE_KEY_FILE and KNOLL_RELEASE_KEY_PUB"
	fi
	;;
esac
[ -n "$KEY_FILE" ] || command -v security >/dev/null || die "the macOS security tool is missing: run this on the release Mac, or set KNOLL_RELEASE_KEY_FILE"
case "$cmd" in
init)
	if secret "$ITEM" >/dev/null; then
		echo "The Keychain has \"$ITEM\" already."
	else
		keys="$(signtool keygen)"
		store "$ITEM" "$(sed -n 1p <<<"$keys")"
		echo "Made \"$ITEM\" in the Keychain."
	fi
	pub="$(public_of "$ITEM")"
	if [ -f "$PUB" ] && keys_in_file | grep -qxF "$pub"; then
		echo "$PUB has the key."
	else
		write_keys "$pub"
		echo "Wrote $PUB."
	fi
	signtool fingerprint "$PUB"
	;;
check)
	secret "$ITEM" >/dev/null || die "no key in $key_where: run scripts/release-key.sh init, or set KNOLL_RELEASE_KEY_FILE to a file with the key"
	pub="$(public_of "$ITEM")"
	keys_in_file | grep -qxF "$pub" || die "the key in $key_where is not in $PUB"
	echo "signing key OK: $(printf '%s\n' "$pub" | signtool fingerprint /dev/stdin)"
	;;
public)
	pub="$(public_of "$ITEM")" || die "no key in $key_where"
	echo "$pub"
	printf '%s\n' "$pub" | signtool fingerprint /dev/stdin
	;;
sign)
	[ $# -eq 1 ] && [ -f "$1" ] || die "sign needs a file"
	sig="$(secret "$ITEM" | signtool sign "$1")" || die "cannot sign $1 (no key in $key_where?)"
	printf '%s\n' "$sig" >"$1.sig"
	signtool verify "$PUB" "$1" "$1.sig" >/dev/null || die "$1.sig does not verify with $PUB"
	echo "signed $1"
	;;
verify)
	[ $# -eq 1 ] || die "verify needs a file"
	signtool verify "$PUB" "$1" "$1.sig"
	;;
rotate)
	secret "$NEXT_ITEM" >/dev/null && die "\"$NEXT_ITEM\" exists: promote it first"
	keys="$(signtool keygen)"
	store "$NEXT_ITEM" "$(sed -n 1p <<<"$keys")"
	write_keys "$(keys_in_file)" "$(sed -n 2p <<<"$keys")"
	echo "Made \"$NEXT_ITEM\" and added its public key to $PUB. Release, then run: scripts/release-key.sh promote"
	;;
promote)
	next="$(secret "$NEXT_ITEM")" || die "there is no \"$NEXT_ITEM\": run rotate first"
	old_pub="$(public_of "$ITEM")"
	store "$ITEM" "$next"
	remove_item "$NEXT_ITEM"
	write_keys "$(keys_in_file | grep -vxF "$old_pub")"
	echo "The next key signs from now on. Removed the old public key from $PUB."
	;;
-h | --help) usage ;;
*) usage >&2; exit 2 ;;
esac

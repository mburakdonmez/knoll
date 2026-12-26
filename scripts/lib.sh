# shellcheck shell=bash disable=SC2034
# Shared settings of the release scripts. Source it: . "$(dirname "$0")/lib.sh"
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# VERSION: $VERSION, else the git description (v1.2.3, v1.2.3-4-gabc, abc-dirty), else dev.
# Only v<version> tags count: an images-<imgver> tag names no Knoll version.
VERSION="${VERSION:-$(git describe --tags --match 'v[0-9]*' --always --dirty 2>/dev/null || echo dev)}"
export VERSION

# SHORT_VERSION: x.y.z for bundle metadata; 0.0.0 when VERSION is not a release tag.
SHORT_VERSION="$(printf '%s' "${VERSION#v}" | sed -nE 's/^([0-9]+\.[0-9]+\.[0-9]+).*/\1/p')"
SHORT_VERSION="${SHORT_VERSION:-0.0.0}"
export SHORT_VERSION

DIST="${DIST:-$ROOT/dist}"
mkdir -p "$DIST"
DIST="$(cd "$DIST" && pwd)"
export DIST

# The release mark lets the updater read the version of a new binary without a start (internal/buildinfo).
LDFLAGS="-s -w -X github.com/mburakdonmez/knoll/internal/buildinfo.Version=$VERSION -X github.com/mburakdonmez/knoll/internal/buildinfo.releaseMark=knoll-release-version:$VERSION;"

# UPDATETEST=1: test builds that trust the key in KNOLL_UPDATE_TEST_PUBKEY (docs/updates.md). release.sh refuses it.
CLI_TAGS=""
DESKTOP_TAGS="desktop,production"
if [ "${UPDATETEST:-0}" = 1 ]; then
	CLI_TAGS="updatetest"
	DESKTOP_TAGS="$DESKTOP_TAGS,updatetest"
fi
export UPDATETEST="${UPDATETEST:-0}"

# Archives without macOS metadata and owned by root, so they unpack cleanly on every OS.
if tar --version 2>/dev/null | grep -q bsdtar; then
	TAR_OPTS=(--uid 0 --gid 0 --uname root --gname root --no-mac-metadata --no-xattrs)
else
	TAR_OPTS=(--owner=0 --group=0 --numeric-owner)
fi
export COPYFILE_DISABLE=1

# The server embeds the built UI; a binary without it, or with only part of it, serves an empty page.
require_ui() {
	local dist="$ROOT/internal/web/dist" a missing=""
	if [ ! -f "$dist/index.html" ]; then
		echo "internal/web/dist/index.html is missing: run 'make ui' first" >&2
		exit 1
	fi
	while read -r a; do
		[ -f "$dist$a" ] || missing="$missing $a"
	done < <(grep -oE '/assets/[^"]+' "$dist/index.html" | sort -u)
	if [ -n "$missing" ]; then
		echo "the UI build is incomplete, missing:$missing. Run: rm $dist/index.html && make ui" >&2
		exit 1
	fi
}

# The time of each line shows where a release spends its time, also in the step logs.
log() { printf '==> %s %s\n' "$(date +%H:%M:%S)" "$*" >&2; }

# remote_ref REF prints the object of the ref REF on origin. A ref counts only with its exact name.
remote_ref() { git ls-remote origin "$1" | awk -v ref="$1" '$2 == ref { print $1 }'; }

# remote_tag_commit TAG prints the commit of the tag TAG on origin, nothing when origin has no such tag.
remote_tag_commit() {
	local c
	c="$(remote_ref "refs/tags/$1^{}")" || return 1
	[ -n "$c" ] || c="$(remote_ref "refs/tags/$1")" || return 1
	printf '%s' "$c"
}

# push_tag TAG pushes the local tag TAG to KNOLL_TAG_URL (the workflow: SSH with the tag deploy key), else to origin.
push_tag() { git push -q "${KNOLL_TAG_URL:-origin}" "refs/tags/$1"; }

# release_identity [TAG] sets release_name and release_email from the tagger of prev_tag, the last release tag. TAG, the
# tag of the release that is made now, does not count. A tag with a slash is not a release tag.
# Never take the author of a commit: the last commit can be from Dependabot (issue #86).
# Without an email, it sets identity_error and returns 1.
release_identity() {
	prev_tag="$(git describe --tags --abbrev=0 --match 'v[0-9]*.[0-9]*.[0-9]*' --exclude '*/*' --exclude "${1:-*/*}" HEAD 2>/dev/null || true)"
	release_name="" release_email="${KNOLL_RELEASE_EMAIL:-}" identity_error=""
	if [ -n "$prev_tag" ]; then
		release_name="$(git for-each-ref --format='%(taggername)' "refs/tags/$prev_tag")"
		[ -n "$release_email" ] || release_email="$(git for-each-ref --format='%(taggeremail:trim)' "refs/tags/$prev_tag")"
	fi
	[ -n "$release_name" ] || release_name="$release_email"
	[ -z "$release_email" ] || return 0
	if [ -n "$prev_tag" ]; then
		identity_error="the last release tag $prev_tag has no tagger, so the release has no identity. Set"
	else
		identity_error="HEAD has no earlier release tag v*, so the release has no identity. When origin has release tags, run: git fetch --tags origin. Else set"
	fi
	identity_error="$identity_error KNOLL_RELEASE_EMAIL to the email for the tags and the tap commit"
	return 1
}

# as_release CMD... runs git with the release identity. The variables win over the git settings of this machine.
as_release() {
	GIT_AUTHOR_NAME="$release_name" GIT_AUTHOR_EMAIL="$release_email" \
		GIT_COMMITTER_NAME="$release_name" GIT_COMMITTER_EMAIL="$release_email" "$@"
}

# published_why REPO TAG prints why the scripts keep the files of the published release TAG, with the setting of
# GET /repos/REPO/immutable-releases (404: off; it needs admin read, which the job token lacks).
published_why() {
	local out
	if [ "$(gh release view "$2" -R "$1" --json isImmutable --jq .isImmutable 2>/dev/null)" = true ]; then
		echo "$2 is an immutable release, so GitHub refuses any change to its files"
		return
	fi
	if out="$(gh api "repos/$1/immutable-releases" --jq .enabled 2>&1)"; then
		if [ "$out" = true ]; then
			out="immutable releases are on for $1, but $2 is not an immutable release (it was published before)"
		else
			out="immutable releases are off for $1"
		fi
	elif grep -q 'HTTP 404' <<<"$out"; then
		out="immutable releases are off for $1"
	else
		out="the immutable releases setting of $1 is unknown ($(head -n 1 <<<"$out"))"
	fi
	echo "$out, and users and the in-app updater can have the files of $2 already"
}

# Parallel steps: step_start NAME LOG CMD... runs CMD in the background with its output in LOG.
# steps_wait waits for all of them. When one fails, it stops the others, shows the end of the
# log of the failed step and returns 1. bash 3.2 has no "wait -n", so it polls.
step_names=()
step_pids=()
step_logs=()
step_starts=()
step_start() {
	local name="$1" logf="$2"
	shift 2
	mkdir -p "$(dirname "$logf")"
	log "$name: started (log: $logf)"
	("$@") </dev/null >"$logf" 2>&1 &
	step_names+=("$name")
	step_pids+=("$!")
	step_logs+=("$logf")
	step_starts+=("$(date +%s)")
}

# kill_tree PID stops PID and every process under it, the deepest first.
kill_tree() {
	local child
	for child in $(pgrep -P "$1" 2>/dev/null); do kill_tree "$child"; done
	kill "$1" 2>/dev/null || true
}

steps_wait() {
	local i left status=0 failed=""
	while :; do
		left=0
		for i in "${!step_pids[@]}"; do
			[ -n "${step_pids[$i]}" ] || continue
			if kill -0 "${step_pids[$i]}" 2>/dev/null; then
				left=$((left + 1))
				continue
			fi
			status=0
			wait "${step_pids[$i]}" || status=$?
			step_pids[i]=""
			if [ "$status" = 0 ]; then
				log "${step_names[$i]}: done in $(($(date +%s) - step_starts[i])) s"
			else
				failed="$i"
				break 2
			fi
		done
		[ "$left" = 0 ] && break
		sleep 2
	done
	if [ -n "$failed" ]; then
		for i in "${!step_pids[@]}"; do
			[ -n "${step_pids[$i]}" ] || continue
			log "${step_names[$i]}: stopped"
			kill_tree "${step_pids[$i]}"
			wait "${step_pids[$i]}" 2>/dev/null || true
		done
		log "${step_names[$failed]}: FAILED (exit $status) after $(($(date +%s) - step_starts[failed])) s. End of ${step_logs[$failed]}:"
		tail -n 40 "${step_logs[$failed]}" | sed 's/^/    /' >&2
	fi
	step_names=()
	step_pids=()
	step_logs=()
	step_starts=()
	[ -z "$failed" ]
}

# dist_readme FILE writes the README.md of a release archive: the parts of README.md between
# "<!-- dist-readme:start -->" and "<!-- dist-readme:end -->", with repository links made absolute.
dist_readme() {
	local body
	body="$(awk '/<!-- dist-readme:end -->/ { on = 0 } on { print } /<!-- dist-readme:start -->/ { on = 1 }' "$ROOT/README.md")"
	if [ -z "$body" ]; then
		echo "README.md has no <!-- dist-readme:start --> ... <!-- dist-readme:end --> part" >&2
		exit 1
	fi
	{
		printf '# Knoll %s\n\n' "$VERSION"
		printf '%s\n' "$body" | sed -E -e 's#\]\((docs/[^)]*|LICENSE|NOTICE)\)#](https://github.com/mburakdonmez/knoll/blob/main/\1)#g' \
			-e 's/^### [0-9]+\. /## /'
		printf '\nDocumentation: https://github.com/mburakdonmez/knoll/tree/main/docs\n'
	} >"$1"
}

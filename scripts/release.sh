#!/usr/bin/env bash
# Builds a Knoll release on this Mac, publishes it on GitHub and updates the Homebrew tap. See docs/releasing.md.
set -euo pipefail

usage() {
	cat <<'EOF'
Usage: scripts/release.sh [options] <version>

Builds every release asset into dist/<version>/, then tags v<version> on HEAD, uploads the
assets to the GitHub release and updates the Homebrew tap. Run it again to continue after
a failure: it keeps the assets that are complete.

The den images are in their own release images-<imgver>, one for each images version.
When it is complete on GitHub, the script uses it and builds no image. Else it builds the
images into dist/images-<imgver>/ and publishes that release before the app release.
The checks and the builds run at the same time, each with a log in dist/<version>/.logs/.
While they run, each complete asset goes to a draft of the GitHub release, up to
KNOLL_UPLOAD_JOBS files at the same time. The release is published only after every step passed.

  --dry-run         show the steps, the images decision and the checks that stop a release;
                    build and change nothing
  --skip-upload     build and check the assets only: no tag, no GitHub release, no tap update.
                    It also runs on a branch or with changes in the working tree.
  --skip-tap        do not update the Homebrew tap
  --clean           delete dist/<version>/ first and build every asset again
  --rebuild-images  build the den images again and upload them to images-<imgver>; it stops
                    when images-<imgver> is published, because a published release cannot change
  --rebuild-builder build the image of the Linux build container again (KNOLL_REBUILD_BUILDER=1);
                    else it builds only when linux-builder.Dockerfile or the Go version changed
  --preflight       run the checks that stop a release and print the decisions as key=value lines
                    (version, imgver, images: build or reuse, release: none, draft or skip), then stop.
                    No build tool, no signing key, no GHCR login. The release workflow runs it first.
  -h, --help        show this help

Environment:
  KNOLL_GH_USER     gh account for GitHub (default: mburakdonmez)
  KNOLL_LINUX_HOST  ssh target with Docker and buildx for the Linux packages and the den images
                     (required, for example build@linux-builder.example.org; "local" uses the Docker engine of this machine)
  KNOLL_LINUX_SSH   ssh command for that host (default: ssh -o BatchMode=yes)
  KNOLL_LINUX_DIR   work directory on that host, relative to its home (default: knoll-dev/release)
  KNOLL_ARM64_HOST  ssh target with Docker and buildx for the arm64 images (default: the arm64
                     build VM of scripts/release-builder.sh, else KNOLL_LINUX_HOST with QEMU)
  KNOLL_ARM64_SSH   ssh command for that host
  KNOLL_TAP_PUBLIC  1: plain release URLs in the tap (generate.sh --public), 0: GitHub API URLs with
                     a token. Default: 1 when the GitHub repository is public, else 0
  KNOLL_RELEASE_EMAIL  the release email (default: the email of the tagger of the last release tag).
                     The tags, the tap commit and the commits since that tag have this email. A merge
                     on GitHub has the committer noreply@github.com, and its author is this email or
                     Dependabot. Only the last release tag counts: when it has no tagger or a wrong
                     one, or when there is no release tag, the variable is necessary.
  KNOLL_UPLOAD_JOBS files that upload at the same time (default: 4; 1 sends one file at a time)
  KNOLL_TAP_URL     the URL that clones and pushes the tap (default: https://github.com/<tap>.git
                     with the gh token; the release workflow uses SSH with a deploy key)
  KNOLL_TAG_URL     the URL that pushes the tags v<version> and images-<imgver> (default: origin;
                     the release workflow uses SSH with the tag deploy key)
  KNOLL_RELEASE_KEY_FILE, KNOLL_RELEASE_KEY_PUB: see scripts/release-key.sh. A release that
                     publishes refuses KNOLL_RELEASE_KEY_PUB.
  GH_TOKEN           on a GitHub runner (GITHUB_ACTIONS=true): the token for gh, instead of
                     gh auth token --user KNOLL_GH_USER

Every asset that is in dist/<version>/ already is not built again: the release workflow puts the
assets of its build jobs there, and this script checks, signs and publishes them.
EOF
}

die() {
	printf 'release.sh: %s\n' "$*" >&2
	exit 1
}

dry_run=0
skip_upload=0
skip_tap=0
clean=0
rebuild_images=0
preflight=0
version=""
while [ $# -gt 0 ]; do
	case "$1" in
	--dry-run) dry_run=1 ;;
	--skip-upload) skip_upload=1 ;;
	--skip-tap) skip_tap=1 ;;
	--clean) clean=1 ;;
	--rebuild-images) rebuild_images=1 ;;
	--rebuild-builder) export KNOLL_REBUILD_BUILDER=1 ;;
	--preflight) preflight=1 ;;
	-h | --help) usage; exit 0 ;;
	-*) die "unknown option $1 (see --help)" ;;
	*) [ -z "$version" ] || die "one version only"; version="${1#v}" ;;
	esac
	shift
done
[ -n "$version" ] || { usage >&2; exit 2; }
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || die "version $version is not x.y.z or x.y.z-suffix"
[ "${UPDATETEST:-0}" = 0 ] || die "UPDATETEST is for test builds only: unset it"
release_start="$(date +%s)"
upload_jobs="${KNOLL_UPLOAD_JOBS:-4}"
[[ "$upload_jobs" =~ ^[1-9][0-9]*$ ]] || die "KNOLL_UPLOAD_JOBS is $upload_jobs, not a number from 1"

tag="v$version"
VERSION="$tag"
DIST="$(cd "$(dirname "$0")/.." && pwd)/dist/$version"
export VERSION DIST
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "$0")/lib.sh"

REPO="mburakdonmez/knoll"
TAP_REPO="mburakdonmez/homebrew-knoll"
gh_user="${KNOLL_GH_USER:-mburakdonmez}"
linux_host="${KNOLL_LINUX_HOST:-}"
[ -n "$linux_host" ] || die "set KNOLL_LINUX_HOST to an ssh target with Docker and buildx (for example build@linux-builder.example.org), or to local"
[ "$linux_host" = local ] && linux_host=""
export KNOLL_LINUX_HOST="$linux_host"
# Keepalives: a long silent step (docker build) must not lose the session to an idle NAT
# mapping or a Tailscale path change ("Operation timed out" seen on 0.2.23 and 0.2.24).
export KNOLL_LINUX_SSH="${KNOLL_LINUX_SSH:-ssh -o BatchMode=yes -o ServerAliveInterval=15 -o ServerAliveCountMax=8 -o TCPKeepAlive=yes}"
export KNOLL_LINUX_DIR="${KNOLL_LINUX_DIR:-knoll-dev/release}"

v="$version"
cli_assets=(
	"knoll_${v}_darwin_amd64.tar.gz" "knoll_${v}_darwin_arm64.tar.gz"
	"knoll_${v}_linux_amd64.tar.gz" "knoll_${v}_linux_arm64.tar.gz"
	"knoll_${v}_windows_amd64.zip" "knoll_${v}_windows_arm64.zip"
)
macos_assets=("Knoll-$v-macos-universal.dmg" "Knoll-$v-macos-universal.zip")
windows_assets=("Knoll-$v-windows-amd64-setup.exe" "Knoll-$v-windows-amd64.zip")
linux_assets=("knoll_${v}_amd64.deb" "Knoll-$v-linux-x86_64.AppImage")
built_assets=("${cli_assets[@]}" "${macos_assets[@]}" "${windows_assets[@]}" "${linux_assets[@]}")
# The installer scripts are release files too, so that
# https://github.com/<repo>/releases/latest/download/install.sh works. SHA256SUMS lists them.
script_assets=(install.sh install.ps1)
assets=("${built_assets[@]}" "${script_assets[@]}")

# run CMD... runs a command, or prints it with --dry-run.
run() {
	if [ "$dry_run" = 1 ]; then
		printf 'dry run: %s\n' "$*" >&2
	else
		"$@"
	fi
}

# missing FILE... succeeds when one of the assets is not in $DIST yet.
missing() {
	local f
	for f in "$@"; do [ -s "$DIST/$f" ] || return 0; done
	return 1
}

# build NAME SCRIPT ASSET... builds one group of assets in a scratch directory, then moves them
# into $DIST. An interrupted build leaves no partial asset behind.
build() {
	local name="$1" script="$2" scratch f
	shift 2
	if ! missing "$@"; then
		log "$name: built before"
		return
	fi
	log "$name"
	[ "$dry_run" = 1 ] && { run "$script"; return; }
	scratch="$DIST/.build/$name"
	rm -rf "$scratch"
	mkdir -p "$scratch"
	DIST="$scratch" "$script"
	for f in "$@"; do
		[ -s "$scratch/$f" ] || die "$script did not make $f"
		mv -f "$scratch/$f" "$DIST/$f"
	done
	rm -rf "$scratch"
}

# need MESSAGE stops the release. A dry run only shows MESSAGE, so it can run on any branch.
need() {
	[ "$dry_run" = 1 ] || die "$1"
	log "dry run: a release stops here: $1"
}

# need_publish MESSAGE stops a release that publishes. --dry-run and --skip-upload only show MESSAGE.
need_publish() {
	[ "$dry_run" = 1 ] || [ "$skip_upload" = 1 ] || die "$1"
	log "a published release stops here: $1"
}

# release_state prints the state of the GitHub release $tag: none, draft or published.
release_state() {
	local out
	if out="$(gh release view "$tag" -R "$REPO" --json isDraft --jq .isDraft 2>&1)"; then
		if [ "$out" = true ]; then echo draft; else echo published; fi
	elif grep -qi "not found" <<<"$out"; then
		echo none
	else
		die "cannot read the GitHub release $tag: $out"
	fi
}

# open_release makes a new GitHub release $tag as a draft, else it updates the title and the notes.
# A draft needs no tag: the tag goes on HEAD after the steps passed, before the release is published.
open_release() {
	case "$release" in
	none)
		log "creating GitHub release $tag (a draft until every file is up, pre-release: $prerelease, latest: $latest)"
		gh release create "$tag" -R "$REPO" --draft --target "$head" --title "Knoll $tag" \
			--notes-file "$DIST/.release-notes.md" --prerelease="$prerelease" --latest="$latest" >/dev/null
		release=draft
		;;
	draft)
		log "updating the draft of GitHub release $tag"
		gh release edit "$tag" -R "$REPO" --target "$head" --title "Knoll $tag" \
			--notes-file "$DIST/.release-notes.md" --prerelease="$prerelease" --latest="$latest" >/dev/null
		;;
	*)
		log "updating GitHub release $tag"
		gh release edit "$tag" -R "$REPO" --title "Knoll $tag" \
			--notes-file "$DIST/.release-notes.md" --prerelease="$prerelease" --latest="$latest" >/dev/null
		;;
	esac
}

# uploaded lists "<name> <size> <digest>" of the complete files of the release. The digest is
# "sha256:<hex>"; it is empty for a file that GitHub has no digest for.
uploaded() {
	gh release view "$tag" -R "$REPO" --json assets \
		--jq '.assets[] | select(.state == "uploaded") | "\(.name) \(.size) \(.digest // "")"'
}

# on_release HAVE FILE succeeds when HAVE (the output of uploaded) has FILE with the same size and
# SHA-256, or with the same size when GitHub gives no digest.
on_release() {
	local digest
	digest="$(awk -v n="$(basename "$2")" -v s="$(wc -c <"$2" | tr -d ' ')" \
		'$1 == n && $2 == s { print $3; found = 1 } END { exit !found }' <<<"$1")" || return 1
	[ -z "$digest" ] || [ "$digest" = "sha256:$(shasum -a 256 "$2" | cut -d ' ' -f 1)" ]
}

# is_published TAG succeeds when the GitHub release TAG exists and is not a draft.
is_published() {
	[ "$(gh release view "$1" -R "$REPO" --json isDraft --jq .isDraft 2>/dev/null)" = false ]
}

# in_sums FILE succeeds when $DIST/SHA256SUMS lists FILE with its SHA-256.
in_sums() {
	[ "$(awk -v n="$(basename "$1")" '{ sub(/^\*/, "", $2) } $2 == n { print $1 }' "$DIST/SHA256SUMS")" = \
		"$(shasum -a 256 "$1" | cut -d ' ' -f 1)" ]
}

# check_published stops early when the published release $tag and dist/<version> differ. It takes SHA256SUMS(.sig) from the
# release: a run that finishes GHCR or the tap after the publish signs nothing (issue #8).
check_published() {
	local have f out differ=""
	have="$(uploaded)" || die "cannot read the files of release $tag"
	if grep -q '^SHA256SUMS ' <<<"$have" && grep -q '^SHA256SUMS\.sig ' <<<"$have"; then
		gh release download "$tag" -R "$REPO" -D "$DIST" --clobber -p SHA256SUMS -p SHA256SUMS.sig ||
			die "cannot download SHA256SUMS and SHA256SUMS.sig of release $tag"
		out="$("$ROOT/scripts/release-key.sh" verify "$DIST/SHA256SUMS" 2>&1)" ||
			die "SHA256SUMS.sig of the published release $tag does not verify: $out"
		[ "$(awk '{ sub(/^\*/, "", $2); print $2 }' "$DIST/SHA256SUMS" | sort)" = "$(printf '%s\n' "${assets[@]}" | sort)" ] ||
			die "SHA256SUMS of the published release $tag does not list exactly the files that release.sh makes for $tag"
	fi
	for f in "${assets[@]}" SHA256SUMS SHA256SUMS.sig; do
		{ [ -s "$DIST/$f" ] && on_release "$have" "$DIST/$f"; } || { differ="$differ $f"; continue; }
		case "$f" in SHA256SUMS*) ;; *) in_sums "$DIST/$f" || differ="$differ $f" ;; esac
	done
	if [ -z "$differ" ]; then
		log "release $tag is published, and dist/$version has its files, SHA256SUMS and SHA256SUMS.sig: nothing to upload or sign"
		return
	fi
	die "release $tag is published, and the release scripts do not change its files: $(published_why "$REPO" "$tag"). These files of dist/$version are missing or not the same as on the release:$differ. Release a new version instead. To finish only the server images or the tap of $tag, see docs/releasing.md (A published release)."
}

# upload_queue FILE... uploads the FILEs the release lacks, up to $upload_jobs at a time, each once its step moved it
# into $DIST. It returns 1 when an upload failed. Parallel: a stalled file (HTTP 408) does not hold back the others.
upload_queue() {
	local have f i j free busy left status failed=0 same=0 queue=("$@") pid=() name=() start=()
	have="$(uploaded)" || return 1
	for ((i = 0; i < upload_jobs; i++)); do pid[i]=""; done
	while :; do
		busy=0
		for ((i = 0; i < upload_jobs; i++)); do
			[ -n "${pid[i]}" ] || continue
			if kill -0 "${pid[i]}" 2>/dev/null; then
				busy=$((busy + 1))
				continue
			fi
			status=0
			wait "${pid[i]}" || status=$?
			pid[i]=""
			if [ "$status" = 0 ]; then
				log "uploaded ${name[i]} in $(($(date +%s) - start[i])) s"
			else
				log "the upload of ${name[i]} failed (exit $status)"
				failed=1
			fi
		done
		left=0
		for ((j = 0; j < ${#queue[@]}; j++)); do
			f="${queue[j]}"
			[ -n "$f" ] || continue
			free=""
			if [ -s "$f" ]; then
				for ((i = 0; i < upload_jobs; i++)); do
					[ -n "${pid[i]}" ] || { free="$i"; break; }
				done
			fi
			if [ -z "$free" ]; then
				left=$((left + 1))
				continue
			fi
			queue[j]=""
			if on_release "$have" "$f"; then
				same=$((same + 1))
				continue
			fi
			log "uploading $(basename "$f") ($(wc -c <"$f" | tr -d ' ') bytes)"
			gh release upload "$tag" -R "$REPO" --clobber "$f" </dev/null >/dev/null &
			pid[free]="$!"
			name[free]="$(basename "$f")"
			start[free]="$(date +%s)"
			busy=$((busy + 1))
		done
		[ "$left" = 0 ] && [ "$busy" = 0 ] && break
		sleep 1
	done
	[ "$same" = 0 ] || log "upload: on the release already, with the same SHA-256: $same of $# files"
	return "$failed"
}

if release_identity "$tag"; then
	log "identity: the tags and the tap commit of $tag are from $release_name <$release_email>"
else
	need_publish "$identity_error"
fi

# Identity guard: every commit since the last release tag has the release identity as author and as
# committer, or it is a merge on GitHub (committer noreply@github.com) with the release identity or
# Dependabot as author. Another address (for example a work address) must never be published.
if [ -z "$prev_tag" ]; then
	log "identity: HEAD has no earlier release tag v*: the commit identities are not checked"
elif [ -n "$release_email" ]; then
	others="$(git log --format='%h%x09%ae%x09%ce%x09%s' "$prev_tag..HEAD" |
		awk -F '\t' -v e="$release_email" -v bot='49699333+dependabot[bot]@users.noreply.github.com' '
			$2 == e && $3 == e { next }
			($2 == e || $2 == bot) && $3 == "noreply@github.com" { next }
			{ printf "\n  %s author %s, committer %s: %s", $1, $2, $3, $4 }')"
	if [ -n "$others" ]; then
		need_publish "commits since $prev_tag have another email than $release_email (KNOLL_RELEASE_EMAIL), and are not merges on GitHub with the author $release_email or Dependabot:$others"
	else
		log "identity: the $(git rev-list --count "$prev_tag..HEAD") commits since $prev_tag have author and committer $release_email, or are merges on GitHub with the author $release_email or Dependabot"
	fi
fi

# The tools of the steps that build: a run with every asset in dist/<version> already (the
# release workflow) needs no build tool. --preflight builds nothing.
builds() { [ "$clean" = 1 ] || missing "$@"; }
tools=(go gh git)
if [ "$preflight" = 0 ]; then
	tools+=(unzip shasum file zstd)
	{ builds "${built_assets[@]}" || [ ! -f "$DIST/.checks" ]; } && tools+=(bun)
	builds "${cli_assets[@]}" "${windows_assets[@]}" && tools+=(zip)
	builds "${macos_assets[@]}" && tools+=(lipo hdiutil codesign)
	builds "${windows_assets[@]}" && tools+=(makensis curl)
fi
for tool in "${tools[@]}"; do
	command -v "$tool" >/dev/null || need "$tool is missing (makensis, zstd: brew install makensis zstd)"
done
read -r -a linux_ssh <<<"$KNOLL_LINUX_SSH"
[ -z "$linux_host" ] || command -v "${linux_ssh[0]}" >/dev/null || die "${linux_ssh[0]} is missing"
if [ "${GITHUB_ACTIONS:-}" = true ] && [ -n "${GH_TOKEN:-}" ]; then
	log "GitHub: the token of the workflow job (GH_TOKEN)"
else
	GH_TOKEN="$(env -u GH_TOKEN -u GITHUB_TOKEN gh auth token --user "$gh_user" 2>/dev/null)" || need "gh has no login for $gh_user"
fi
export GH_TOKEN
unset GITHUB_TOKEN
# A published release must verify with the keys that are built into Knoll.
[ -z "${KNOLL_RELEASE_KEY_PUB:-}" ] || need_publish "KNOLL_RELEASE_KEY_PUB is set: a release that publishes is signed only with a key of internal/update/release_pub.key"
if [ "$preflight" = 0 ]; then
	"$ROOT/scripts/release-key.sh" check >&2 || need "the release signing key is not ready (docs/releasing.md, Signing key)"
	# GHCR server images (scripts/release-ghcr.sh, docs/releasing.md): KNOLL_GHCR=0 skips them.
	"$ROOT/scripts/release-ghcr.sh" check "$version" || need_publish "the server images cannot go to GHCR: see the line above"
fi

# The tap follows the visibility of $REPO: plain release URLs when it is public (docs/releasing.md, Homebrew tap).
tap_mode=""
if [ "$skip_upload" = 0 ] && [ "$skip_tap" = 0 ]; then
	case "${KNOLL_TAP_PUBLIC:-}" in
	1) tap_mode=public tap_why="KNOLL_TAP_PUBLIC=1" ;;
	0) tap_mode=private tap_why="KNOLL_TAP_PUBLIC=0" ;;
	"")
		visibility="$(gh repo view "$REPO" --json visibility --jq .visibility 2>&1)" || true
		case "$visibility" in
		PUBLIC) tap_mode=public ;;
		PRIVATE) tap_mode=private ;;
		esac
		tap_why="$REPO is $visibility"
		[ -n "$tap_mode" ] || need "cannot read the visibility of $REPO for the Homebrew tap ($visibility): set KNOLL_TAP_PUBLIC to 0 or 1"
		;;
	*) die "KNOLL_TAP_PUBLIC is $KNOLL_TAP_PUBLIC, not 0 or 1" ;;
	esac
	[ -z "$tap_mode" ] || log "Homebrew tap: $tap_mode mode ($tap_why)"
fi

[ "$(git symbolic-ref --short -q HEAD)" = main ] || need_publish "check out main first"
[ -z "$(git status --porcelain)" ] || need_publish "the working tree has changes: commit or stash them first"
git fetch -q origin main
git merge-base --is-ancestor HEAD origin/main || need_publish "HEAD is not on origin/main: push main first"
head="$(git rev-parse HEAD)"
local_tag="$(git rev-parse -q --verify "refs/tags/$tag^{commit}" || true)"
[ -z "$local_tag" ] || [ "$local_tag" = "$head" ] || die "tag $tag is on $local_tag, not on HEAD $head"
remote_tag="$(remote_tag_commit "$tag")"
[ -z "$remote_tag" ] || [ "$remote_tag" = "$head" ] || die "origin has tag $tag on $remote_tag, not on HEAD $head"
# A tag that exists must have the release email. The tag of origin counts: git fetch refuses to replace another local tag.
# The tag of a published release is not examined: it cannot change, and a run again must finish GHCR and the tap.
tag_error=""
if [ -n "$remote_tag" ] && ! git fetch -q --no-tags origin "refs/tags/$tag:refs/tags/$tag"; then
	tag_error="cannot get the tag $tag of origin. When the local tag $tag is another one, delete it (git tag -d $tag) and run again"
elif [ -n "$local_tag$remote_tag" ]; then
	tagger="$(git for-each-ref --format='%(taggeremail:trim)' "refs/tags/$tag")"
	if [ "$tagger" != "$release_email" ]; then
		tag_error="the tag $tag exists, and its tagger is ${tagger:-missing (a lightweight tag)}, not the release email $release_email"
		if [ -n "$remote_tag" ]; then
			tag_error="$tag_error. A tag on origin cannot change: release the next version, with KNOLL_RELEASE_EMAIL (docs/releasing.md, The steps of release.sh)"
		else
			tag_error="$tag_error. It is not on origin: delete it (git tag -d $tag) and run again"
		fi
	fi
fi
[ -z "$tag_error" ] || is_published "$tag" || need_publish "$tag_error"
notes="$("$ROOT/scripts/release-notes.sh" "$version")" || need_publish "CHANGELOG.md has no notes for $version"
image_list="$("$ROOT/scripts/build-images.sh" --list)" || die "cannot name the den image files (go run ./images/build -version)"
read -r -a image_assets <<<"$(tr '\n' ' ' <<<"$image_list")"
image_manifest="${image_assets[${#image_assets[@]}-1]}"
imgver="${image_manifest#knoll-images-}"
imgver="${imgver%.json}"
images_tag="images-$imgver"
images_dir="$ROOT/dist/$images_tag"

# The images decision: reuse a complete images-<imgver>, else build it (docs/releasing.md).
if [ "$rebuild_images" = 1 ]; then
	images_action=build
	images_why="--rebuild-images"
elif images_state="$("$ROOT/scripts/images-release.sh" check 2>"$DIST.images-check")"; then
	images_why="$(cat "$DIST.images-check")"
	case "$images_state" in
	complete) images_action=reuse images_why="complete on GitHub, signature and sizes checked" ;;
	*) images_action=build ;;
	esac
else
	images_action=unknown
	images_why="$(cat "$DIST.images-check")"
	need "cannot check the release $images_tag: $images_why"
fi
rm -f "$DIST.images-check"
log "images: $images_action $images_tag ($images_why)"
if [ "$images_action" = build ] && is_published "$images_tag"; then
	need_publish "the release $images_tag is published ($images_why), and the release scripts do not change its files: $(published_why "$REPO" "$images_tag"). Change the image sources, so that the images version changes, or run without --rebuild-images."
fi

# --preflight: the decisions for the release workflow, on stdout. A new build never changes the
# files of a published release.
if [ "$preflight" = 1 ]; then
	state=skip
	if [ "$skip_upload" = 0 ] && [ "$dry_run" = 0 ]; then
		state="$(release_state)"
		[ "$state" != published ] || die "release $tag is published, and the release scripts do not change its files: $(published_why "$REPO" "$tag"). A new build cannot finish it. To finish its GHCR images or its tap, re-run the failed jobs of the workflow run that published it, or see docs/releasing.md (A published release)."
	fi
	log "preflight: release $tag: $state, images: $images_action $images_tag"
	printf 'version=%s\nimgver=%s\nimages=%s\nrelease=%s\n' "$version" "$imgver" "$images_action" "$state"
	exit 0
fi

if [ "$clean" = 1 ]; then
	run rm -rf "$DIST"
	mkdir -p "$DIST"
fi
if [ -f "$DIST/.commit" ] && [ "$(cat "$DIST/.commit")" != "$head" ]; then
	need "dist/$version has assets of commit $(cat "$DIST/.commit"), HEAD is $head: run again with --clean"
fi
[ "$dry_run" = 1 ] || printf '%s\n' "$head" >"$DIST/.commit"
for f in "${script_assets[@]}"; do
	run cp "$ROOT/scripts/$f" "$DIST/$f"
done
log "release $tag from $(git log -1 --format='%h %s') into $DIST"
started="$(date +%s)"
# x.y.z is a full release and becomes the latest release, also for 0.x: releases/latest/download
# serves the installer scripts. x.y.z-suffix is a pre-release and never the latest.
prerelease=false
latest=true
if [[ "$version" == *-* ]]; then
	prerelease=true
	latest=false
fi
if [ "$dry_run" = 0 ]; then
	{
		printf '%s\n\n' "$notes"
		printf '## Install\n\n'
		# shellcheck disable=SC2016 # Markdown code spans, not shell
		printf 'macOS and Linux: `curl -fsSL https://github.com/%s/releases/download/%s/install.sh | sh`. Windows PowerShell: `irm https://github.com/%s/releases/download/%s/install.ps1 | iex`. See [Install](https://github.com/%s/blob/%s/README.md#install) for Homebrew and the packages. ' "$REPO" "$tag" "$REPO" "$tag" "$REPO" "$tag"
		echo "\`SHA256SUMS\` has the checksum of each file, and \`SHA256SUMS.sig\` its ed25519 signature (the in-app updater checks both). The apps are not code-signed yet."
		printf '\nThe den images of this release are in [%s](https://github.com/%s/releases/tag/%s).\n' "$images_tag" "$REPO" "$images_tag"
	} >"$DIST/.release-notes.md"
fi
early_pid=""
check_dir="$(mktemp -d "${TMPDIR:-/tmp}/knoll-release-check.XXXXXX")"
cleanup() {
	[ -z "$early_pid" ] || kill_tree "$early_pid"
	rm -rf "$check_dir"
}
trap cleanup EXIT

# Upload while the steps run: a new release, or one that is still a draft, gets each asset when
# its step is done. A published release changes only after every step passed.
release=""
if [ "$skip_upload" = 0 ] && [ "$dry_run" = 0 ]; then
	release="$(release_state)"
	if [ "$release" = published ]; then
		check_published
	else
		open_release
	fi
fi

if missing "${built_assets[@]}"; then
	log "UI: bun run build"
	run bash -c 'cd ui && bun install --frozen-lockfile && bun run build'
fi

checks() {
	log "checks: go test, UI typecheck, lint and tests"
	run go test ./...
	run bash -c 'cd ui && bun install --frozen-lockfile && bun run typecheck && bun run lint && bun run test'
	[ "$dry_run" = 1 ] || touch "$DIST/.checks"
}

images() {
	if [ "$rebuild_images" = 1 ]; then
		run rm -rf "$images_dir"
	fi
	run mkdir -p "$images_dir"
	if [ "$dry_run" = 1 ]; then
		DIST="$images_dir" "$ROOT/scripts/build-images.sh" --dry-run
	else
		DIST="$images_dir" "$ROOT/scripts/build-images.sh"
	fi
}

cli_archives() { build cli-archives "$ROOT/scripts/dist-cli.sh" "${cli_assets[@]}"; }
macos_app() { build macos-app "$ROOT/scripts/package-macos.sh" "${macos_assets[@]}"; }
windows_app() { build windows-app "$ROOT/scripts/package-windows.sh" "${windows_assets[@]}"; }
linux_app() { build linux-app "$ROOT/scripts/package-linux-container.sh" "${linux_assets[@]}"; }

# The steps do not depend on each other: they run at the same time. The UI is built before.
steps=()
if [ -f "$DIST/.checks" ]; then
	log "checks: passed before for this commit"
else
	steps+=(checks)
fi
steps+=(cli_archives macos_app windows_app linux_app)
[ "$images_action" = build ] && steps+=(images)
for st in "${steps[@]}"; do
	if [ "$dry_run" = 1 ]; then
		"$st"
	else
		step_start "${st//_/-}" "$DIST/.logs/${st//_/-}.log" "$st"
	fi
done
if [ "$dry_run" = 1 ]; then
	run gh release create "$tag" --draft --target "$head" "(when there is no release $tag; else gh release edit)"
	log "dry run: the assets go to the draft while the steps run, $upload_jobs at the same time"
	[ "$images_action" = build ] && run "$ROOT/scripts/images-release.sh" sign "$images_dir"
	run shasum -a 256 "${assets[@]}" ">$DIST/SHA256SUMS"
	run "$ROOT/scripts/release-key.sh" sign "$DIST/SHA256SUMS"
	[ "$images_action" = build ] && run "$ROOT/scripts/images-release.sh" publish "$images_dir"
	"$ROOT/scripts/release-ghcr.sh" --dry-run publish "$version" || need "release-ghcr.sh --dry-run failed: see the line above"
	log "dry run: no checksums, no signature, no upload"
	exit 0
fi
if [ "$release" = draft ]; then
	log "upload: each asset goes to the draft when its step is done ($upload_jobs at the same time)"
	(upload_queue "${assets[@]/#/$DIST/}" || log "upload: an upload during the steps failed; it is tried again after the steps") </dev/null &
	early_pid="$!"
fi
steps_wait || die "a step failed: see its log above"
rm -rf "$DIST/.build"
log "steps: done in $(($(date +%s) - started)) s"

host_os="$(go env GOOS)/$(go env GOARCH)"
for a in "${cli_assets[@]}"; do
	target="${a#knoll_"${v}"_}"
	target="${target%%.*}"
	os="${target%_*}"
	arch="${target#*_}"
	mkdir -p "$check_dir/$target"
	case "$a" in
	*.zip) unzip -q "$DIST/$a" -d "$check_dir/$target" ;;
	*) tar -xzf "$DIST/$a" -C "$check_dir/$target" ;;
	esac
	bin="$(find "$check_dir/$target" -type f \( -name knoll -o -name knoll.exe \))"
	for f in LICENSE NOTICE README.md; do
		[ -f "$(dirname "$bin")/$f" ] || die "$a has no $f"
	done
	case "$os" in darwin) want_os="Mach-O" ;; linux) want_os="ELF" ;; windows) want_os="PE32\+" ;; esac
	case "$arch" in amd64) want_arch="x86[-_]64" ;; arm64) want_arch="(arm64|aarch64)" ;; esac
	file -b "$bin" | grep -Eiq "$want_os.*$want_arch" || die "$a: $(file -b "$bin")"
	! grep -q KNOLL_UPDATE_TEST_PUBKEY "$bin" || die "$a is an updatetest build: it trusts a test key"
	if [ "$os/$arch" = "$host_os" ]; then
		[ "$("$bin" --version)" = "knoll version $tag" ] || die "$a reports $("$bin" --version)"
	fi
done
if [ "$images_action" = build ]; then
	for a in "${image_assets[@]}"; do
		[ "$a" = "$image_manifest" ] && continue
		size="$(wc -c <"$images_dir/$a" | tr -d ' ')"
		grep -qF "\"file\": \"$a\", \"size\": $size," "$images_dir/$image_manifest" || die "$image_manifest does not list $a of $size bytes"
	done
	log "images: $image_manifest lists the ${#image_assets[@]} files of $images_dir"
	log "signing SHA256SUMS of $images_tag with the release signing key"
	"$ROOT/scripts/images-release.sh" sign "$images_dir"
fi
log "assets: ${#assets[@]} files, CLI binaries match their OS and CPU"

if [ "$release" = published ]; then
	log "SHA256SUMS and SHA256SUMS.sig: the files of the published release $tag"
else
	(cd "$DIST" && shasum -a 256 "${assets[@]}" >SHA256SUMS)
	log "signing SHA256SUMS with the release signing key"
	"$ROOT/scripts/release-key.sh" sign "$DIST/SHA256SUMS" >&2
fi

if [ "$skip_upload" = 1 ]; then
	log "built $tag in $DIST, images: $images_action $images_tag, in $(($(date +%s) - started)) s (--skip-upload: no tag, no release)"
	exit 0
fi

# The images release goes first: a node of the new version reads its images from it.
if [ "$images_action" = build ]; then
	"$ROOT/scripts/images-release.sh" publish "$images_dir"
else
	state="$("$ROOT/scripts/images-release.sh" check)" || die "cannot check the release $images_tag"
	[ "$state" = complete ] || die "the release $images_tag is $state now: run again"
fi

if [ -z "$local_tag$remote_tag" ]; then
	# The tag has the release identity, never that of the last commit or of this machine.
	as_release git tag -a "$tag" -m "Knoll $tag"
fi
if [ -z "$remote_tag" ]; then
	push_tag "$tag"
fi
[ "$release" = published ] && open_release
if [ -n "$early_pid" ]; then
	log "upload: waiting for the uploads that started during the steps"
	wait "$early_pid" || true
	early_pid=""
fi
upload_started="$(date +%s)"
files=("${assets[@]/#/$DIST/}" "$DIST/SHA256SUMS" "$DIST/SHA256SUMS.sig")
for try in 1 2 3 4 5; do
	upload_queue "${files[@]}" && break
	[ "$try" = 5 ] && die "the upload of release $tag failed 5 times: run again to resume"
	log "the upload failed (try $try of 5): next try in $((try * 15)) s"
	sleep $((try * 15))
done
have="$(uploaded)"
for f in "${files[@]}"; do
	on_release "$have" "$f" || die "release $tag has no $(basename "$f") with its size and SHA-256"
done
log "upload: done in $(($(date +%s) - upload_started)) s after the steps"
gh release edit "$tag" -R "$REPO" --draft=false >/dev/null
log "GitHub release $tag has all $((${#assets[@]} + 2)) files, with the SHA-256 of SHA256SUMS"
# GHCR server images: an image that ghcr.io has for both CPUs with tag x.y.z is not built again.
"$ROOT/scripts/release-ghcr.sh" publish "$version"

if [ "$skip_tap" = 1 ]; then
	log "--skip-tap: the Homebrew tap is not updated. Release done in $(($(date +%s) - release_start)) s"
	exit 0
fi
tap_dir="$check_dir/tap"
# shellcheck disable=SC2016 # git expands $GH_TOKEN when it asks the helper
credential='!f() { echo username=x-access-token; echo "password=$GH_TOKEN"; }; f'
# With KNOLL_TAP_URL (the deploy key of the release job), the job token cannot see a private tap:
# the repository must exist already, and the clone below fails clearly when it does not.
if [ -n "${KNOLL_TAP_URL:-}" ]; then
	:
elif ! gh repo view "$TAP_REPO" >/dev/null 2>&1; then
	log "creating the $tap_mode repository $TAP_REPO, the same visibility as $REPO"
	gh repo create "$TAP_REPO" "--$tap_mode" --description "Homebrew tap for Knoll" >/dev/null
elif [ "$tap_mode" = public ] && [ "$(gh repo view "$TAP_REPO" --json visibility --jq .visibility)" != PUBLIC ]; then
	log "warning: $TAP_REPO is not public: brew tap needs a GitHub login until you make it public"
fi
git_tap() { git -c credential.https://github.com.helper= -c credential.https://github.com.helper="$credential" "$@"; }
git_tap clone -q "${KNOLL_TAP_URL:-https://github.com/$TAP_REPO.git}" "$tap_dir"
git -C "$tap_dir" checkout -q -B main
tap_flags=(--sums "$DIST/SHA256SUMS" --out "$tap_dir")
[ "$tap_mode" = public ] && tap_flags+=(--public)
"$ROOT/packaging/homebrew/generate.sh" "${tap_flags[@]}" "$version"
git -C "$tap_dir" add -A
if git -C "$tap_dir" diff --cached --quiet; then
	log "Homebrew tap: up to date"
else
	# The tap commit has the release identity, and the signing setup of the knoll checkout (its own or
	# an includeIf config), never the global signing key of this machine: the tap clone is in a
	# temporary folder that no includeIf of the checkout covers.
	tap_cfg=()
	if [ "$(git -C "$ROOT" config --bool commit.gpgsign 2>/dev/null)" = true ]; then
		for k in gpg.format user.signingkey gpg.ssh.program gpg.program; do
			v="$(git -C "$ROOT" config "$k" 2>/dev/null || true)"
			[ -n "$v" ] && tap_cfg+=(-c "$k=$v")
		done
		tap_cfg+=(-c commit.gpgsign=true)
	else
		tap_cfg+=(-c commit.gpgsign=false)
	fi
	as_release git -C "$tap_dir" "${tap_cfg[@]}" commit -q -m "knoll $version"
	git_tap -C "$tap_dir" push -q origin main
	log "Homebrew tap $TAP_REPO: knoll $version"
fi
log "done in $(($(date +%s) - release_start)) s: https://github.com/$REPO/releases/tag/$tag"

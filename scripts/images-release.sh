#!/usr/bin/env bash
# Checks, signs and publishes the images release images-<imgver>: the den images of one
# images.Version, shared by every app release with that version. See docs/releasing.md.
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "$0")/lib.sh"

usage() {
	cat <<'EOF'
Usage: scripts/images-release.sh check
       scripts/images-release.sh sign DIR
       scripts/images-release.sh publish DIR
       scripts/images-release.sh migrate FROM-TAG

  check         print the state of the release images-<imgver> on GitHub: "complete",
                "missing" or "partial" (the reason goes to stderr). Complete means: all 4
                images, the manifest, SHA256SUMS and SHA256SUMS.sig are there, the signature
                verifies with internal/update/release_pub.key, SHA256SUMS lists the images
                and the manifest, the manifest has the checksum of SHA256SUMS, and each
                image has the size that the manifest gives.
  sign DIR      write DIR/SHA256SUMS of the images and the manifest in DIR, and sign it
                with the Keychain key
  publish DIR   push the annotated tag images-<imgver> (signed when git signs tags), upload the signed
                files of DIR to images-<imgver> (made when missing, or a draft that
                it publishes), then check. It stops when images-<imgver> is published already:
                the release scripts never change the files of a published release.
  migrate TAG   publish images-<imgver> from the image files of the app release TAG (for
                example v0.2.6): download, verify the signature and the checksums, sign a
                new SHA256SUMS, publish. Builds nothing.

<imgver> is images.Version of HEAD (go run ./images/build -version).

Environment:
  KNOLL_GH_USER          gh account (default: mburakdonmez)
  KNOLL_RELEASE_PUBKEYS  public keys for check and migrate (default: internal/update/release_pub.key)
  KNOLL_TAG_URL          the URL that pushes the tag (default: origin)
  KNOLL_RELEASE_EMAIL    the email of the tagger (default: the tagger of the last release tag v*)
EOF
}

die() {
	printf 'images-release.sh: %s\n' "$*" >&2
	exit 1
}

REPO="mburakdonmez/knoll"
pubkeys="${KNOLL_RELEASE_PUBKEYS:-$ROOT/internal/update/release_pub.key}"
image_list="$("$ROOT/scripts/build-images.sh" --list)" || die "cannot name the image files (go run ./images/build -version)"
read -r -a files <<<"$(tr '\n' ' ' <<<"$image_list")"
manifest="${files[${#files[@]}-1]}"
imgver="${manifest#knoll-images-}"
imgver="${imgver%.json}"
tag="images-$imgver"

if [ -z "${GH_TOKEN:-}" ]; then
	GH_TOKEN="$(env -u GH_TOKEN -u GITHUB_TOKEN gh auth token --user "${KNOLL_GH_USER:-mburakdonmez}" 2>/dev/null)" ||
		die "gh has no login for ${KNOLL_GH_USER:-mburakdonmez}"
	export GH_TOKEN
fi

signtool() { go run ./internal/update/signtool "$@"; }

# verify_sums DIR checks DIR/SHA256SUMS.sig with $pubkeys, and that SHA256SUMS lists exactly the
# images and the manifest. It prints the reason of a failure.
verify_sums() {
	local dir="$1" listed
	signtool verify "$pubkeys" "$dir/SHA256SUMS" "$dir/SHA256SUMS.sig" >/dev/null 2>&1 || {
		echo "SHA256SUMS.sig does not verify with $pubkeys"
		return 1
	}
	listed="$(awk '{ sub(/^\*/, "", $2); print $2 }' "$dir/SHA256SUMS" | sort | tr '\n' ' ')"
	[ "$listed" = "$(printf '%s\n' "${files[@]}" | sort | tr '\n' ' ')" ] || {
		echo "SHA256SUMS lists $listed, not the files of $tag"
		return 1
	}
}

# remote_state prints complete, missing or partial for images-<imgver>, and the reason on stderr.
remote_state() {
	local assets work reason="" f state
	if ! assets="$(gh release view "$tag" -R "$REPO" --json assets --jq '.assets[] | "\(.name) \(.size)"' 2>&1)"; then
		if grep -qi "not found" <<<"$assets"; then
			echo "no release $tag" >&2
			echo missing
			return
		fi
		die "cannot read the release $tag: $assets"
	fi
	for f in "${files[@]}" SHA256SUMS SHA256SUMS.sig; do
		grep -q "^$f [0-9]*$" <<<"$assets" || reason="$reason $f"
	done
	if [ -n "$reason" ]; then
		echo "$tag has no$reason" >&2
		echo partial
		return
	fi
	work="$(mktemp -d "${TMPDIR:-/tmp}/knoll-images-check.XXXXXX")"
	if ! gh release download "$tag" -R "$REPO" -D "$work" -p "$manifest" -p SHA256SUMS -p SHA256SUMS.sig >/dev/null; then
		# A network error is not a broken release: stop, so that the caller does not build and
		# publish the images again.
		rm -rf "$work"
		die "cannot download the manifest and SHA256SUMS of $tag"
	fi
	state="$(check_remote "$work" "$assets")"
	rm -rf "$work"
	[ -n "$state" ] || { echo complete; return; }
	echo "$tag: $state" >&2
	echo partial
}

# check_remote DIR ASSETS checks the downloaded manifest and SHA256SUMS in DIR against the
# "name size" lines of ASSETS. It prints the reason of a failure, nothing when all is right.
check_remote() {
	local work="$1" assets="$2" f size want
	verify_sums "$work" || return 0
	if ! (cd "$work" && grep -E "  \*?$manifest\$" SHA256SUMS | shasum -a 256 -c --status); then
		echo "$manifest does not match SHA256SUMS"
		return
	fi
	for f in "${files[@]:0:${#files[@]}-1}"; do
		size="$(sed -n "s/^$f \([0-9]*\)$/\1/p" <<<"$assets")"
		if ! grep -qF "\"file\": \"$f\", \"size\": $size," "$work/$manifest"; then
			want="$(grep -oE "\"file\": \"$f\", \"size\": [0-9]+" "$work/$manifest" | grep -oE '[0-9]+$' || echo none)"
			echo "$f has $size bytes, $manifest says $want"
			return
		fi
	done
}

# sign_dir DIR writes and signs DIR/SHA256SUMS for the files of the release.
sign_dir() {
	local dir="$1" f
	for f in "${files[@]}"; do [ -s "$dir/$f" ] || die "$dir has no $f"; done
	(cd "$dir" && shasum -a 256 "${files[@]}" >SHA256SUMS)
	"$ROOT/scripts/release-key.sh" sign "$dir/SHA256SUMS" >&2
}

# tag_images TARGET makes the annotated tag images-<imgver> on TARGET, as release.sh makes v<version>
# (the release identity, signed when the git configuration signs tags), and pushes it with push_tag.
tag_images() {
	local target="$1" have
	have="$(remote_tag_commit "$tag")" || die "cannot read the tag $tag of origin"
	if [ -n "$have" ]; then
		[ "$have" = "$target" ] || die "origin has tag $tag on $have, not on $target"
		return
	fi
	have="$(git rev-parse -q --verify "refs/tags/$tag^{commit}" || true)"
	if [ -z "$have" ]; then
		release_identity || die "$identity_error"
		as_release git tag -a "$tag" -m "Knoll den images $imgver" "$target"
	elif [ "$have" != "$target" ]; then
		die "tag $tag is on $have, not on $target"
	fi
	push_tag "$tag"
}

# publish_dir DIR uploads the signed files of DIR. The tag goes on the last commit that changed the
# image sources, so GitHub lists the images release before the app release that first uses it.
# A published release keeps its files: it stops before any upload.
publish_dir() {
	local dir="$1" f target state draft
	for f in "${files[@]}" SHA256SUMS SHA256SUMS.sig; do [ -s "$dir/$f" ] || die "$dir has no $f: run sign first"; done
	verify_sums "$dir" >&2 || die "$dir/SHA256SUMS does not verify"
	(cd "$dir" && shasum -a 256 -c --status SHA256SUMS) || die "a file in $dir does not match SHA256SUMS"
	local paths=()
	for f in "${files[@]}" SHA256SUMS SHA256SUMS.sig; do paths+=("$dir/$f"); done
	target="${KNOLL_IMAGES_TARGET:-$(git log -1 --format=%H HEAD -- images/desktop images/shell)}"
	# The tag comes first: GitHub never makes it with the job token, which the tag ruleset refuses.
	if draft="$(gh release view "$tag" -R "$REPO" --json isDraft --jq .isDraft 2>/dev/null)"; then
		[ "$draft" = true ] || die "the release $tag is published, and the release scripts do not change its files: $(published_why "$REPO" "$tag"). Change the image sources, so that the images version changes."
		tag_images "$target"
		log "images: upload to the draft $tag"
		gh release upload "$tag" -R "$REPO" --clobber "${paths[@]}"
		gh release edit "$tag" -R "$REPO" --draft=false --latest=false >/dev/null
	else
		tag_images "$target"
		log "images: create the release $tag on $(git log -1 --format='%h %s' "$target")"
		gh release create "$tag" -R "$REPO" --verify-tag --prerelease --latest=false \
			--title "Knoll den images $imgver" --notes "$(notes)" "${paths[@]}" >/dev/null
	fi
	state="$(remote_state)"
	[ "$state" = complete ] || die "the release $tag is $state after the upload"
	log "images: the release $tag has all ${#paths[@]} files"
}

# shellcheck disable=SC2016 # the backquotes are Markdown
notes() {
	printf 'The den images `knoll/desktop:%s` and `knoll/shell:%s` for linux/amd64 and linux/arm64.\n\n' "$imgver" "$imgver"
	printf 'Every Knoll release with images version `%s` uses these files: a node downloads them, checks `SHA256SUMS.sig` with its built-in key and each file with `SHA256SUMS`, and loads them with `docker load`. See [Releasing](https://github.com/%s/blob/main/docs/releasing.md#den-images).\n' "$imgver" "$REPO"
	printf '\nThe images contain Ubuntu 24.04 packages and Firefox ESR, under the GPL, the LGPL, the MPL-2.0 and other free licenses. `/usr/share/doc/knoll-sources.txt` in each image lists the source package, the exact version and the source address of each package, and has the written offer for the source code. See [Sources and licenses of the den images](https://github.com/%s/blob/main/docs/runtimes.md#sources-and-licenses-of-the-den-images).\n' "$REPO"
}

case "${1:-}" in
check)
	remote_state
	;;
sign)
	[ $# = 2 ] || { usage >&2; exit 2; }
	sign_dir "$2"
	;;
publish)
	[ $# = 2 ] || { usage >&2; exit 2; }
	publish_dir "$2"
	;;
migrate)
	[ $# = 2 ] || { usage >&2; exit 2; }
	from="$2"
	dir="$ROOT/dist/$tag"
	mkdir -p "$dir/.from"
	log "images: download ${files[*]} SHA256SUMS SHA256SUMS.sig of $from"
	pats=()
	for f in "${files[@]}" SHA256SUMS SHA256SUMS.sig; do
		[ -s "$dir/.from/$f" ] || pats+=(-p "$f")
	done
	[ ${#pats[@]} = 0 ] || gh release download "$from" -R "$REPO" -D "$dir/.from" "${pats[@]}"
	signtool verify "$pubkeys" "$dir/.from/SHA256SUMS" "$dir/.from/SHA256SUMS.sig" >&2 || die "SHA256SUMS of $from does not verify"
	for f in "${files[@]}"; do
		(cd "$dir/.from" && grep -E "  \*?$f\$" SHA256SUMS | shasum -a 256 -c --status) || die "$f of $from does not match its SHA256SUMS"
		ln -f "$dir/.from/$f" "$dir/$f"
	done
	log "images: $from has every file of $tag, its signature and checksums verify"
	sign_dir "$dir"
	if [ "${KNOLL_IMAGES_TARGET:-}" = "" ]; then
		KNOLL_IMAGES_TARGET="$(git log -1 --format=%H "$from" -- images/desktop images/shell)"
		export KNOLL_IMAGES_TARGET
	fi
	publish_dir "$dir"
	rm -rf "$dir/.from"
	;;
-h | --help) usage ;;
*)
	usage >&2
	exit 2
	;;
esac

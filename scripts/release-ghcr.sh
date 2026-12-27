#!/usr/bin/env bash
# Publishes the server images of a release to GHCR: ghcr.io/mburakdonmez/knoll and knoll-dind,
# for linux/amd64 and linux/arm64. scripts/release.sh runs it. See docs/releasing.md.
set -euo pipefail

usage() {
	cat <<'EOF'
Usage: scripts/release-ghcr.sh [--dry-run] check|publish <version>

  check    stops with a message when publish cannot work here: Docker, buildx, and for
           ghcr.io a gh token with the scope write:packages
  publish  builds both images for linux/amd64 and linux/arm64 from the commit HEAD and pushes
           them with the tag <version>, then moves the tags x.y and latest (see docs/releasing.md).
           An image that the registry has for both CPUs with the tag <version> is not built again.

  --dry-run  show the decision and the commands, push nothing

Environment:
  KNOLL_GHCR=0          do nothing: check and publish only log that they skip the images
  KNOLL_GHCR_REPO       registry and namespace of the images (default: ghcr.io/mburakdonmez).
                         Only ghcr.io needs a login. Another registry is for tests, for example
                         127.0.0.1:28200/mburakdonmez with a local registry:2.
  KNOLL_GHCR_USER       gh account for the login and the scope check, never the active gh
                         account (default: KNOLL_GH_USER, else mburakdonmez, the repository owner)
  KNOLL_GHCR_TOKEN      a token for the ghcr.io login instead of the gh token, for example the
                         GITHUB_TOKEN of the release workflow with the permission packages: write.
                         The scope check is skipped: the job permissions decide.
EOF
}

dry_run=0
while [ $# -gt 0 ]; do
	case "$1" in
	--dry-run) dry_run=1 ;;
	-h | --help) usage; exit 0 ;;
	-*) echo "release-ghcr.sh: unknown option $1" >&2; exit 2 ;;
	*) break ;;
	esac
	shift
done
[ $# = 2 ] || { usage >&2; exit 2; }
cmd="$1"
version="${2#v}"
case "$cmd" in check | publish) ;; *) usage >&2; exit 2 ;; esac
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || { echo "release-ghcr.sh: version $version is not x.y.z or x.y.z-suffix" >&2; exit 2; }

VERSION="v$version"
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "$0")/lib.sh"

die() {
	printf 'release-ghcr.sh: %s\n' "$*" >&2
	exit 1
}

if [ "${KNOLL_GHCR:-1}" = 0 ]; then
	log "GHCR: KNOLL_GHCR=0, the server images are not published"
	exit 0
fi

repo="${KNOLL_GHCR_REPO:-ghcr.io/mburakdonmez}"
gh_user="${KNOLL_GHCR_USER:-${KNOLL_GH_USER:-mburakdonmez}}"
builder="knoll-release-ghcr"
platforms="linux/amd64,linux/arm64"
source_url="https://github.com/mburakdonmez/knoll"
# name|Dockerfile|context|description
images=(
	"knoll|deploy/docker/Dockerfile|.|Knoll server: runner, relay, web UI and API"
	"knoll-dind|deploy/dind/Dockerfile|deploy/dind|Docker Engine with gVisor for the Knoll all-in-one stack"
)

# The Docker engine of the current context. The commands below use a temporary DOCKER_CONFIG for
# the login, which has no contexts and no plugins of its own.
command -v docker >/dev/null || die "docker is missing"
docker_host="${DOCKER_HOST:-$(docker context inspect --format '{{.Endpoints.docker.Host}}' 2>/dev/null)}" || die "cannot read the current Docker context"
docker_config="${DOCKER_CONFIG:-$HOME/.docker}"
export BUILDX_CONFIG="${BUILDX_CONFIG:-$docker_config/buildx}"
docker info >/dev/null 2>&1 || die "the Docker engine at $docker_host does not answer: start Docker"
docker buildx version >/dev/null 2>&1 || die "docker buildx is missing"

# token prints KNOLL_GHCR_TOKEN, else the gh token of $gh_user, not of the active gh account and
# not $GH_TOKEN. It never goes to the terminal or to a command line.
token() {
	if [ -n "${KNOLL_GHCR_TOKEN:-}" ]; then
		printf '%s\n' "$KNOLL_GHCR_TOKEN"
	else
		env -u GH_TOKEN -u GITHUB_TOKEN gh auth token --user "$gh_user" 2>/dev/null
	fi
}

need_scope() {
	local scopes t
	[ -z "${KNOLL_GHCR_TOKEN:-}" ] || return 0
	command -v gh >/dev/null || die "gh is missing"
	t="$(token)" || die "gh has no login for $gh_user: run gh auth login, then select it with KNOLL_GHCR_USER"
	scopes="$(GH_TOKEN="$t" gh api -i /user 2>/dev/null | tr -d '\r' | sed -n 's/^[Xx]-[Oo][Aa]uth-[Ss]copes: //p')" ||
		die "gh has no working login for $gh_user: run gh auth login"
	case ", $scopes," in
	*", write:packages,"*) ;;
	*) die "the gh token of $gh_user has no scope write:packages (it has: ${scopes:-none}). Run: gh auth refresh -h github.com -s write:packages" ;;
	esac
}

# The knoll image builds its binary with the golang image pinned in deploy/docker/Dockerfile. It must
# be the Go of the other release files (go env GOVERSION). Both check and publish compare them.
go_version="$(go env GOVERSION)" || die "cannot read the Go version (go env GOVERSION)"
go_version="${go_version#go}"
image_go="$(git show HEAD:deploy/docker/Dockerfile | sed -n 's/^FROM .*golang:\([0-9][0-9.]*\)-alpine@sha256:.*/\1/p')"
[ "$image_go" = "$go_version" ] ||
	die "deploy/docker/Dockerfile (HEAD) builds with golang:${image_go:-?}-alpine, the release with Go $go_version: change its golang tag and digest (docker buildx imagetools inspect golang:$go_version-alpine)"

if [ "$cmd" = check ]; then
	case "$repo" in ghcr.io/*) need_scope ;; esac
	log "GHCR: ready to publish to $repo"
	exit 0
fi

# tags prints the tags of the release: x.y.z always. A version without a suffix also gets x.y when
# no newer x.y.* tag exists, and latest when no newer x.y.z tag exists (0.x included).
tags() {
	local released newest minor
	echo "$version"
	[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || return 0
	released="$(git ls-remote --tags --refs origin 'refs/tags/v*' | sed -n 's#^[0-9a-f]*[[:space:]]refs/tags/v##p' |
		grep -E '^[0-9]+\.[0-9]+\.[0-9]+$' || true)"
	minor="${version%.*}"
	# shellcheck disable=SC2086 # one version on each line
	newest="$(printf '%s\n' "$version" $released | grep "^${minor//./\\.}\\." | sort -V | tail -n 1)"
	[ "$newest" != "$version" ] || echo "$minor"
	# shellcheck disable=SC2086
	newest="$(printf '%s\n' "$version" $released | sort -V | tail -n 1)"
	[ "$newest" != "$version" ] || echo latest
}

# digest REF prints the digest of REF when it is an index with linux/amd64 and linux/arm64.
digest() {
	local plats
	plats="$(docker buildx imagetools inspect --format '{{range .Manifest.Manifests}}{{.Platform.OS}}/{{.Platform.Architecture}} {{end}}' "$1" 2>/dev/null)" || return 1
	case " $plats" in *" linux/amd64 "*) ;; *) return 1 ;; esac
	case " $plats" in *" linux/arm64 "*) ;; *) return 1 ;; esac
	docker buildx imagetools inspect --format '{{.Manifest.Digest}}' "$1"
}

tag_list="$(tags)"
work="$(mktemp -d "${TMPDIR:-/tmp}/knoll-release-ghcr.XXXXXX")"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/docker"
chmod 700 "$work/docker"
printf '{"cliPluginsExtraDirs": ["%s/cli-plugins"]}\n' "$docker_config" >"$work/docker/config.json"
export DOCKER_CONFIG="$work/docker" DOCKER_HOST="$docker_host"

case "$repo" in
ghcr.io/*)
	if [ "$dry_run" = 1 ]; then
		log "dry run: docker login ghcr.io -u $gh_user --password-stdin (gh token, temporary DOCKER_CONFIG)"
	else
		# The public registry gets only the commit of the release tag.
		head="$(git rev-parse HEAD)"
		[ "$(git rev-parse -q --verify "refs/tags/v$version^{commit}" || true)" = "$head" ] || die "tag v$version is not on HEAD $head"
		need_scope
		token | docker login ghcr.io -u "$gh_user" --password-stdin >/dev/null 2>&1 || die "docker login ghcr.io failed for $gh_user"
	fi
	;;
esac

todo=()
for img in "${images[@]}"; do
	name="${img%%|*}"
	if d="$(digest "$repo/$name:$version")"; then
		log "GHCR: $repo/$name:$version has both CPUs ($d): not built again"
	else
		todo+=("$img")
	fi
done
log "GHCR: tags $(tr '\n' ' ' <<<"$tag_list" | sed 's/ $//'), ${#todo[@]} of ${#images[@]} images to build"

# build NAME FILE CONTEXT DESCRIPTION builds and pushes $repo/NAME:$version for both CPUs.
# The context is "git archive HEAD": no file that is not committed goes into an image.
build() {
	local name="$1" file="$2" context="$3" desc="$4" src="$work/src-$1" args=()
	# The base images are pinned by digest; gVisor in the dind image is pinned with its SHA-512.
	# --no-cache-filter installs the OS packages of the knoll runtime stage again each time.
	if [ "$name" = knoll ]; then
		args=(--no-cache-filter runtime)
	fi
	mkdir -p "$src"
	git archive --format=tar HEAD | tar -x -C "$src"
	docker buildx build --builder "$builder" --progress plain --pull ${args[@]+"${args[@]}"} \
		--platform "$platforms" --provenance=false --sbom=false \
		-f "$src/$file" --build-arg VERSION="v$version" \
		--label org.opencontainers.image.title="$name" \
		--label org.opencontainers.image.description="$desc" \
		--label org.opencontainers.image.source="$source_url" \
		--label org.opencontainers.image.url="$source_url" \
		--label org.opencontainers.image.version="$version" \
		--label org.opencontainers.image.revision="$(git rev-parse HEAD)" \
		--label org.opencontainers.image.created="$(git log -1 --format=%cI HEAD)" \
		--label org.opencontainers.image.licenses=Apache-2.0 \
		--annotation index:org.opencontainers.image.description="$desc" \
		--annotation index:org.opencontainers.image.source="$source_url" \
		--annotation index:org.opencontainers.image.licenses=Apache-2.0 \
		--output type=registry,oci-mediatypes=true \
		--tag "$repo/$name:$version" "$src/$context"
	digest "$repo/$name:$version" >/dev/null || die "$repo/$name:$version does not have linux/amd64 and linux/arm64 after the push"
}

if [ "${#todo[@]}" -gt 0 ]; then
	if [ "$dry_run" = 1 ]; then
		for img in "${todo[@]}"; do
			IFS='|' read -r name file context _ <<<"$img"
			log "dry run: docker buildx build --builder $builder --platform $platforms -f $file --push -t $repo/$name:$version $context"
		done
	else
		if ! docker buildx inspect "$builder" >/dev/null 2>&1; then
			log "GHCR: making the buildx builder $builder (it keeps the build cache for the next release)"
			# network=host: the builder reaches a test registry on 127.0.0.1 of the engine.
			docker buildx create --name "$builder" --driver docker-container --driver-opt network=host "$docker_host" >/dev/null
		fi
		docker buildx inspect --bootstrap "$builder" >/dev/null 2>&1
		started="$(date +%s)"
		for img in "${todo[@]}"; do
			IFS='|' read -r name file context desc <<<"$img"
			step_start "ghcr-$name" "$DIST/.logs/ghcr-$name.log" build "$name" "$file" "$context" "$desc"
		done
		steps_wait || die "an image build failed: see its log above"
		log "GHCR: built and pushed ${#todo[@]} images in $(($(date +%s) - started)) s"
	fi
fi

# The other tags point to the index of x.y.z. A new run sets the tags that a failed run left out.
for img in "${images[@]}"; do
	name="${img%%|*}"
	ref="$repo/$name:$version"
	if [ "$dry_run" = 1 ]; then
		d="$(digest "$ref" || echo "the new index")"
	else
		d="$(digest "$ref")" || die "$ref does not have linux/amd64 and linux/arm64"
	fi
	while read -r t; do
		[ "$t" = "$version" ] && continue
		if [ "$(digest "$repo/$name:$t" || true)" = "$d" ]; then
			log "GHCR: $repo/$name:$t is $d"
		elif [ "$dry_run" = 1 ]; then
			log "dry run: docker buildx imagetools create --tag $repo/$name:$t $ref"
		else
			docker buildx imagetools create --tag "$repo/$name:$t" "$ref" >/dev/null 2>&1 ||
				die "cannot set the tag $repo/$name:$t to $ref"
			[ "$(digest "$repo/$name:$t" || true)" = "$d" ] || die "$repo/$name:$t is not $d after the push"
			log "GHCR: $repo/$name:$t is now $d"
		fi
	done <<<"$tag_list"
done
log "GHCR: $repo/{knoll,knoll-dind}:{$(tr '\n' ',' <<<"$tag_list" | sed 's/,$//')} for $platforms"

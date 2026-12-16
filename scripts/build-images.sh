#!/usr/bin/env bash
# Builds the den images (knoll-image-*.tar.zst) and their manifest into $DIST with buildx on the
# Linux build host (KNOLL_LINUX_HOST, KNOLL_LINUX_SSH, KNOLL_LINUX_DIR). See docs/releasing.md.
# shellcheck source-path=SCRIPTDIR source=lib.sh disable=SC2016 # on_host scripts expand on the build host
. "$(dirname "$0")/lib.sh"

usage() {
	cat <<'EOF'
Usage: scripts/build-images.sh [--dry-run] [--list] [--no-build] [KIND/ARCH ...]

Builds each image (default: desktop/amd64 desktop/arm64 shell/amd64 shell/arm64) into $DIST,
then writes the manifest for these images. An image that is in $DIST already is kept.
The amd64 and the arm64 images build at the same time, each natively on its own host:

  amd64  KNOLL_LINUX_HOST, KNOLL_LINUX_SSH (an x86_64 Linux host; "" or unset: this machine)
  arm64  KNOLL_ARM64_HOST, KNOLL_ARM64_SSH; when unset, the arm64 build VM of
         scripts/release-builder.sh, else KNOLL_LINUX_HOST with QEMU emulation (native when
         KNOLL_LINUX_HOST is unset and this machine is arm64, as on a GitHub arm64 runner)

The smoke test loads each image into the arm64 build VM and runs it (amd64 with QEMU there).
Without the VM, an image that builds on this machine for its own CPU runs in the Docker engine
of this machine (a GitHub runner). Else the script skips the smoke test and says so.

  --list      print the file names of the images and the manifest, then stop
  --no-build  build nothing: write the manifest of the image files in $DIST, stop when one is missing
  --dry-run   show the steps; build and change nothing
EOF
}

dry_run=0
list=0
no_build=0
specs=()
while [ $# -gt 0 ]; do
	case "$1" in
	--dry-run) dry_run=1 ;;
	--list) list=1 ;;
	--no-build) no_build=1 ;;
	-h | --help) usage; exit 0 ;;
	-*) echo "build-images.sh: unknown option $1" >&2; exit 2 ;;
	*/*) specs+=("$1") ;;
	*) echo "build-images.sh: $1 is not KIND/ARCH" >&2; exit 2 ;;
	esac
	shift
done
[ ${#specs[@]} -gt 0 ] || specs=(desktop/amd64 desktop/arm64 shell/amd64 shell/arm64)

imgver="$(go run ./images/build -version)"
[[ "$imgver" =~ ^[0-9a-f]{12}$ ]] || { echo "build-images.sh: images version '$imgver' is not 12 hex digits" >&2; exit 1; }
manifest="knoll-images-$imgver.json"

# image_file KIND/ARCH prints the release file name of an image.
image_file() { printf 'knoll-image-%s-%s-linux-%s.tar.zst' "${1%/*}" "$imgver" "${1#*/}"; }

for spec in "${specs[@]}"; do
	case "$spec" in
	desktop/amd64 | desktop/arm64 | shell/amd64 | shell/arm64) ;;
	*) echo "build-images.sh: no image $spec (kinds: desktop, shell; arches: amd64, arm64)" >&2; exit 2 ;;
	esac
done
if [ "$list" = 1 ]; then
	for spec in "${specs[@]}"; do image_file "$spec"; echo; done
	echo "$manifest"
	exit 0
fi

# need MESSAGE stops the build. A dry run only shows MESSAGE.
need() {
	[ "$dry_run" = 1 ] || { echo "build-images.sh: $1" >&2; exit 1; }
	log "dry run: a build stops here: $1"
}

# The host builds HEAD, so the sources must be the ones that images.Version hashes.
[ -z "$(git status --porcelain -- images/desktop images/shell)" ] || need "images/desktop or images/shell has changes: commit them first"
command -v zstd >/dev/null || need "zstd is missing (brew install zstd)"

dir="${KNOLL_LINUX_DIR:-knoll-release}" # relative to the home directory of the build host

# The arm64 build VM (scripts/release-builder.sh): the arm64 host when KNOLL_ARM64_HOST is
# unset, and the host of the smoke test.
vm_host="" vm_ssh=""
if [ "$(uname -s)/$(uname -m)" = Darwin/arm64 ] && [ "$("$ROOT/scripts/release-builder.sh" status 2>/dev/null || true)" != missing ]; then
	eval "$("$ROOT/scripts/release-builder.sh" env | sed 's/^KNOLL_ARM64_HOST=/vm_host=/; s/^KNOLL_ARM64_SSH=/vm_ssh=/')"
fi
case "$(uname -m)" in
x86_64 | amd64) local_arch=amd64 ;;
aarch64 | arm64) local_arch=arm64 ;;
*) local_arch="" ;;
esac

# use_host ARCH sets host and ssh_cmd to the build host of ARCH, and how for the log.
use_host() {
	if [ "$1" = arm64 ] && [ -n "${KNOLL_ARM64_HOST:-}" ]; then
		host="$KNOLL_ARM64_HOST" how="native"
		read -r -a ssh_cmd <<<"${KNOLL_ARM64_SSH:-ssh}"
	elif [ "$1" = arm64 ] && [ -n "$vm_host" ]; then
		host="$vm_host" how="native, the arm64 build VM"
		read -r -a ssh_cmd <<<"$vm_ssh"
	else
		host="${KNOLL_LINUX_HOST:-}" how="native"
		if [ -n "$host" ]; then
			[ "$1" = amd64 ] || how="QEMU emulation"
		else
			[ "$1" = "$local_arch" ] || how="QEMU emulation"
		fi
		read -r -a ssh_cmd <<<"${KNOLL_LINUX_SSH:-ssh}"
	fi
}

# run CMD... runs a command, or prints it with --dry-run.
run() {
	if [ "$dry_run" = 1 ]; then
		printf 'dry run: %s\n' "$*" >&2
	else
		"$@"
	fi
}

# on_host SCRIPT [ARG...] runs SCRIPT with bash in the home directory of the build host
# ($host, $ssh_cmd).
# It uses an empty Docker config: the base images are public, and a credential
# helper of the build host (for example docker-credential-desktop.exe in WSL
# without Windows interop over SSH) can fail and stop the build. Buildx keeps
# its builders in that config, so every call uses the same one.
on_host() {
	local script="cd && export DOCKER_CONFIG=\"\$HOME/$dir/docker-config\" && mkdir -p \"\$DOCKER_CONFIG\" && { [ -f \"\$DOCKER_CONFIG/config.json\" ] || echo '{}' >\"\$DOCKER_CONFIG/config.json\"; } && $1" q i
	shift
	if [ "$dry_run" = 1 ]; then
		for ((i = $#; i > 0; i--)); do script="${script//\$$i/${!i}}"; done
		# shellcheck disable=SC2001 # indents every line
		printf 'dry run: on %s:\n%s\n' "${host:-this machine}" "$(sed 's/^[[:space:]]*/    /' <<<"$script")" >&2
		return
	fi
	if [ -z "$host" ]; then
		(cd && bash -c "$script" _ "$@")
	else
		printf -v q '%q ' bash -c "$script" _ "$@"
		"${ssh_cmd[@]}" "$host" "$q"
	fi
}

# smoke KIND ARCH FILE loads FILE into the engine of $smoke_host ($smoke_ssh; empty: this machine),
# checks the architecture, runs the image and removes it. A lock makes the tests of the parallel
# builds take turns: they share the tag.
smoke() {
	local kind="$1" arch="$2" file="$3" host="$smoke_host" ssh_cmd
	read -r -a ssh_cmd <<<"$smoke_ssh"
	log "image $kind/$arch: smoke test in $smoke_where"
	if [ "$dry_run" = 1 ]; then
		run "zstd -dc $file | (VM) docker load, docker run knoll/$kind:$imgver (desktop: xdotool --version, ffmpeg -version; shell: the entrypoint), docker image rm"
		return
	fi
	zstd -dc "$file" | on_host 'set -eo pipefail; exec 9>/tmp/knoll-release-smoke.lock; flock 9
		ref="knoll/$1:$3"
		trap "docker image rm -f \"\$ref\" >/dev/null 2>&1 || true" EXIT
		docker load -q >/dev/null
		got="$(docker image inspect -f "{{.Os}}/{{.Architecture}}" "$ref")"
		[ "$got" = "linux/$2" ] || { echo "$ref is $got, not linux/$2" >&2; exit 1; }
		if [ "$1" = desktop ]; then
			docker run --rm --platform "linux/$2" --entrypoint xdotool "$ref" --version
			docker run --rm --platform "linux/$2" --entrypoint ffmpeg "$ref" -version | head -n 1
		else
			out="$(docker run --rm --platform "linux/$2" "$ref" sh -c "echo entrypoint-ok; uname -m")"
			echo "$out"
			grep -qx entrypoint-ok <<<"$out" || { echo "the entrypoint of $ref did not run the command" >&2; exit 1; }
		fi' "$kind" "$arch" "$imgver"
}

# build_arch ARCH SPEC... builds, copies and smoke-tests the images of one architecture on its host.
# Run it in a subshell: the EXIT trap reads host, ssh_cmd, job and builder, so they are not local.
build_arch() {
	local arch="$1" spec kind file start want got
	shift
	use_host "$arch"
	# The smoke test runs in the arm64 build VM, else in the engine of this machine when it builds
	# its own CPU here (flock: Linux).
	smoke_host="" smoke_ssh="" smoke_where=""
	if [ -n "$vm_host" ]; then
		smoke_host="$vm_host" smoke_ssh="$vm_ssh" smoke_where="the arm64 build VM"
	elif [ -z "$host" ] && [ "$arch" = "$local_arch" ] && command -v flock >/dev/null; then
		smoke_where="the Docker engine of this machine"
	fi
	job="$dir/images-$imgver-$arch"
	# A new builder for each run: no cache from an older run, so the images get the current packages.
	builder="knoll-release-images-$arch"
	# Stops this job's commands on the host (arguments "_ <job> <builder>"), its builder and its directory.
	# shellcheck disable=SC2329 # the EXIT trap calls it
	cleanup() {
		on_host 'for p in $(pgrep -f -- "_ $2 $1 "); do pkill -P "$p"; kill "$p"; done 2>/dev/null
			docker buildx rm "$1" >/dev/null 2>&1 || true; rm -rf "$2"' "$builder" "$job" </dev/null || true
	}
	trap cleanup EXIT
	trap 'exit 143' TERM INT
	log "images linux/$arch on ${host:-this machine} ($how): sending images/ of $(git rev-parse --short HEAD) to $job"
	on_host 'set -e; rm -rf "$1"; mkdir -p "$1/src" "$1/out"' "$job" </dev/null
	if [ "$dry_run" = 1 ]; then
		run git archive --format=tar HEAD images/desktop images/shell "| (on host) tar -x -C $job/src"
	else
		git archive --format=tar HEAD images/desktop images/shell | on_host 'tar -x -C "$1/src"' "$job"
	fi
	log "images linux/$arch: buildx builder $builder"
	on_host 'set -e; command -v zstd >/dev/null || { echo "zstd is missing on the build host: sudo apt-get install zstd" >&2; exit 1; }
		docker buildx rm "$1" >/dev/null 2>&1 || true
		docker buildx create --name "$1" --driver docker-container --bootstrap >/dev/null 2>&1
		have="$(docker buildx inspect "$1" | grep "^Platforms:" | tr -d " " | tr ":," "\n\n")"
		grep -qx "$2" <<<"$have" || { echo "the buildx builder cannot build $2: install QEMU binfmt (docs/releasing.md)" >&2; exit 1; }' \
		"$builder" "linux/$arch" </dev/null
	for spec in "$@"; do
		kind="${spec%/*}"
		file="$(image_file "$spec")"
		start="$(date +%s)"
		log "image $spec: build linux/$arch, export knoll/$kind:$imgver, zstd -19 into $file"
		# zstd over uncompressed layers gives a smaller file than compressed layers.
		on_host 'set -eo pipefail; cd "$1"
			if ! docker buildx build --builder "$2" --platform "linux/$4" --progress plain \
				--output "type=docker,name=knoll/$3:$5,dest=-,compression=uncompressed,force-compression=true" \
				"src/images/$3" 2>"out/$6.log" | zstd -q -19 --long=27 -T0 >"out/$6"; then
				tail -n 30 "out/$6.log" >&2; exit 1
			fi' "$job" "$builder" "$kind" "$arch" "$imgver" "$file" </dev/null
		[ "$dry_run" = 1 ] || log "image $spec: built in $(($(date +%s) - start)) s"
		log "image $spec: copy $file"
		if [ "$dry_run" = 1 ]; then
			run "(on host) cat $job/out/$file >$DIST/.build/$file"
		else
			mkdir -p "$DIST/.build"
			on_host 'cat "$1/out/$2"' "$job" "$file" </dev/null >"$DIST/.build/$file"
			want="$(on_host 'stat -c %s "$1/out/$2"; rm -f "$1/out/$2"' "$job" "$file" </dev/null)"
			got="$(wc -c <"$DIST/.build/$file" | tr -d ' ')"
			[ "$got" = "$want" ] || { echo "build-images.sh: copied $got of $want bytes of $file" >&2; exit 1; }
		fi
		if [ -n "$smoke_where" ]; then
			smoke "$kind" "$arch" "$DIST/.build/$file"
		else
			log "image $spec: no smoke test (no arm64 build VM: scripts/release-builder.sh setup; linux/$arch is not this machine)"
		fi
		run mv -f "$DIST/.build/$file" "$DIST/$file"
		[ "$dry_run" = 1 ] || log "image $spec: $got bytes, ready in $(($(date +%s) - start)) s"
	done
}

todo_amd64=()
todo_arm64=()
for spec in "${specs[@]}"; do
	if [ -s "$DIST/$(image_file "$spec")" ]; then
		log "image $spec: built before"
	elif [ "${spec#*/}" = amd64 ]; then
		todo_amd64+=("$spec")
	else
		todo_arm64+=("$spec")
	fi
done
todo=(${todo_amd64[@]+"${todo_amd64[@]}"} ${todo_arm64[@]+"${todo_arm64[@]}"})

if [ ${#todo[@]} -gt 0 ] && [ "$no_build" = 1 ]; then
	echo "build-images.sh: --no-build and $DIST has no image file for: ${todo[*]}" >&2
	exit 1
fi
if [ ${#todo[@]} -gt 0 ]; then
	[ -z "$vm_host" ] || run "$ROOT/scripts/release-builder.sh" start
	# The longest build first on each host: desktop before shell. A dry run shows one host after
	# the other. Each build_arch runs in a subshell, for its EXIT trap.
	if [ "$dry_run" = 1 ]; then
		[ ${#todo_amd64[@]} = 0 ] || (build_arch amd64 "${todo_amd64[@]}")
		[ ${#todo_arm64[@]} = 0 ] || (build_arch arm64 "${todo_arm64[@]}")
	else
		[ ${#todo_amd64[@]} = 0 ] || step_start "images linux/amd64" "$DIST/.logs/images-amd64.log" build_arch amd64 "${todo_amd64[@]}"
		[ ${#todo_arm64[@]} = 0 ] || step_start "images linux/arm64" "$DIST/.logs/images-arm64.log" build_arch arm64 "${todo_arm64[@]}"
		steps_wait || exit 1
		grep -h "^==> [0-9:]* image .*: \(built in\|.* ready in\|smoke\|no smoke\)" "$DIST"/.logs/images-*.log >&2 || true
		rmdir "$DIST/.build" 2>/dev/null || true
	fi
fi

log "images: manifest $manifest"
if [ "$dry_run" = 1 ]; then
	for spec in "${specs[@]}"; do
		run "zstd -dc $(image_file "$spec") | wc -c (image_size), check the tag knoll/${spec%/*}:$imgver"
	done
	run "write $DIST/$manifest"
	exit 0
fi
entries=""
for spec in "${specs[@]}"; do
	kind="${spec%/*}"
	file="$(image_file "$spec")"
	size="$(wc -c <"$DIST/$file" | tr -d ' ')"
	# The size of the image on an engine is close to the size of the archive without compression.
	image_size="$(zstd -dc "$DIST/$file" | wc -c | tr -d ' ')"
	tags="$(zstd -dc "$DIST/$file" | tar -xO manifest.json)"
	grep -qF "\"knoll/$kind:$imgver\"" <<<"$tags" || { echo "build-images.sh: $file has no tag knoll/$kind:$imgver" >&2; exit 1; }
	entries="$entries${entries:+,}
    {\"kind\": \"$kind\", \"os\": \"linux\", \"arch\": \"${spec#*/}\", \"file\": \"$file\", \"size\": $size, \"image_size\": $image_size}"
done
printf '{\n  "version": "%s",\n  "images": [%s\n  ]\n}\n' "$imgver" "$entries" >"$DIST/.$manifest.tmp"
mv -f "$DIST/.$manifest.tmp" "$DIST/$manifest"
log "images $imgver: ${#specs[@]} images and $manifest in $DIST"

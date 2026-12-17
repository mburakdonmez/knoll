#!/usr/bin/env bash
# Writes the Homebrew tap files of a Knoll release into a checkout of mburakdonmez/homebrew-knoll.
set -euo pipefail

usage() {
	cat <<'EOF'
Usage: packaging/homebrew/generate.sh [--public] [--sums FILE] [--out DIR] <version>

Writes Formula/knoll.rb (CLI), Casks/knoll.rb (desktop app), README.md and LICENSE (Apache-2.0,
the same as Knoll) into DIR (default: the current directory). The checksums come from the
SHA256SUMS of the release.

  --public     plain release download URLs, for a public repository.
               Default: GitHub API asset URLs with the download strategy in lib/ (private repository).
  --sums FILE  SHA256SUMS of the release (default: download it from the GitHub release with gh)
  --out DIR    the tap checkout to write to
EOF
}

die() {
	printf 'generate.sh: %s\n' "$*" >&2
	exit 1
}

here="$(cd "$(dirname "$0")" && pwd)"
REPO="mburakdonmez/knoll"
STRATEGY="GitHubPrivateReleaseDownloadStrategy"
STRATEGY_FILE="github_private_release_download_strategy.rb"

public=0
sums=""
out="."
version=""
while [ $# -gt 0 ]; do
	case "$1" in
	--public) public=1 ;;
	--sums) [ $# -ge 2 ] || die "--sums needs a file"; sums="$2"; shift ;;
	--out) [ $# -ge 2 ] || die "--out needs a directory"; out="$2"; shift ;;
	-h | --help) usage; exit 0 ;;
	-*) die "unknown option $1 (see --help)" ;;
	*) version="${1#v}" ;;
	esac
	shift
done
[ -n "$version" ] || { usage >&2; exit 2; }
tag="v$version"

tmp="$(mktemp -d "${TMPDIR:-/tmp}/knoll-release-brew.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
if [ -z "$sums" ]; then
	sums="$tmp/SHA256SUMS"
	gh release download "$tag" -R "$REPO" -p SHA256SUMS -O "$sums"
fi
[ -f "$sums" ] || die "no file $sums"
if [ "$public" = 0 ]; then
	gh api "repos/$REPO/releases/tags/$tag" --jq '.assets[] | "\(.name) \(.id)"' >"$tmp/ids"
fi

sha_of() {
	local sum
	sum="$(awk -v n="$1" '{ f = $2; sub(/^\*/, "", f); if (f == n) { print $1; exit } }' "$sums")"
	[ -n "$sum" ] || die "$1 is not in $sums"
	printf '%s' "$sum"
}

# url_line ASSET INDENT [literal] prints the url stanza of an asset. Public mode: the release URL, with
# #{version} for the cask, literal for the formula (brew audit --strict: the formula scans its version from it).
url_line() {
	local id
	if [ "$public" = 1 ]; then
		local name="$1" dir="v$version" iv='#{version}'
		if [ "${3:-}" != literal ]; then
			name="${name//$version/$iv}"
			dir="v$iv"
		fi
		printf '%surl "https://github.com/%s/releases/download/%s/%s"' "$2" "$REPO" "$dir" "$name"
		return
	fi
	id="$(awk -v n="$1" '$1 == n { print $2; exit }' "$tmp/ids")"
	[ -n "$id" ] || die "release $tag has no asset $1"
	printf '%surl "https://api.github.com/repos/%s/releases/assets/%s",\n' "$2" "$REPO" "$id"
	printf '%s    using: %s' "$2" "$STRATEGY"
}

require=""
[ "$public" = 1 ] || require="require_relative \"../lib/${STRATEGY_FILE%.rb}\"

"
# The formula needs a version line only with the API URLs of the private mode, which have no version.
version_line=""
[ "$public" = 1 ] || version_line="  version \"$version\"
"
livecheck=""
[ "$public" = 0 ] || livecheck="
  livecheck do
    url :url
    strategy :github_latest
  end
"

formula="$(cat "$here/formula.rb.in")"
formula="${formula//@REQUIRE@/$require}"
formula="${formula//@VERSION_LINE@$'\n'/$version_line}"
for target in darwin_arm64 darwin_amd64 linux_arm64 linux_amd64; do
	asset="knoll_${version}_${target}.tar.gz"
	key="$(tr '[:lower:]' '[:upper:]' <<<"$target")"
	formula="${formula//@URL_$key@/$(url_line "$asset" "      " literal)}"
	formula="${formula//@SHA_$key@/$(sha_of "$asset")}"
done

dmg="Knoll-$version-macos-universal.dmg"
cask="$(cat "$here/cask.rb.in")"
cask="${cask//@REQUIRE@/$require}"
cask="${cask//@VERSION@/$version}"
cask="${cask//@URL_DMG@/$(url_line "$dmg" "  ")}"
cask="${cask//@SHA_DMG@/$(sha_of "$dmg")}"
cask="${cask//@LIVECHECK@$'\n'/$livecheck}"

mkdir -p "$out/Formula" "$out/Casks"
printf '%s\n' "$formula" >"$out/Formula/knoll.rb"
printf '%s\n' "$cask" >"$out/Casks/knoll.rb"
cp "$here/../../LICENSE" "$out/LICENSE"
if [ "$public" = 1 ]; then
	rm -f "$out/lib/$STRATEGY_FILE"
	rmdir "$out/lib" 2>/dev/null || true
else
	mkdir -p "$out/lib"
	cp "$here/$STRATEGY_FILE" "$out/lib/$STRATEGY_FILE"
fi

{
	cat <<'EOF'
# Homebrew tap for Knoll

[Knoll](https://github.com/mburakdonmez/knoll) runs isolated Linux desktops and shells, called dens, for people and AI agents.

EOF
	if [ "$public" = 0 ]; then
		cat <<'EOF'
This tap downloads Knoll through the GitHub API with a token. Homebrew needs a GitHub token that can read the Knoll repository, and git must be able to sign in to GitHub to clone this tap (for example after `gh auth setup-git`).

```sh
export HOMEBREW_GITHUB_API_TOKEN=<GitHub token>   # for example $(gh auth token)
```

EOF
	fi
	cat <<'EOF'
| Command | Installs |
|---|---|
| `brew tap mburakdonmez/knoll` | This tap |
| `brew trust mburakdonmez/knoll` | Once: Homebrew asks you to trust a third-party tap |
| `brew install --formula mburakdonmez/knoll/knoll` | The `knoll` CLI and server (macOS, Linux) |
| `brew install --cask mburakdonmez/knoll/knoll` | The Knoll desktop app (macOS) |

`brew uninstall` keeps your data in `~/.knoll`. `brew uninstall --zap --cask knoll` also deletes it.

The files come from `packaging/homebrew/generate.sh` in the Knoll repository. Do not edit them here. They are under the Apache License 2.0, the same as Knoll: see [LICENSE](LICENSE).
EOF
} >"$out/README.md"
printf 'wrote %s/Formula/knoll.rb, %s/Casks/knoll.rb and %s/LICENSE for %s (%s)\n' "$out" "$out" "$out" "$tag" \
	"$([ "$public" = 1 ] && echo "public URLs" || echo "private: GitHub API URLs")" >&2

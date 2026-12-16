#!/usr/bin/env bash
# Prints the CHANGELOG.md section "## [<version>]" as release notes. Usage: scripts/release-notes.sh 0.2.0
set -euo pipefail

version="${1:?usage: release-notes.sh <version>}"
version="${version#v}"
notes="$(awk -v head="## [$version]" '
	/^## / { if (on) exit; on = index($0, head) == 1; next }
	/^\[[^]]+\]: / { if (on) exit }
	on { print }
' "$(dirname "$0")/../CHANGELOG.md" | sed -e '/./,$!d')"
if [ -z "$notes" ]; then
	echo "CHANGELOG.md has no section \"## [$version]\"" >&2
	exit 1
fi
printf '%s\n' "$notes"

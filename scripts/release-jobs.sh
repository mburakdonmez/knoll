#!/usr/bin/env bash
# Stops the job dry-run of the workflow release when a job of the run did not pass (docs/releasing.md, When a job fails).
# needs.<job>.result is one value for a whole matrix, and it can hide a job that got no runner (issue #85).
set -euo pipefail

usage() {
	cat <<'EOF'
Usage: scripts/release-jobs.sh build|reuse

Reads the jobs of this attempt of the workflow run from the GitHub API. It stops when a job is
missing, or is not completed with the conclusion "success". The jobs dry-run and release are not
examined. The argument is the images decision of the job prepare: with "reuse", the job images
must be skipped. With "build", its two jobs must pass.

Environment: GITHUB_REPOSITORY, GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT (GitHub sets them), and
GH_TOKEN with the permission "actions: read".
EOF
}

die() {
	printf 'release-jobs.sh: %s\n' "$*" >&2
	exit 1
}

# The jobs of release.yml and ci.yml, with the names that GitHub shows. A job that is not in this list must pass too.
needed=(
	prepare
	"checks / test" "checks / desktop-windows"
	"checks / install-test (ubuntu-24.04)" "checks / install-test (ubuntu-24.04-arm)"
	"checks / install-test (macos-15)" "checks / install-test (windows-2025)"
	ui cli
	"install-test (ubuntu-24.04)" "install-test (ubuntu-24.04-arm)"
	"install-test (macos-15)" "install-test (windows-2025)"
	macos windows linux
)
images="${1:-}"
case "$images" in
reuse) needed+=(images) ;;
build) needed+=("images (amd64, ubuntu-24.04)" "images (arm64, ubuntu-24.04-arm)") ;;
-h | --help) usage; exit 0 ;;
*) usage >&2; exit 2 ;;
esac
jobs_path="repos/${GITHUB_REPOSITORY:?}/actions/runs/${GITHUB_RUN_ID:?}/attempts/${GITHUB_RUN_ATTEMPT:?}/jobs?per_page=100"

# look reads the jobs one time. It sets refused to the jobs that did not pass, and unclear to what a delay can cause.
look() {
	local list kind name status conclusion steps count=0 total=0 names="|" job
	refused="" unclear=""
	if ! list="$(gh api --paginate "$jobs_path" --jq '"total\t\(.total_count)",
		(.jobs[] | ["job", .name, .status, (.conclusion // "no conclusion"), (.steps | length)] | @tsv)')"; then
		unclear=$'\n  the GitHub API gave no list of the jobs (see the error above)'
		return
	fi
	while IFS=$'\t' read -r kind name status conclusion steps; do
		case "$kind" in
		total) total="$name"; continue ;;
		job) count=$((count + 1)) ;;
		*) continue ;;
		esac
		names="$names$name|"
		case "$name" in dry-run | release) continue ;; esac
		if [ "$status" != completed ]; then
			unclear="$unclear"$'\n'"  $name: not completed ($status)"
		elif [ "$conclusion" = success ] || [ "$name $conclusion $images" = "images skipped reuse" ]; then
			:
		elif [ "$conclusion $steps" = "cancelled 0" ]; then
			refused="$refused"$'\n'"  $name: cancelled, with no steps: the job got no runner, or it was cancelled before its start"
		else
			refused="$refused"$'\n'"  $name: $conclusion"
		fi
	done <<<"$list"
	[ "$count" = "$total" ] || unclear="$unclear"$'\n'"  the GitHub API gave $count of $total jobs"
	for job in "${needed[@]}"; do
		case "$names" in *"|$job|"*) ;; *) unclear="$unclear"$'\n'"  $job: not in the list" ;; esac
	done
}

for try in 1 2 3 4 5 6; do
	look
	[ -z "$refused" ] || die "these jobs of the run did not pass, so the release stops before the approval:$refused
To continue, select \"Re-run failed jobs\" in the run. It starts a job that got no runner again, and then this check.
When a job failed again or was skipped, read its log, correct the cause and start a new run."
	if [ -z "$unclear" ]; then
		printf 'release-jobs.sh: each job before the job dry-run passed (attempt %s, images: %s)\n' "$GITHUB_RUN_ATTEMPT" "$images" >&2
		exit 0
	fi
	[ "$try" = 6 ] || sleep 10
done
die "after 50 seconds, the list of the jobs of the run is not complete, so the release stops before the approval:$unclear
Look at the jobs of the run.
- When each job passed, select \"Re-run failed jobs\". It starts this check again.
- When a job still runs, add it to \"needs\" and \"if\" of the jobs dry-run and release in release.yml.
- When a job has a new name or is removed, change the list \"needed\" in scripts/release-jobs.sh."

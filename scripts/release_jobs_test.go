package scripts

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// runJob is a job of GET /repos/{owner}/{repo}/actions/runs/{id}/attempts/{n}/jobs, with the fields that matter here.
type runJob struct {
	Name       string   `json:"name"`
	Status     string   `json:"status"`
	Conclusion *string  `json:"conclusion"`
	Steps      []string `json:"steps"`
}

func job(name, conclusion string, steps int) runJob {
	j := runJob{Name: name, Status: "completed", Conclusion: &conclusion, Steps: []string{}}
	for i := range steps {
		j.Steps = append(j.Steps, fmt.Sprint("step ", i+1))
	}
	return j
}

// running is a job that is not completed: the API gives no conclusion.
func running(name, status string) runJob {
	return runJob{Name: name, Status: status, Steps: []string{}}
}

// passedRun is the list that dry-run gets when each job passed. The names and the order are those of a real run.
func passedRun(images ...runJob) []runJob {
	var jobs []runJob
	for _, name := range []string{
		"prepare", "checks / test", "checks / install-test (windows-2025)", "checks / desktop-windows",
		"checks / install-test (ubuntu-24.04)", "checks / install-test (macos-15)", "checks / install-test (ubuntu-24.04-arm)",
		"ui", "linux", "cli", "windows", "macos",
		"install-test (ubuntu-24.04-arm)", "install-test (macos-15)", "install-test (ubuntu-24.04)", "install-test (windows-2025)",
	} {
		jobs = append(jobs, job(name, "success", 7))
	}
	if images == nil {
		images = []runJob{job("images", "skipped", 0)}
	}
	return append(append(jobs, images...), running("dry-run", "in_progress"))
}

// with is jobs with the job of the same name replaced by j, or with j added.
func with(jobs []runJob, j runJob) []runJob {
	for i := range jobs {
		if jobs[i].Name == j.Name {
			jobs[i] = j
			return jobs
		}
	}
	return append(jobs, j)
}

// without is jobs without the job name.
func without(jobs []runJob, name string) []runJob {
	var out []runJob
	for _, j := range jobs {
		if j.Name != name {
			out = append(out, j)
		}
	}
	return out
}

// page is an answer of the API.
func page(t *testing.T, total int, jobs []runJob) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"total_count": total, "jobs": jobs})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fakeJobsGh is a gh for "api --paginate PATH --jq FILTER": call N gives the pages $FAKE_JOBS/N/*.json, else the last
// answer again. An answer without a page fails, as gh does for an HTTP error.
const fakeJobsGh = `#!/bin/bash
n=$(($(cat "$FAKE_JOBS/calls" 2>/dev/null || echo 0) + 1))
echo "$n" >"$FAKE_JOBS/calls"
echo "$*" >"$FAKE_JOBS/args"
[ "$1 $2 $4" = "api --paginate --jq" ] || { echo "fake gh: $*" >&2; exit 2; }
while [ "$n" -gt 1 ] && [ ! -d "$FAKE_JOBS/$n" ]; do n=$((n - 1)); done
for p in "$FAKE_JOBS/$n"/*.json; do
	[ -f "$p" ] || { echo "gh: Server Error (HTTP 502)" >&2; exit 1; }
	jq -r "$5" "$p" || exit 1
done
`

// runReleaseJobs runs release-jobs.sh with the answers of the API: the pages of each call. It returns the output, whether
// the check passed, the number of calls and the arguments of the last call.
func runReleaseJobs(t *testing.T, images string, answers [][]string) (out string, passed bool, calls, args string) {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("the release scripts run on macOS and Linux")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	dir := t.TempDir()
	for i, pages := range answers {
		if err := os.MkdirAll(filepath.Join(dir, fmt.Sprint(i+1)), 0o755); err != nil {
			t.Fatal(err)
		}
		for k, p := range pages {
			write(t, filepath.Join(dir, fmt.Sprint(i+1), fmt.Sprintf("%d.json", k+1)), p)
		}
	}
	bin := filepath.Join(dir, "bin")
	for name, body := range map[string]string{"gh": fakeJobsGh, "sleep": "#!/bin/sh\n"} {
		write(t, filepath.Join(bin, name), body)
		if err := os.Chmod(filepath.Join(bin, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "release-jobs.sh", images)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "FAKE_JOBS="+dir,
		"GITHUB_REPOSITORY=owner/knoll", "GITHUB_RUN_ID=42", "GITHUB_RUN_ATTEMPT=2")
	b, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		t.Fatalf("release-jobs.sh: %v, want exit 0 or 1\n%s", err, b)
	}
	n, _ := os.ReadFile(filepath.Join(dir, "calls"))
	a, _ := os.ReadFile(filepath.Join(dir, "args"))
	return string(b), err == nil, strings.TrimSpace(string(n)), string(a)
}

// TestReleaseJobs: the job dry-run stops when a job before it did not run or did not pass. So the job release, which
// needs dry-run, does not ask for the approval (issue #85).
func TestReleaseJobs(t *testing.T) {
	noRunner := func(name string) runJob { return job(name, "cancelled", 0) }
	const noRunnerText = ": cancelled, with no steps: the job got no runner"
	built := func() []runJob {
		return passedRun(job("images (amd64, ubuntu-24.04)", "success", 9), job("images (arm64, ubuntu-24.04-arm)", "success", 9))
	}
	list := func(jobs []runJob) []string { return []string{page(t, len(jobs), jobs)} }
	for _, tc := range []struct {
		name    string
		images  string
		answers [][]string // the pages of each call
		calls   int
		want    []string // parts of the output; nil: the check passes
	}{
		{name: "each job passed", images: "reuse", answers: [][]string{list(passedRun())}, calls: 1},
		{name: "attempt 2 of the real run, at its end", images: "reuse", calls: 1,
			answers: [][]string{list(append(with(passedRun(), job("dry-run", "success", 16)), job("release", "skipped", 0)))}},
		{name: "a release job of an earlier attempt that failed", images: "reuse", calls: 1,
			answers: [][]string{list(append(passedRun(), job("release", "failure", 9)))}},
		{name: "images built", images: "build", answers: [][]string{list(built())}, calls: 1},
		{name: "two pages", images: "reuse", calls: 1,
			answers: [][]string{{page(t, 18, passedRun()[:10]), page(t, 18, passedRun()[10:])}}},

		{name: "attempt 1 of the real run", images: "reuse", calls: 1,
			answers: [][]string{list(with(with(passedRun(), noRunner("checks / install-test (macos-15)")), noRunner("install-test (macos-15)")))},
			want:    []string{"\n  checks / install-test (macos-15)" + noRunnerText, "\n  install-test (macos-15)" + noRunnerText, "Re-run failed jobs"}},
		{name: "a job was cancelled while it ran", images: "reuse", calls: 1,
			answers: [][]string{list(with(passedRun(), job("macos", "cancelled", 4)))}, want: []string{"\n  macos: cancelled\n"}},
		{name: "a job failed", images: "reuse", calls: 1,
			answers: [][]string{list(with(passedRun(), job("checks / test", "failure", 12)))}, want: []string{"\n  checks / test: failure\n"}},
		{name: "a job of checks is skipped", images: "reuse", calls: 1,
			answers: [][]string{list(with(passedRun(), job("checks / desktop-windows", "skipped", 0)))}, want: []string{"\n  checks / desktop-windows: skipped\n"}},
		{name: "a conclusion that GitHub does not document", images: "reuse", calls: 1,
			answers: [][]string{list(with(passedRun(), job("windows", "abandoned", 0)))}, want: []string{"\n  windows: abandoned\n"}},
		{name: "completed without a conclusion", images: "reuse", calls: 1,
			answers: [][]string{list(with(passedRun(), running("windows", "completed")))}, want: []string{"\n  windows: no conclusion\n"}},
		{name: "a new job that failed", images: "reuse", calls: 1,
			answers: [][]string{list(append(passedRun(), job("sbom", "failure", 3)))}, want: []string{"\n  sbom: failure\n"}},
		{name: "a new matrix job with the name release", images: "reuse", calls: 1,
			answers: [][]string{list(append(passedRun(), job("release (arm64)", "failure", 3)))}, want: []string{"\n  release (arm64): failure\n"}},
		{name: "images skipped, but they must be built", images: "build", calls: 1,
			answers: [][]string{list(passedRun())}, want: []string{"\n  images: skipped\n"}},
		{name: "an images job got no runner", images: "build", calls: 1,
			answers: [][]string{list(with(built(), noRunner("images (arm64, ubuntu-24.04-arm)")))}, want: []string{"\n  images (arm64, ubuntu-24.04-arm)" + noRunnerText}},
		{name: "one images job is not in the list", images: "build", calls: 6,
			answers: [][]string{list(without(built(), "images (arm64, ubuntu-24.04-arm)"))}, want: []string{"\n  images (arm64, ubuntu-24.04-arm): not in the list\n"}},
		{name: "a job is not in the list", images: "reuse", calls: 6,
			answers: [][]string{list(without(passedRun(), "linux"))}, want: []string{"\n  linux: not in the list\n"}},
		{name: "one job of a matrix is not in the list", images: "reuse", calls: 6,
			answers: [][]string{list(without(passedRun(), "checks / install-test (macos-15)"))}, want: []string{"\n  checks / install-test (macos-15): not in the list\n"}},
		{name: "a job is not in the list, but one of checks with the same end is", images: "reuse", calls: 6,
			answers: [][]string{list(without(passedRun(), "install-test (macos-15)"))}, want: []string{"\n  install-test (macos-15): not in the list\n"}},
		{name: "a short list", images: "reuse", calls: 6,
			answers: [][]string{{page(t, 19, passedRun())}}, want: []string{"\n  the GitHub API gave 18 of 19 jobs\n"}},
		{name: "an empty list", images: "reuse", calls: 6,
			answers: [][]string{{page(t, 0, []runJob{})}}, want: []string{"\n  prepare: not in the list\n", "\n  linux: not in the list\n"}},
		{name: "an API error", images: "reuse", calls: 6,
			answers: [][]string{{}}, want: []string{"HTTP 502", "\n  the GitHub API gave no list of the jobs"}},
		{name: "an API error, then the list", images: "reuse", calls: 2,
			answers: [][]string{{}, list(passedRun())}},
		{name: "a job in progress", images: "reuse", calls: 6,
			answers: [][]string{list(append(passedRun(), running("sbom", "in_progress")))}, want: []string{"\n  sbom: not completed (in_progress)\n"}},
		{name: "a job in progress, then passed", images: "reuse", calls: 3,
			answers: [][]string{list(with(passedRun(), running("linux", "in_progress"))), list(with(passedRun(), running("linux", "in_progress"))), list(passedRun())}},
		{name: "a job in progress, then failed", images: "reuse", calls: 2,
			answers: [][]string{list(with(passedRun(), running("linux", "in_progress"))), list(with(passedRun(), job("linux", "failure", 5)))}, want: []string{"\n  linux: failure\n"}},
		{name: "a job in progress and a job that failed", images: "reuse", calls: 1,
			answers: [][]string{list(with(with(passedRun(), running("linux", "in_progress")), job("cli", "failure", 5)))}, want: []string{"\n  cli: failure\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, passed, calls, args := runReleaseJobs(t, tc.images, tc.answers)
			if passed != (tc.want == nil) {
				t.Fatalf("passed %v, want %v:\n%s", passed, tc.want == nil, out)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("no %q in the output:\n%s", w, out)
				}
			}
			if calls != fmt.Sprint(tc.calls) {
				t.Errorf("%s calls of the API, want %d:\n%s", calls, tc.calls, out)
			}
			if !strings.Contains(args, "repos/owner/knoll/actions/runs/42/attempts/2/jobs") {
				t.Errorf("gh %s, want the jobs of attempt 2 of run 42", args)
			}
		})
	}
}

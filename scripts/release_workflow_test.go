package scripts

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// workflowJob is a job of a workflow file, with the fields that matter here.
type workflowJob struct {
	Name     string
	Needs    yaml.Node
	If       string
	Uses     string
	Strategy struct{ Matrix yaml.Node }
	Steps    []map[string]any
	Continue any `yaml:"continue-on-error"`
}

type workflowJobs map[string]workflowJob

func readWorkflow(t *testing.T, name string) workflowJobs {
	t.Helper()
	b, err := os.ReadFile("../.github/workflows/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var w struct{ Jobs workflowJobs }
	if err := yaml.Unmarshal(b, &w); err != nil || len(w.Jobs) == 0 {
		t.Fatalf("%s: %d jobs, %v", name, len(w.Jobs), err)
	}
	return w.Jobs
}

// needs are the jobs in "needs" of the job id: one name or a list.
func (w workflowJobs) needs(id string) []string {
	n := w[id].Needs
	if n.Kind == yaml.ScalarNode {
		return []string{n.Value}
	}
	var ids []string
	for _, c := range n.Content {
		ids = append(ids, c.Value)
	}
	return ids
}

// before are the jobs that the job id needs, direct or through another job. With strict, a job with its own "if" passes
// nothing on: it can be skipped, or run after a failure.
func (w workflowJobs) before(id string, strict bool) map[string]bool {
	seen := map[string]bool{}
	var walk func(string)
	walk = func(id string) {
		for _, n := range w.needs(id) {
			if !seen[n] {
				seen[n] = true
				if !strict || w[n].If == "" {
					walk(n)
				}
			}
		}
	}
	walk(id)
	return seen
}

// names are the names that GitHub shows for the job id. ci has the jobs of the workflow ci.yml.
func (w workflowJobs) names(t *testing.T, id string, ci workflowJobs) []string {
	t.Helper()
	j, base := w[id], id
	if j.Name != "" {
		base = j.Name
	}
	m := j.Strategy.Matrix
	switch {
	case strings.Contains(base, "${{"):
		t.Fatalf("job %s: this test does not know the names that %q gives: extend it", id, base)
	case j.Uses == "./.github/workflows/ci.yml" && ci != nil && m.Kind == 0:
		var names []string
		for sub := range ci {
			for _, n := range ci.names(t, sub, nil) {
				names = append(names, base+" / "+n)
			}
		}
		return names
	case j.Uses != "":
		t.Fatalf("job %s: this test does not know the jobs of %s: extend it", id, j.Uses)
	case m.Kind == 0:
		return []string{base}
	case len(m.Content) != 2 || m.Content[1].Kind != yaml.SequenceNode:
		t.Fatalf("job %s: this test knows only a matrix with one list: extend it", id)
	}
	var names []string
	for _, v := range m.Content[1].Content {
		values := []string{v.Value}
		if m.Content[0].Value == "include" {
			values = nil
			for i := 1; i < len(v.Content); i += 2 {
				values = append(values, v.Content[i].Value)
			}
		}
		names = append(names, base+" ("+strings.Join(values, ", ")+")")
	}
	return names
}

// TestReleaseWorkflow: release.yml, ci.yml and the list of release-jobs.sh agree, so that no job can fail or be skipped
// before the approval request without a stop (issue #85).
func TestReleaseWorkflow(t *testing.T) {
	const imagesPassed = "(needs.images.result == 'success' || (needs.images.result == 'skipped' && needs.prepare.outputs.images == 'reuse'))"
	w, ci := readWorkflow(t, "release.yml"), readWorkflow(t, "ci.yml")

	needed := map[string][]string{}
	beforeRelease, beforeDryRun := w.before("release", true), w.before("dry-run", true)
	for id := range w {
		if id != "release" && !beforeRelease[id] {
			t.Errorf("the job release does not need the job %s", id)
		}
		names := w.names(t, id, ci)
		if id == "release" || id == "dry-run" {
			if !slices.Equal(names, []string{id}) {
				t.Errorf("GitHub shows the job %s as %q: release-jobs.sh knows it only as %s", id, names, id)
			}
			continue
		}
		if slices.Contains(names, "release") || slices.Contains(names, "dry-run") {
			t.Errorf("the job %s has the name %q: release-jobs.sh does not examine it", id, names)
		}
		if w.before(id, false)["dry-run"] {
			continue // release-jobs.sh cannot see a job that starts after dry-run
		}
		if !beforeDryRun[id] {
			t.Errorf("the job dry-run does not need the job %s", id)
		}
		needed["build"] = append(needed["build"], names...)
		if id == "images" {
			names = []string{"images"} // GitHub does not expand the matrix of a skipped job
		}
		needed["reuse"] = append(needed["reuse"], names...)
	}

	// With continue-on-error, a job or a step that failed counts as passed.
	for file, jobs := range map[string]workflowJobs{"release.yml": w, "ci.yml": ci} {
		for id, j := range jobs {
			if j.Continue != nil || slices.ContainsFunc(j.Steps, func(s map[string]any) bool { return s["continue-on-error"] != nil }) {
				t.Errorf("the job %s of %s has continue-on-error", id, file)
			}
		}
	}

	// The first command of dry-run is the check of the jobs, with no other field: no "if", no other shell.
	check := map[string]any{
		"name": "each job of the run passed",
		"env":  map[string]any{"IMAGES": "${{ needs.prepare.outputs.images }}"},
		"run":  `scripts/release-jobs.sh "$IMAGES"`,
	}
	steps := w["dry-run"].Steps
	first := slices.IndexFunc(steps, func(s map[string]any) bool { return s["run"] != nil })
	if first < 0 || !reflect.DeepEqual(steps[first], check) {
		t.Errorf("the first step with run of the job dry-run (index %d) is not %v: %v", first, check, steps)
	}

	for _, id := range []string{"dry-run", "release"} {
		cond := strings.Join(strings.Fields(w[id].If), " ")
		terms := strings.Split(strings.Replace(cond, imagesPassed, "images", 1), " && ")
		want := []string{"!cancelled()", "!contains(needs.*.result, 'failure')", "!contains(needs.*.result, 'cancelled')"}
		if id == "release" {
			want = append(want, "!inputs.dry_run", "github.ref == 'refs/heads/main'")
		}
		for _, n := range w.needs(id) {
			if n == "images" {
				want = append(want, "images")
			} else {
				want = append(want, "needs."+n+".result == 'success'")
			}
		}
		slices.Sort(terms)
		slices.Sort(want)
		if !slices.Equal(terms, want) {
			t.Errorf("the condition of the job %s has the terms\n%q\nwant\n%q", id, terms, want)
		}
	}

	for images, want := range needed {
		// With an empty list of the API, release-jobs.sh names each job that it needs.
		out, _, _, _ := runReleaseJobs(t, images, [][]string{{page(t, 0, []runJob{})}})
		var got []string
		for _, l := range strings.Split(out, "\n") {
			if name, ok := strings.CutSuffix(l, ": not in the list"); ok {
				got = append(got, strings.TrimPrefix(name, "  "))
			}
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("images %s: release-jobs.sh needs\n%q\nthe workflow files have\n%q", images, got, want)
		}
	}
}

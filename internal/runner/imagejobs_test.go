package runner

import (
	"slices"
	"testing"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// The output of the classic builder: the job made only the layers that did not come from the cache, and the base image
// only when it downloaded it.
func TestJobOutput(t *testing.T) {
	const base, cached, one, two = "ba5e00000000", "cac4ed000000", "111111111111", "222222222222"
	steps := []string{
		"---> " + base,
		"Step 2/5 : ARG KIND=shell",
		"---> " + base, // a step that makes no layer
		"Step 3/5 : ENV A=b",
		"---> Using cache",
		"---> " + cached,
		"Step 4/5 : RUN apt-get update",
		"---> Running in 5e5e5e5e5e5e",
		"Get:1 http://archive.example.com noble InRelease",
		"---> Removed intermediate container 5e5e5e5e5e5e",
		"---> " + one,
		"Step 5/5 : COPY a /a",
		"---> " + two,
		"Successfully built " + two,
	}
	from := "Step 1/5 : FROM ubuntu:24.04@sha256:ba5e"
	for _, tc := range []struct {
		name  string
		lines []string
		want  []string
	}{
		{"base image was there", append([]string{from}, steps...), []string{one, two}},
		{"base image is up to date", append([]string{from, "Status: Image is up to date for ubuntu:24.04@sha256:ba5e"}, steps...), []string{one, two}},
		{"base image downloaded", append([]string{from, "Status: Downloaded newer image for ubuntu:24.04@sha256:ba5e"}, steps...), []string{base, one, two}},
		{"load", []string{"Loaded image: knoll/shell:1", "Loaded image ID: sha256:" + one}, []string{one}},
	} {
		var out jobOutput
		out.add(backend.ImageProgress{ID: "a1b2c3d4e5f6", Status: "Pull complete"})
		for _, l := range tc.lines {
			out.add(backend.ImageProgress{Status: l})
		}
		if !slices.Equal(out.images, tc.want) {
			t.Errorf("%s: images %v, want %v", tc.name, out.images, tc.want)
		}
		if tc.name != "load" && !slices.Equal(out.steps, []string{"5e5e5e5e5e5e"}) {
			t.Errorf("%s: step containers %v", tc.name, out.steps)
		}
	}
}

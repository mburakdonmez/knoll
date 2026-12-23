package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// TestNoTokenShare: the hub has no route that sends its GitHub token to a node or a relay host. An old
// client that calls one gets a 404 with a message, and nothing reaches the node.
func TestNoTokenShare(t *testing.T) {
	e := newEnv(t)
	fr := newFakeRelay(t, "s1", map[string][]string{"t1": {"n1"}})
	e.addProfile("p1", fr, "s1")
	for _, path := range []string{
		"/api/v1/nodes/" + NodeRef("p1", "t1", "n1") + "/update-token/share",
		"/api/v1/nodes/local1/update-token/share",
		"/api/v1/profiles/p1/update-token/share",
	} {
		if code, body := e.do("POST", path, nil, nil); code != 404 || !strings.Contains(body, "no such endpoint") {
			t.Errorf("POST %s = %d %s", path, code, body)
		}
	}
}

// noReleases is a hub that knows no release.
type noReleases struct{}

func (noReleases) Latest(context.Context) model.LatestReleases { return model.LatestReleases{} }
func (noReleases) Files(context.Context, string) (ReleaseFiles, error) {
	return nil, errors.New("no release")
}

// A v0.3.1 node restarts during an image job. The hub refuses its upgrade in place of the node, for every client, and
// waits like a newer node: at most 6 hours from its first refusal. Without a blocking job the upgrade goes on, and the
// hub does not read the jobs of a node with update_waits.
func TestHubRefusesUpgradeOfOldNodeWithJob(t *testing.T) {
	older := slices.DeleteFunc(model.NodeFeatures(), func(f string) bool { return f == model.FeatureUpdateWaits })
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d) }
	build := model.Job{ID: "job_1", Kind: model.JobImageBuild, Title: "Build Desktop image", State: model.JobRunning, CreatedAt: time.Now()}
	clone := model.Job{ID: "job_2", Kind: model.JobDenClone, Title: "Clone dev to dev-copy", DenID: "b1", State: model.JobRunning, CreatedAt: time.Now()}
	stuck, record := build, build
	stuck.CreatedAt = ago(7 * time.Hour)
	record.Kind = model.JobRecording
	waited := jobs.UpdateWait{From: "0.3.1", First: ago(7 * time.Hour), Last: ago(time.Hour)}
	waits := jobs.UpdateWait{From: "0.3.1", First: ago(4*time.Hour + 30*time.Minute), Last: ago(time.Hour)}
	for _, tt := range []struct {
		name        string
		method      string
		features    []string
		jobs        []model.Job // nil: the node does not answer
		wait        jobs.UpdateWait
		code, reads int
		text        string
	}{
		{"old node with a build", "", older, []model.Job{record, build}, jobs.UpdateWait{}, 409, 1, `The job "Build Desktop image" runs`},
		{"old node with a clone", "", older, []model.Job{clone}, jobs.UpdateWait{}, 409, 1, "A den clone runs"},
		{"old node with a new job during the wait", "", older, []model.Job{build}, waits, 409, 1, "at most 1 hour 30 minutes"},
		{"old node with a new job after the wait", "", older, []model.Job{build}, waited, 202, 1, ""},
		{"old node with a stuck build", "", older, []model.Job{stuck}, jobs.UpdateWait{}, 202, 1, ""},
		{"old node without a job", "", older, []model.Job{}, jobs.UpdateWait{}, 202, 1, ""},
		{"old node that does not list its jobs", "", older, nil, jobs.UpdateWait{}, 202, 1, ""},
		{"new node", "", model.NodeFeatures(), []model.Job{build}, jobs.UpdateWait{}, 202, 0, ""},
		{"old node in a container with a build", model.UpdateMethodImage, older, []model.Job{build}, jobs.UpdateWait{}, 202, 0, ""},
		{"old node without an update method with a build", model.UpdateMethodNone, older, []model.Job{build}, jobs.UpdateWait{}, 202, 0, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.b.releases = noReleases{}
			nodeRef := NodeRef("p1", "t1", "n1")
			if !tt.wait.First.IsZero() {
				e.h.waits[nodeRef] = tt.wait
			}
			fr := newFakeRelay(t, "s1", map[string][]string{"t1": {"n1"}})
			reads, upgrades := 0, 0 // the hub sends one request after the other
			fr.api = func(string) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "GET /api/v1/node":
						writeJSON(w, 200, model.NodeInfo{ID: "n1", Version: "0.3.1", APIFeatures: tt.features, Update: &model.UpdateStatus{Current: "0.3.1", Latest: "0.3.2", Method: tt.method}})
					case "GET /api/v1/jobs":
						reads++
						if tt.jobs == nil {
							http.NotFound(w, r)
							return
						}
						writeJSON(w, 200, tt.jobs)
					case "POST /api/v1/upgrade":
						upgrades++
						writeJSON(w, 202, model.UpgradeResponse{})
					default:
						http.NotFound(w, r)
					}
				})
			}
			e.addProfile("p1", fr, "s1")
			code, body := e.do("POST", "/api/v1/nodes/"+nodeRef+"/api/v1/upgrade", nil, nil)
			if code != tt.code || reads != tt.reads || (upgrades == 1) != (code == 202) {
				t.Fatalf("upgrade = %d %s, %d job reads, %d upgrades", code, body, reads, upgrades)
			}
			var eb model.ErrorBody
			json.Unmarshal([]byte(body), &eb)
			if code == 409 && (eb.Error.Code != model.ErrConflict || !strings.Contains(eb.Error.Message, tt.text) || strings.Contains(body, "dev-copy")) {
				t.Fatalf("refusal %s", body)
			}
			// The node list tells the end of the wait, as a newer node does.
			n := model.NodeSummary{Ref: nodeRef, Version: "0.3.1", Update: &model.UpdateStatus{}}
			e.h.showWait(&n)
			if waits := code == 409 || !tt.wait.First.IsZero(); (n.Update.WaitsUntil != nil) != waits {
				t.Fatalf("waits until %v, want a time: %v", n.Update.WaitsUntil, waits)
			}
			n.Version, n.Update.WaitsUntil = "0.3.2", nil
			if e.h.showWait(&n); n.Update.WaitsUntil != nil {
				t.Fatal("the upgraded node still waits")
			}
		})
	}
}

package hub

import (
	"strings"
	"testing"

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

// A target whose install waits for a job stays ready with the reason: an upgrade of all ends it as failed.
func TestStatusDoneReadyWithError(t *testing.T) {
	target := model.UpgradeAllTarget{To: "0.3.2"}
	st := model.UpdateStatus{Current: "0.3.1", State: model.UpdateReady}
	if done, err := statusDone(st, target, "", func(*model.Progress) {}); done || err != nil {
		t.Fatalf("ready without an error: %v %v", done, err)
	}
	st.Error = `The job "Build Desktop image" runs`
	if done, err := statusDone(st, target, "", func(*model.Progress) {}); done || err == nil || err.Error() != st.Error {
		t.Fatalf("ready with an error: %v %v", done, err)
	}
}

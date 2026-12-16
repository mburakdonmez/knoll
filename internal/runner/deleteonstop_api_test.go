package runner_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// The Node API of delete_on_stop: PATCH turns it off and on, restart keeps
// the den, stop deletes it and says so, and the activity log of the
// deleted den stays readable.
func TestDeleteOnStopAPI(t *testing.T) {
	a := newActHarness(t)
	b := a.create(model.CreateDenRequest{Kind: model.KindShell, Name: "temp", DeleteOnStop: true})
	p := "/api/v1/dens/" + b.ID
	var got model.Den
	if code := a.call("GET", p, nil, &got); code != 200 || !got.DeleteOnStop {
		t.Fatalf("get: %d %+v", code, got)
	}
	off, on := false, true
	var kept model.Den
	if code := a.call("PATCH", p, model.UpdateDenRequest{DeleteOnStop: &off}, &kept); code != 200 || kept.DeleteOnStop {
		t.Fatalf("turn off: %d %+v", code, kept)
	}
	if code := a.call("PATCH", p, model.UpdateDenRequest{DeleteOnStop: &on}, &got); code != 200 || !got.DeleteOnStop {
		t.Fatalf("turn on: %d %+v", code, got)
	}
	if e := a.events(b.ID, ""); countAction(e, "den.settings") != 2 {
		t.Fatalf("want 2 den.settings entries: %+v", e)
	}
	if code := a.call("POST", p+"/restart", nil, &got); code != 200 || got.State != model.StateRunning {
		t.Fatalf("restart: %d %+v", code, got)
	}
	a.one(b.ID, "den.restart")
	if code := a.call("POST", p+"/stop", nil, &got); code != 200 || !got.Deleted {
		t.Fatalf("stop: %d %+v", code, got)
	}
	if e := a.one(b.ID, "den.stop"); !strings.Contains(e.Text, "deleted") {
		t.Fatalf("stop entry %+v", e)
	}
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, httptest.NewRequest("GET", p, bytes.NewReader(nil)))
	var e struct{ Error model.ErrorDetail }
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	if rec.Code != 404 || !strings.Contains(e.Error.Message, "deleted when it stopped") {
		t.Fatalf("get after stop: %d %s", rec.Code, rec.Body.String())
	}
}

func countAction(events []model.ActivityEvent, action string) int {
	n := 0
	for _, e := range events {
		if e.Action == action {
			n++
		}
	}
	return n
}

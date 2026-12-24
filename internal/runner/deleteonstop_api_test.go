package runner_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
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

// The client of a delete goes away after the engine removed the container. The delete ends, and the log names the caller.
func TestDeleteWhoseClientGoesAway(t *testing.T) {
	a := newActHarness(t)
	b := a.create(model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
	p := "/api/v1/dens/" + b.ID
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner.AfterRemove(a.r, cancel)
	req := httptest.NewRequest("DELETE", p, nil).WithContext(ctx)
	req.RemoteAddr = "127.0.0.1:5000"
	req.Header.Set(model.HeaderClient, "cli")
	a.h.ServeHTTP(httptest.NewRecorder(), req)
	if ctx.Err() == nil {
		t.Fatal("the engine removed no container")
	}
	if code := a.call("GET", p, nil, nil); code != 404 {
		t.Errorf("get after the delete: %d", code)
	}
	if e := a.one(b.ID, "den.delete"); e.Result != model.ActivityOK || e.Actor.Label != "CLI (local)" {
		t.Errorf("entry %+v", e)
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

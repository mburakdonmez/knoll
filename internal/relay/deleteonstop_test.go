package relay

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// A node without feature delete_on_stop never gets a create with it, a
// PATCH of a den or a restart: it would keep the den when it stops.
func TestDeleteOnStopNeedsTheNodeFeature(t *testing.T) {
	tr := newTestRelay(t, Config{})
	owner := tr.signup("owner@example.com")
	team := tr.firstTeam(owner.Token)
	old := tr.onlineNodeWith(owner.Token, team.ID, "old", []string{model.FeatureSecrets})
	old.add(1)
	var bs []model.Den
	tr.call("GET", "/api/v1/nodes/old/api/v1/dens", owner.Token, nil, &bs)
	path := "/api/v1/nodes/old/api/v1/dens"
	on := true
	for _, rq := range []req{
		{method: "POST", path: path, token: owner.Token, in: model.CreateDenRequest{Kind: model.KindShell, DeleteOnStop: true}},
		{method: "PATCH", path: path + "/" + bs[0].ID, token: owner.Token, in: model.UpdateDenRequest{DeleteOnStop: &on}},
		{method: "POST", path: path + "/" + bs[0].ID + "/restart", token: owner.Token},
	} {
		var eb model.ErrorBody
		if code := tr.do(rq, &eb); code != 409 || eb.Error.Detail != model.DetailNeedsUpgrade {
			t.Fatalf("%s %s on an old node = %d %+v", rq.method, rq.path, code, eb.Error)
		}
	}
	old.mu.Lock()
	calls := slices.Clone(old.calls)
	old.mu.Unlock()
	if len(calls) != 0 || old.count() != 1 {
		t.Fatalf("the old node got %v and has %d dens", calls, old.count())
	}
	// A create without the flag still works.
	tr.want(201, "", req{method: "POST", path: path, token: owner.Token, in: model.CreateDenRequest{Kind: model.KindShell}})
}

// A stop that deletes the den forgets it on the relay at once; turning
// the setting on needs delete on the den, off needs manage.
func TestDeleteOnStopThroughTheRelay(t *testing.T) {
	tr := newTestRelay(t, Config{})
	owner := tr.signup("owner@example.com")
	team := tr.firstTeam(owner.Token)
	mem := tr.join(owner.Token, team.ID, "mem@example.com", model.RoleMember)
	tr.onlineNodeWith(owner.Token, team.ID, "n1", model.NodeFeatures())
	path := "/api/v1/nodes/n1/api/v1/dens"
	var b model.Den
	if code := tr.call("POST", path, owner.Token, model.CreateDenRequest{Kind: model.KindShell, DeleteOnStop: true}, &b); code != 201 || !b.DeleteOnStop {
		t.Fatalf("create = %d %+v", code, b)
	}
	tags := []string{"shared"}
	tr.want(200, "", req{method: "PATCH", path: "/api/v1/nodes/n1/dens/" + b.ID, token: owner.Token, in: model.TagsRequest{Tags: &tags}})
	tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + team.ID + "/rules", token: owner.Token,
		in: model.RuleRequest{Subject: "user:" + mem.User.ID, Resource: "den-tag:shared", Actions: []string{"view", "use", "manage"}, Effect: "allow"}})

	off, on := false, true
	tr.want(200, "", req{method: "PATCH", path: path + "/" + b.ID, token: mem.Token, in: model.UpdateDenRequest{DeleteOnStop: &off}})
	tr.want(403, model.ErrForbidden, req{method: "PATCH", path: path + "/" + b.ID, token: mem.Token, in: model.UpdateDenRequest{DeleteOnStop: &on}})
	tr.want(200, "", req{method: "PATCH", path: path + "/" + b.ID, token: owner.Token, in: model.UpdateDenRequest{DeleteOnStop: &on}})
	tr.want(200, "", req{method: "POST", path: path + "/" + b.ID + "/restart", token: mem.Token})

	var st model.Den
	if code := tr.call("POST", path+"/"+b.ID+"/stop", mem.Token, nil, &st); code != 200 || !st.Deleted {
		t.Fatalf("stop = %d %+v", code, st)
	}
	if _, err := tr.rl.store.denMeta(context.Background(), team.ID, "n1", b.ID); !errors.Is(err, errNotFound) {
		t.Fatalf("the relay still knows the deleted den: %v", err)
	}
}

// D1: a body with data after its JSON value does not skip the delete check.
// A node that read only the first value would turn delete_on_stop on, and a
// stop (use only) would then delete the den.
func TestDeleteOnStopTrailingDataAttack(t *testing.T) {
	tr := newTestRelay(t, Config{})
	owner := tr.signup("owner@example.com")
	team := tr.firstTeam(owner.Token)
	mem := tr.join(owner.Token, team.ID, "mem@example.com", model.RoleMember)
	fn := tr.onlineNodeWith(owner.Token, team.ID, "n1", model.NodeFeatures())
	old := tr.onlineNodeWith(owner.Token, team.ID, "old", []string{model.FeatureSecrets})
	path := "/api/v1/nodes/n1/api/v1/dens"
	var b model.Den
	if code := tr.call("POST", path, owner.Token, model.CreateDenRequest{Kind: model.KindShell}, &b); code != 201 {
		t.Fatalf("create = %d", code)
	}
	tags := []string{"shared"}
	tr.want(200, "", req{method: "PATCH", path: "/api/v1/nodes/n1/dens/" + b.ID, token: owner.Token, in: model.TagsRequest{Tags: &tags}})
	tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + team.ID + "/rules", token: owner.Token,
		in: model.RuleRequest{Subject: "user:" + mem.User.ID, Resource: "den-tag:shared", Actions: []string{"view", "use", "manage"}, Effect: "allow"}})

	raw := func(method, path, token, body string) int {
		t.Helper()
		r, _ := http.NewRequest(method, tr.srv.URL+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, body := range []string{`{"delete_on_stop":true} {}`, `{"delete_on_stop":true}}`, `{"delete_on_stop":true} x`} {
		if code := raw("PATCH", path+"/"+b.ID, mem.Token, body); code != 400 {
			t.Fatalf("PATCH %s without delete = %d, want 400", body, code)
		}
	}
	var st model.Den
	if code := tr.call("POST", path+"/"+b.ID+"/stop", mem.Token, nil, &st); code != 200 || st.Deleted || fn.count() != 1 {
		t.Fatalf("stop by a user without delete = %d %+v, node has %d dens", code, st, fn.count())
	}
	// A create on a node without the feature does not skip the feature check either.
	if code := raw("POST", "/api/v1/nodes/old/api/v1/dens", owner.Token, `{"kind":"shell","delete_on_stop":true} {}`); code != 400 || old.count() != 0 {
		t.Fatalf("create with trailing data on an old node = %d, node has %d dens", code, old.count())
	}
}

// A den that its node deleted by itself (delete_on_stop: its main
// process ended) leaves nothing on the relay after the next poll.
func TestSyncForgetsDensDeletedOnTheNode(t *testing.T) {
	tr := newTestRelay(t, Config{})
	owner := tr.signup("owner@example.com")
	team := tr.firstTeam(owner.Token)
	tr.onlineNodeWith(owner.Token, team.ID, "n1", model.NodeFeatures())
	ctx := context.Background()
	s := tr.rl.store
	if err := s.recordDen(ctx, team.ID, "n1", "0123456789ab", owner.User.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO den_secrets(grant_id, team_id, node_id, den_id, refs, attached_by, created_at, updated_at)
		VALUES('bs_1', ?, 'n1', '0123456789ab', '[]', ?, 0, 0)`, team.ID, owner.User.ID); err != nil {
		t.Fatal(err)
	}
	if gone, err := s.syncDens(ctx, team.ID, "n1", nil, time.Now().Add(time.Hour)); err != nil || len(gone) != 1 || gone[0] != "0123456789ab" {
		t.Fatalf("sync = %v %v", gone, err)
	}
	if _, err := s.denMeta(ctx, team.ID, "n1", "0123456789ab"); !errors.Is(err, errNotFound) {
		t.Fatalf("den_meta left: %v", err)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM den_secrets WHERE den_id = '0123456789ab'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("den_secrets left: %d %v", n, err)
	}
}

package relay

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

// fakeUpdater is the relay host's updater with a fixed answer.
type fakeUpdater struct {
	status model.UpdateStatus
	err    error
	calls  int
	asked  string   // the version of the last upgrade
	files  []string // the release files that the hub sent
}

func (f *fakeUpdater) ReceiveFile(w http.ResponseWriter, r *http.Request, name string) {
	f.files = append(f.files, name+"@"+r.URL.Query().Get("version"))
	w.WriteHeader(http.StatusNoContent)
}

func (f *fakeUpdater) Status() *model.UpdateStatus { st := f.status; return &st }

func (f *fakeUpdater) Upgrade(_ context.Context, req model.UpgradeRequest) (model.UpgradeResponse, error) {
	f.calls++
	f.asked = req.Version
	if f.err != nil {
		return model.UpgradeResponse{}, f.err
	}
	return model.UpgradeResponse{Status: f.status, Job: &model.Job{ID: "job_1", Kind: model.JobAppUpdate}}, nil
}

func TestRelayUpgradeIsOperatorOnly(t *testing.T) {
	up := &fakeUpdater{status: model.UpdateStatus{Current: "0.2.90", Latest: "0.2.91", State: model.UpdateAvailable, Method: model.UpdateMethodService}}
	tr := newTestRelay(t, Config{OwnerEmail: "op@example.com", Version: "0.2.90", Updater: up})
	u := tr.signup("user@example.com")
	op := tr.signup("op@example.com")

	var info model.RelayInfo
	tr.call("GET", "/api/v1/relay/info", "", nil, &info)
	if info.Latest != "0.2.91" || !slices.Equal(info.APIFeatures, model.RelayFeatures()) {
		t.Fatalf("info %+v", info)
	}
	if me := tr.me(op.Token); !me.Operator {
		t.Fatal("me of the operator has no operator flag")
	}
	if me := tr.me(u.Token); me.Operator {
		t.Fatal("me of a user has the operator flag")
	}

	// A team owner who is not the operator may not upgrade the relay.
	tr.want(403, model.ErrForbidden, req{method: "GET", path: "/api/v1/admin/update", token: u.Token})
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/admin/upgrade", token: u.Token, in: model.UpgradeRequest{Confirm: true}})
	tr.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/upgrade", token: op.Token})
	if up.calls != 0 {
		t.Fatalf("upgrade ran %d times without the operator's confirm", up.calls)
	}
	var st model.UpdateStatus
	if code := tr.call("GET", "/api/v1/admin/update", op.Token, nil, &st); code != 200 || st.Latest != "0.2.91" {
		t.Fatalf("admin update = %d %+v", code, st)
	}
	var res model.UpgradeResponse
	if code := tr.call("POST", "/api/v1/admin/upgrade", op.Token, model.UpgradeRequest{Confirm: true, Version: "0.2.92"}, &res); code != 202 || res.Job == nil ||
		up.calls != 1 || up.asked != "0.2.92" {
		t.Fatalf("operator upgrade = %d %+v (version %q)", code, res, up.asked)
	}
}

func TestRelayUpgradeInContainerNamesThePull(t *testing.T) {
	up := &fakeUpdater{
		status: model.UpdateStatus{Current: "0.2.90", Method: model.UpdateMethodImage},
		err:    &update.ManualError{Msg: "Runs in a container: pull the new image and start it again", Command: update.ContainerCommand},
	}
	tr := newTestRelay(t, Config{OwnerEmail: "op@example.com", Updater: up})
	op := tr.signup("op@example.com")
	var eb model.ErrorBody
	if code := tr.do(req{method: "POST", path: "/api/v1/admin/upgrade", token: op.Token, in: model.UpgradeRequest{Confirm: true}}, &eb); code != 409 ||
		eb.Error.Detail != model.DetailManualUpdate || eb.Error.Command != update.ContainerCommand {
		t.Fatalf("container upgrade = %d %+v", code, eb)
	}
}

func TestRelayWithoutUpdater(t *testing.T) {
	tr := newTestRelay(t, Config{OwnerEmail: "op@example.com"})
	op := tr.signup("op@example.com")
	tr.want(404, model.ErrNotFound, req{method: "GET", path: "/api/v1/admin/update", token: op.Token})
	tr.want(404, model.ErrNotFound, req{method: "POST", path: "/api/v1/admin/upgrade", token: op.Token, in: model.UpgradeRequest{Confirm: true}})
}

// The hub sends the relay host release files on the same terms as for a node: operator only, and a
// refusal passes needs_token through. The relay host takes no GitHub token from a caller.
func TestRelayUpgradeFiles(t *testing.T) {
	up := &fakeUpdater{
		status: model.UpdateStatus{Current: "0.2.90", Method: model.UpdateMethodSelf},
		err:    &update.ManualError{Msg: "Knoll cannot read the releases without a GitHub token (GitHub limits requests without a token, or the release source is private), and this Knoll has no token", NeedsToken: true},
	}
	tr := newTestRelay(t, Config{OwnerEmail: "op@example.com", Updater: up})
	op := tr.signup("op@example.com")
	u := tr.signup("user@example.com")

	var eb model.ErrorBody
	if code := tr.do(req{method: "POST", path: "/api/v1/admin/upgrade", token: op.Token, in: model.UpgradeRequest{Confirm: true}}, &eb); code != 409 ||
		!eb.Error.NeedsToken || eb.Error.Detail != model.DetailManualUpdate {
		t.Fatalf("upgrade without a token = %d %+v", code, eb)
	}
	tr.want(403, model.ErrForbidden, req{method: "PUT", path: "/api/v1/admin/upgrade/files/SHA256SUMS?version=0.2.91", token: u.Token})
	if len(up.files) != 0 {
		t.Fatal("a user who is not the operator reached the updater")
	}
	if code := tr.do(req{method: "PUT", path: "/api/v1/admin/update/token", token: op.Token, in: map[string]string{"token": "ghp_x"}}, nil); code != 404 && code != 405 {
		t.Fatalf("the removed token route = %d", code)
	}
	if code := tr.do(req{method: "PUT", path: "/api/v1/admin/upgrade/files/SHA256SUMS?version=0.2.91", token: op.Token}, nil); code != 204 ||
		!slices.Equal(up.files, []string{"SHA256SUMS@0.2.91"}) {
		t.Fatalf("release file = %d %v", code, up.files)
	}
	up.err = nil
	var res model.UpgradeResponse
	if code := tr.call("POST", "/api/v1/admin/upgrade", op.Token, model.UpgradeRequest{Confirm: true, Version: "0.2.91", FromHub: true}, &res); code != 202 || up.asked != "0.2.91" {
		t.Fatalf("upgrade with the files of the hub = %d %+v", code, res)
	}
}

// The node of the relay process upgrades as the relay: its node upgrade runs the operator's relay upgrade, without
// a 409. A manager of the team who is not the operator gets a 403 that names the role, and no upgrade action.
func TestHostNodeUpgradeIsTheRelayUpgrade(t *testing.T) {
	up := &fakeUpdater{status: model.UpdateStatus{Current: "0.2.90", Latest: "0.2.91", State: model.UpdateAvailable, Method: model.UpdateMethodService, RelayHost: true}}
	tr := newTestRelay(t, Config{OwnerEmail: "op@example.com", Updater: up})
	fn := newFakeNode("host")
	if err := tr.rl.AttachLocal(LocalNode{ID: "host", Name: "host", Handler: fn.handler()}); err != nil {
		t.Fatal(err)
	}
	op := tr.signup("op@example.com")
	tr.waitOnline(op.Token, "", "host", true)
	team := tr.firstTeam(op.Token).ID
	mgr := tr.join(op.Token, team, "mgr@example.com", model.RoleManager)

	allowed := func(token string) []string {
		for _, n := range tr.nodes(token, team) {
			if n.ID == "host" {
				return n.Allowed
			}
		}
		t.Fatal("no host node")
		return nil
	}
	if !slices.Contains(allowed(op.Token), model.ActionUpgrade) {
		t.Fatalf("the operator has no upgrade on the host node: %v", allowed(op.Token))
	}
	if a := allowed(mgr.Token); slices.Contains(a, model.ActionUpgrade) || !slices.Contains(a, model.ActionManage) {
		t.Fatalf("a manager who is not the operator: %v", a)
	}

	var eb model.ErrorBody
	if code := tr.do(req{method: "POST", path: "/api/v1/nodes/host/api/v1/upgrade", token: mgr.Token, team: team}, &eb); code != 403 ||
		eb.Error.Code != model.ErrForbidden || eb.Error.Message != hostUpgradeRefusal {
		t.Fatalf("manager upgrade = %d %+v", code, eb)
	}
	tr.want(403, model.ErrForbidden, req{method: "PUT", path: "/api/v1/nodes/host/api/v1/upgrade/files/SHA256SUMS?version=0.2.91", token: mgr.Token, team: team})
	if up.calls != 0 {
		t.Fatal("a manager who is not the operator upgraded the relay")
	}

	var res model.UpgradeResponse
	if code := tr.do(req{method: "POST", path: "/api/v1/nodes/host/api/v1/upgrade", token: op.Token, team: team, in: model.UpgradeRequest{Version: "0.2.91", FromHub: true}}, &res); code != 202 ||
		up.calls != 1 || up.asked != "0.2.91" || res.Job == nil {
		t.Fatalf("operator node upgrade = %d %+v (calls %d)", code, res, up.calls)
	}
	var st model.UpdateStatus
	if code := tr.call("GET", "/api/v1/admin/update", op.Token, nil, &st); code != 200 || st.Node != "host" {
		t.Fatalf("admin update = %d %+v", code, st)
	}
}

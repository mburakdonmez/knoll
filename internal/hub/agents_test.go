package hub

import (
	"net/http"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

type agentsFake struct {
	*fakeBackend
	installed []string
	req       model.AgentInstallRequest
}

func (a *agentsFake) AgentList() (model.AgentList, error) {
	return model.AgentList{Version: "1", Harnesses: []model.AgentHarness{{ID: "omp"}}}, nil
}
func (a *agentsFake) AgentInstall(id string, req model.AgentInstallRequest) (model.AgentResult, error) {
	if id != "omp" {
		return model.AgentResult{}, NotFound("no agent %q", id)
	}
	a.installed, a.req = append(a.installed, id), req
	return model.AgentResult{Changes: []model.AgentChange{{Harness: id, Action: model.AgentActionSetMCP}}}, nil
}
func (a *agentsFake) AgentRemove(id string) (model.AgentResult, error) {
	a.installed = nil
	return model.AgentResult{Changes: []model.AgentChange{{Harness: id, Action: model.AgentActionRemoveMCP}}}, nil
}
func (a *agentsFake) AgentUpdate() (model.AgentResult, error) { return model.AgentResult{}, nil }

func TestAgentRoutes(t *testing.T) {
	e := newEnv(t)
	if code, _ := e.do(http.MethodGet, "/api/v1/agents", nil, nil); code != http.StatusNotFound {
		t.Fatalf("without the backend: %d", code)
	}
	fake := &agentsFake{fakeBackend: e.b}
	e.h.b = fake
	var l model.AgentList
	if code, body := e.do(http.MethodGet, "/api/v1/agents", nil, &l); code != 200 || len(l.Harnesses) != 1 {
		t.Fatalf("list: %d %s", code, body)
	}
	no := false
	var res model.AgentResult
	if code, body := e.do(http.MethodPost, "/api/v1/agents/omp/install", model.AgentInstallRequest{Skills: &no}, &res); code != 200 || len(res.Changes) != 1 {
		t.Fatalf("install: %d %s", code, body)
	}
	if fake.req.Skills == nil || *fake.req.Skills || fake.req.MCP != nil {
		t.Errorf("request %+v", fake.req)
	}
	if code, _ := e.do(http.MethodPost, "/api/v1/agents/omp/install", nil, nil); code != 200 {
		t.Fatalf("install without a body: %d", code)
	}
	if code, _ := e.do(http.MethodPost, "/api/v1/agents/nope/install", nil, nil); code != http.StatusNotFound {
		t.Fatalf("unknown agent: %d", code)
	}
	if code, _ := e.do(http.MethodDelete, "/api/v1/agents/omp", nil, &res); code != 200 || res.Changes[0].Action != model.AgentActionRemoveMCP {
		t.Fatalf("remove: %d %+v", code, res)
	}
	if code, _ := e.do(http.MethodPost, "/api/v1/agents/update", nil, nil); code != 200 {
		t.Fatalf("update: %d", code)
	}
}

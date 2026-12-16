package nodeapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// fakeEntrances records the calls of the entrance endpoints.
type fakeEntrances struct {
	mu       sync.Mutex
	grants   []string
	creates  []model.EntranceRequest
	patches  []model.EntrancePatch
	deletes  []string
	holds    int
	released int
	ended    chan struct{}
}

type portInUse struct{}

func (portInUse) Error() string { return "port 5432 is in use in den app. Port 5433 is free" }
func (portInUse) ErrorDetail() model.ErrorDetail {
	return model.ErrorDetail{Code: model.ErrConflict, Message: portInUse{}.Error(), Detail: model.DetailPortInUse, SuggestedPort: 5433}
}

func (f *fakeEntrances) Entrances(context.Context) ([]model.Entrance, error) {
	return []model.Entrance{{ID: "be_000000000001", Kind: model.EntranceDen}, {ID: "be_000000000002", Kind: model.EntranceDen}}, nil
}

func (f *fakeEntrances) DenEntrances(_ context.Context, id string) ([]model.Entrance, error) {
	if id != "0123456789ab" {
		return nil, &runner.Error{Code: model.ErrNotFound, Message: "no den " + id}
	}
	return []model.Entrance{{ID: "be_000000000001", ListenDen: id}}, nil
}

func (f *fakeEntrances) CreateEntrance(_ context.Context, listen string, req model.EntranceRequest, grant string) (model.Entrance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.grants, f.creates = append(f.grants, grant), append(f.creates, req)
	if req.Port == 5432 {
		return model.Entrance{}, portInUse{}
	}
	id := grant
	if id == "" {
		id = "be_00000000000f"
	}
	return model.Entrance{ID: id, Kind: model.EntranceDen, ListenDen: listen, Den: req.Den, RemotePort: req.RemotePort}, nil
}

func (f *fakeEntrances) UpdateEntrance(_ context.Context, listen, eid string, p model.EntrancePatch) (model.Entrance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.patches = append(f.patches, p)
	return model.Entrance{ID: eid, ListenDen: listen, State: model.ForwardStopped}, nil
}

func (f *fakeEntrances) DeleteEntrance(_ context.Context, listen, eid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if eid == "be_ffffffffffff" {
		return &runner.Error{Code: model.ErrNotFound, Message: "no entrance " + eid}
	}
	f.deletes = append(f.deletes, eid)
	return nil
}

func (f *fakeEntrances) HoldEntrance(_ context.Context, listen, eid string) (<-chan struct{}, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if eid != "be_000000000001" {
		return nil, nil, &runner.Error{Code: model.ErrConflict, Message: "entrance " + eid + " has no hold"}
	}
	f.holds++
	return f.ended, func() {
		f.mu.Lock()
		f.released++
		f.mu.Unlock()
	}, nil
}

func (f *fakeEntrances) count() (holds, released int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.holds, f.released
}

// entranceServer serves the entrance endpoints. A request with header
// X-Test-Link is scoped to that link, as the server does for a relay.
func entranceServer(t *testing.T, f *fakeEntrances) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	a := &api{log: slog.Default()}
	(&entrances{r: f, fail: a.fail}).mount(mux)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if link := req.Header.Get("X-Test-Link"); link != "" {
			req = req.WithContext(runner.WithLink(req.Context(), link))
		}
		mux.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestEntranceEndpoints(t *testing.T) {
	f := &fakeEntrances{ended: make(chan struct{})}
	srv := entranceServer(t, f)
	call := func(method, path, body string, hdr map[string]string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var raw json.RawMessage
		json.NewDecoder(resp.Body).Decode(&raw)
		return resp.StatusCode, raw
	}
	const create = `{"node":"","den":"bbbbbbbbbbbb","remote_port":5432}`
	const path = "/api/v1/dens/0123456789ab/entrances"

	// Local: the node makes the id; a client copy of the grant header counts for nothing.
	code, raw := call("POST", path, create, map[string]string{model.EntranceGrantHeader: "be_0123456789ab"})
	var e model.Entrance
	if json.Unmarshal(raw, &e); code != 201 || e.ID != "be_00000000000f" || e.ListenDen != "0123456789ab" {
		t.Fatalf("local create %d %s", code, raw)
	}
	// Through a link: the grant is required and becomes the id.
	code, raw = call("POST", path, create, map[string]string{"X-Test-Link": "link-1"})
	var eb model.ErrorDetail
	if body := struct{ Error *model.ErrorDetail }{&eb}; json.Unmarshal(raw, &body) != nil || code != 403 ||
		eb.Message != "Update the relay to Knoll v"+model.NodeFeatureSince[model.FeatureEntrances]+" for den entrances" {
		t.Fatalf("linked create without a grant %d %s", code, raw)
	}
	code, raw = call("POST", path, create, map[string]string{"X-Test-Link": "link-1", model.EntranceGrantHeader: "be_0123456789ab"})
	if json.Unmarshal(raw, &e); code != 201 || e.ID != "be_0123456789ab" {
		t.Fatalf("linked create %d %s", code, raw)
	}
	f.mu.Lock()
	grants := f.grants
	f.mu.Unlock()
	if len(grants) != 2 || grants[0] != "" || grants[1] != "be_0123456789ab" {
		t.Fatalf("grants %q", grants)
	}
	// port_in_use keeps its suggested port.
	code, raw = call("POST", path, `{"den":"bbbbbbbbbbbb","remote_port":5432,"port":5432}`, nil)
	eb = model.ErrorDetail{}
	if body := struct{ Error *model.ErrorDetail }{&eb}; json.Unmarshal(raw, &body) != nil || code != 409 ||
		eb.Detail != model.DetailPortInUse || eb.SuggestedPort != 5433 {
		t.Fatalf("port in use %d %s", code, raw)
	}
	if code, _ := call("POST", path, `{"den":`, nil); code != 400 {
		t.Fatalf("bad JSON %d", code)
	}

	var list []model.Entrance
	if code, raw := call("GET", "/api/v1/entrances", "", nil); json.Unmarshal(raw, &list) != nil || code != 200 || len(list) != 2 {
		t.Fatalf("list all %d %s", code, raw)
	}
	if code, raw := call("GET", path, "", nil); json.Unmarshal(raw, &list) != nil || code != 200 || len(list) != 1 {
		t.Fatalf("list %d %s", code, raw)
	}
	if code, _ := call("GET", "/api/v1/dens/bbbbbbbbbbbb/entrances", "", nil); code != 404 {
		t.Fatalf("list of an unknown den %d", code)
	}
	if code, raw := call("PATCH", path+"/be_000000000001", `{"running":false,"port":6000}`, nil); code != 200 || json.Unmarshal(raw, &e) != nil || e.State != model.ForwardStopped {
		t.Fatalf("patch %d %s", code, raw)
	}
	f.mu.Lock()
	p := f.patches[0]
	f.mu.Unlock()
	if p.Running == nil || *p.Running || p.Port == nil || *p.Port != 6000 {
		t.Fatalf("patch body %+v", p)
	}
	if code, _ := call("DELETE", path+"/be_000000000001", "", nil); code != 204 {
		t.Fatalf("delete %d", code)
	}
	if code, _ := call("DELETE", path+"/be_ffffffffffff", "", nil); code != 404 {
		t.Fatalf("delete of an unknown entrance %d", code)
	}
	if code, _ := call("PUT", path+"/be_000000000001", "{}", nil); code != 405 {
		t.Fatalf("put %d", code)
	}
}

func TestEntranceHold(t *testing.T) {
	f := &fakeEntrances{ended: make(chan struct{})}
	srv := entranceServer(t, f)
	ws := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/dens/0123456789ab/entrances/"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, _, err := websocket.Dial(ctx, ws+"be_000000000002/hold", nil); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("hold of an entrance without hold: %v", err)
	}
	// The close of the client releases the hold.
	c, _, err := websocket.Dial(ctx, ws+"be_000000000001/hold", nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Close(websocket.StatusNormalClosure, "")
	waitHold(t, f, 1, 1)

	// The end of the entrance closes the socket.
	c, _, err = websocket.Dial(ctx, ws+"be_000000000001/hold", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	waitHold(t, f, 2, 1)
	close(f.ended)
	if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("after the end: %v", err)
	}
	waitHold(t, f, 2, 2)
}

func waitHold(t *testing.T, f *fakeEntrances, holds, released int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h, r := f.count()
		if h == holds && r == released {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("holds %d released %d, want %d %d", h, r, holds, released)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

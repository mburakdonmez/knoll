package launch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestOpenLogRotatesAtLimit(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "logs", "desktop.log")

	f, err := OpenLog(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, MaxLogSize-1)); err != nil {
		t.Fatal(err)
	}
	f.Close()

	// One byte under the limit: append, no rotation.
	f, err = OpenLog(home)
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("x"))
	f.Close()
	if _, err := os.Stat(path + ".1"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rotated below the limit: %v", err)
	}

	// At the limit: rotate, start empty.
	f, err = OpenLog(home)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	st, err := os.Stat(path + ".1")
	if err != nil || st.Size() != MaxLogSize {
		t.Fatalf("backup = %v, %v; want %d bytes", st, err, MaxLogSize)
	}
	if st, _ := os.Stat(path); st.Size() != 0 {
		t.Fatalf("new log has %d bytes", st.Size())
	}
}

func TestLoopbackURL(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:7777":  "http://127.0.0.1:7777",
		"0.0.0.0:7777":    "http://127.0.0.1:7777",
		":7777":           "http://127.0.0.1:7777",
		"[::]:7777":       "http://127.0.0.1:7777",
		"[::1]:7000":      "http://[::1]:7000",
		"localhost:17001": "http://localhost:17001",
	}
	for in, want := range cases {
		got, err := LoopbackURL(in)
		if err != nil || got != want {
			t.Errorf("LoopbackURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"7777", "127.0.0.1:0", "127.0.0.1:"} {
		if _, err := LoopbackURL(bad); err == nil {
			t.Errorf("LoopbackURL(%q) succeeded", bad)
		}
	}
}

func TestWindowURL(t *testing.T) {
	cases := map[string]string{
		"/":               "http://127.0.0.1:7777/?os=darwin&shell=desktop#token=ab12",
		"":                "http://127.0.0.1:7777/?os=darwin&shell=desktop#token=ab12",
		"/profiles?add=1": "http://127.0.0.1:7777/profiles?add=1&os=darwin&shell=desktop#token=ab12",
		// Update to vX… in the tray menu.
		"/settings#updates": "http://127.0.0.1:7777/settings?os=darwin&shell=desktop#updates&token=ab12",
		"/a?b=1#c":          "http://127.0.0.1:7777/a?b=1&os=darwin&shell=desktop#c&token=ab12",
		// The jobs item of the notch view.
		"/dens?jobs=1": "http://127.0.0.1:7777/dens?jobs=1&os=darwin&shell=desktop#token=ab12",
	}
	for page, want := range cases {
		if got := WindowURL("http://127.0.0.1:7777/", "ab12", "darwin", page); got != want {
			t.Errorf("page %q: %s", page, got)
		}
	}
}

func TestBannerJSEscapesLabel(t *testing.T) {
	js := BannerJS(`Knoll "x" </script>`)
	if !strings.Contains(js, `"Knoll \"x\" \u003c/script\u003e"`) {
		t.Fatalf("label not escaped as a JS string:\n%s", js)
	}
}

type hubState struct {
	settings model.Settings
	nodes    []model.NodeSummary
	profiles []model.Profile
	links    []model.NodeLink
}

// fakeHub answers like the local hub and checks the bearer token.
func fakeHub(t *testing.T, token string, st *hubState) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrUnauthorized, Message: "bad token"}})
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/settings":
			json.NewEncoder(w).Encode(st.settings)
		case "PUT /api/v1/settings":
			json.NewDecoder(r.Body).Decode(&st.settings)
			json.NewEncoder(w).Encode(st.settings)
		case "GET /api/v1/nodes":
			json.NewEncoder(w).Encode(st.nodes)
		case "GET /api/v1/profiles":
			json.NewEncoder(w).Encode(st.profiles)
		case "GET /api/v1/links":
			json.NewEncoder(w).Encode(st.links)
		default:
			name, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/profiles/"), "/use")
			if r.Method != http.MethodPost || !ok {
				http.NotFound(w, r)
				return
			}
			for i := range st.profiles {
				st.profiles[i].Current = st.profiles[i].Name == name
			}
			json.NewEncoder(w).Encode(model.Profile{Name: name, Current: true})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAttach(t *testing.T) {
	srv := fakeHub(t, "good", &hubState{})
	listen := strings.TrimPrefix(srv.URL, "http://")
	ctx := context.Background()

	home := t.TempDir()
	if _, err := Attach(ctx, home, listen); err == nil {
		t.Fatal("attached without a local-token file")
	}

	os.WriteFile(filepath.Join(home, "local-token"), []byte("wrong\n"), 0o600)
	_, err := Attach(ctx, home, listen)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized || apiErr.Code != model.ErrUnauthorized {
		t.Fatalf("wrong token: %v", err)
	}

	os.WriteFile(filepath.Join(home, "local-token"), []byte("good\n"), 0o600)
	h, err := Attach(ctx, home, listen)
	if err != nil {
		t.Fatal(err)
	}
	if h.Token() != "good" || h.Base() != srv.URL {
		t.Fatalf("hub = %s %s", h.Base(), h.Token())
	}
}

func TestHubPutSettings(t *testing.T) {
	srv := fakeHub(t, "tok", &hubState{})
	h := NewHub(srv.URL, "tok")
	off := false
	out, err := h.PutSettings(context.Background(), model.Settings{InstallCLI: &off})
	if err != nil || out.InstallCLI == nil || *out.InstallCLI {
		t.Fatalf("put = %+v %v", out, err)
	}
}

func TestSnapshotAndUseProfile(t *testing.T) {
	st := &hubState{profiles: []model.Profile{
		{Name: "a@relay.example.org", Current: true, Valid: true},
		{Name: "work", Valid: false},
	}}
	h := NewHub(fakeHub(t, "tok", st).URL, "tok")
	ctx := context.Background()
	if err := h.UseProfile(ctx, "work"); err != nil {
		t.Fatal(err)
	}
	snap, err := h.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := Describe(snap).Profiles
	want := []ProfileItem{{Name: "a@relay.example.org", Label: "a@relay.example.org"}, {Name: "work", Label: "work (signed out)", Current: true}}
	if !slices.Equal(got, want) {
		t.Fatalf("profiles = %+v", got)
	}
}

func TestDescribe(t *testing.T) {
	yes, no := true, false
	local := model.NodeSummary{ID: "n1", Local: true, Online: true, Engines: []model.NodeEngine{{ID: "builtin", Name: "Built-in (gVisor)", Default: true, Ready: true}}, Ready: true, Dens: model.DenCounts{Running: 1, Total: 3}}
	remote := model.NodeSummary{ID: "n2", Online: true, Via: "relay"}
	links := []model.NodeLink{
		{TeamName: "Acme", RelayURL: "https://relay.example.org/", Connected: true},
		{TeamName: "Home", RelayURL: "https://r.example.net:8443", Error: "node token rejected"},
		{TeamName: "Lab", RelayURL: "http://10.0.0.5:7780"},
	}
	cases := []struct {
		name   string
		snap   Snapshot
		relay  string
		links  []string
		engine string
		ready  bool
	}{
		{"ready, runner default on", Snapshot{Nodes: []model.NodeSummary{local}},
			"", nil, "Runtime: ready, 1 of 3 dens running (Built-in (gVisor))", true},
		{"no local node", Snapshot{Settings: model.Settings{RunnerEnabled: &yes}, Nodes: []model.NodeSummary{remote}},
			"", nil, "Runtime: not set up", false},
		{"runner off, hosting", Snapshot{Settings: model.Settings{RunnerEnabled: &no, RelayHost: &yes, RelayListen: "0.0.0.0:7780"}},
			"Relay: hosting on 0.0.0.0:7780", nil, "Dens: off on this machine", false},
		{"links", Snapshot{Settings: model.Settings{RelayHost: &no}, Nodes: []model.NodeSummary{{Local: true, Online: false}}, Links: links},
			"", []string{
				"Shared with Acme on relay.example.org: connected",
				"Shared with Home on r.example.net:8443: not connected (node token rejected)",
				"Shared with Lab on 10.0.0.5:7780: not connected",
			}, "Runtime: node offline", false},
		{"engine down, runner retrying", Snapshot{Nodes: []model.NodeSummary{{Local: true, Online: true, Engines: []model.NodeEngine{{ID: "docker", Name: "Docker", Default: true}}}}},
			"", nil, "Runtime: not set up", false},
		{"ready, images missing", Snapshot{Nodes: []model.NodeSummary{{Local: true, Online: true, Engines: local.Engines}}},
			"", nil, "Runtime: ready, 0 of 0 dens running (Built-in (gVisor)), not prepared", true},
	}
	for _, c := range cases {
		st := Describe(c.snap)
		if st.Relay != c.relay || !slices.Equal(st.Links, c.links) || st.Engine != c.engine || st.EngineReady != c.ready {
			t.Errorf("%s: got %+v", c.name, st)
		}
	}
	a := Describe(cases[3].snap)
	b := Describe(cases[3].snap)
	if !a.Equal(b) {
		t.Fatal("same snapshot, different status")
	}
	b.Links[0] = "x"
	if a.Equal(b) {
		t.Fatal("Equal ignores links")
	}
}

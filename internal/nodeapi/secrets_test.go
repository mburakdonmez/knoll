package nodeapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
	"github.com/mburakdonmez/knoll/internal/store"
)

// TestSecretsGrantHeader checks that the grant header counts only on a
// link-scoped request. The runner checks the scope before it needs an engine.
// The result is the same with an engine that is not the home engine of a den, for example the Docker of the computer that
// runs this test.
func TestSecretsGrantHeader(t *testing.T) {
	t.Run("no engine", func(t *testing.T) { testSecretsGrantHeader(t, false) })
	t.Run("another engine", func(t *testing.T) { testSecretsGrantHeader(t, true) })
}

func testSecretsGrantHeader(t *testing.T, engine bool) {
	home, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("HOME", home)
	t.Setenv("DOCKER_CONFIG", home)
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("XDG_RUNTIME_DIR", home)
	t.Setenv("DOCKER_HOST", "unix://"+home+"/no-docker.sock")
	if engine {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Api-Version", "1.47")
			w.Header().Set("Content-Type", "application/json")
			switch p := req.URL.Path; {
			case strings.HasSuffix(p, "/info"):
				_, _ = w.Write([]byte(`{"ID":"engine-2","OSType":"linux","Architecture":"aarch64"}`))
			case strings.HasSuffix(p, "/json"):
				_, _ = w.Write([]byte(`[]`))
			default:
				_, _ = w.Write([]byte(`{}`))
			}
		}))
		defer srv.Close()
		t.Setenv("DOCKER_HOST", "tcp://"+strings.TrimPrefix(srv.URL, "http://"))
	}
	s, err := store.Open(filepath.Join(home, "knoll.db"))
	if err != nil {
		t.Fatal(err)
	}
	// Two dens whose creation failed before the container: they are in no engine. The container of the third one is in engine-1.
	for id, rec := range map[string]store.Record{
		"0123456789ab": {HomeEngine: "none"},
		"1123456789ab": {HomeEngine: "none", LinkID: "link-1"},
		"3123456789ab": {HomeEngine: "engine-1", LinkID: "link-1", ContainerID: "c3"},
	} {
		rec.Den = model.Den{ID: id, Name: "den-" + id, Kind: model.KindShell, Engine: model.EngineDocker, State: model.StateError, Error: "no space left",
			CreatedAt: time.Now()}
		if err := s.Insert(context.Background(), rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := runner.New(context.Background(), runner.Config{Home: home, BuiltinOff: true})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	h := New(r)

	const refs = `{"secrets":[{"secret":"db","env":"DB_PASSWORD"}]}`
	const local = "Secrets come from a team on a relay. This den is local."
	const noGrant = "The relay sent no secrets grant. The relay needs Knoll 0.2.4 or later."
	tests := []struct {
		name, method, path, body string
		linked, header           bool
		status                   int
		msg                      string
	}{
		{"local create", "POST", "/api/v1/dens", `{"kind":"shell","secrets":[{"secret":"db","env":"DB_PASSWORD"}]}`, false, false, 400, local},
		{"local create, header ignored", "POST", "/api/v1/dens", `{"kind":"shell","secrets":[{"secret":"db","env":"DB_PASSWORD"}]}`, false, true, 400, local},
		{"linked create without grant", "POST", "/api/v1/dens", `{"kind":"shell","secrets":[{"secret":"db","env":"DB_PASSWORD"}]}`, true, false, 400, noGrant},
		{"local put", "PUT", "/api/v1/dens/0123456789ab/secrets", refs, false, false, 400, local},
		{"local put, header ignored", "PUT", "/api/v1/dens/0123456789ab/secrets", refs, false, true, 400, local},
		{"linked put without grant", "PUT", "/api/v1/dens/1123456789ab/secrets", refs, true, false, 400, noGrant},
		{"linked put with grant", "PUT", "/api/v1/dens/1123456789ab/secrets", refs, true, true, 200, ""},
		{"invalid ref", "PUT", "/api/v1/dens/1123456789ab/secrets", `{"secrets":[{"secret":"db","env":"KNOLL_X"}]}`, true, true, 400, ""},
		{"local detach", "PUT", "/api/v1/dens/0123456789ab/secrets", `{"secrets":[]}`, false, false, 200, ""},
		// The first check is always the den.
		{"den of another link", "PUT", "/api/v1/dens/0123456789ab/secrets", refs, true, false, 404, `no den "0123456789ab" on this node`},
		{"no den", "PUT", "/api/v1/dens/2123456789ab/secrets", refs, false, false, 404, `no den "2123456789ab" on this node`},
		{"detach in another engine", "PUT", "/api/v1/dens/3123456789ab/secrets", `{"secrets":[]}`, true, false, 200, ""},
	}
	if engine {
		tests = append(tests, tests[len(tests)-1])
		last := &tests[len(tests)-1]
		last.name, last.body, last.header, last.status = "attach in another engine", refs, true, 409
	}
	for _, tt := range tests {
		req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
		if tt.linked {
			req = req.WithContext(runner.WithLink(req.Context(), "link-1"))
		}
		if tt.header {
			req.Header.Set(HeaderSecretsGrant, "grant-1")
			req.Header.Set("X-Knoll-User", "user-1")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tt.status {
			t.Errorf("%s: status %d, want %d: %s", tt.name, rec.Code, tt.status, rec.Body.String())
			continue
		}
		if tt.msg == "" {
			continue
		}
		if e := errorBody(t, rec); e.Message != tt.msg {
			t.Errorf("%s: message %q, want %q", tt.name, e.Message, tt.msg)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/dens/0123456789ab/secrets", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET secrets: status %d", rec.Code)
	}
}

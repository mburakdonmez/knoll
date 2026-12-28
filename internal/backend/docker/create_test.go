package docker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// Only an answer of the engine proves that it makes no container, or does not start it.
func TestCallWithoutAnAnswer(t *testing.T) {
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		open    bool // the engine can still make the container
	}{
		"the connection closes": {func(w http.ResponseWriter, _ *http.Request) {
			c, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				c.Close()
			}
		}, true},
		"half an answer":   {answer(http.StatusCreated, `{"Id":"c1`), true},
		"not available":    {answer(http.StatusServiceUnavailable, `{"message":"starting"}`), true},
		"no such image":    {answer(http.StatusNotFound, `{"message":"no such image"}`), false},
		"a name in use":    {answer(http.StatusConflict, `{"message":"the name is in use"}`), false},
		"an unknown value": {answer(http.StatusBadRequest, `{"message":"unknown runtime"}`), false},
		"an engine error":  {answer(http.StatusInternalServerError, `{"message":"no space left"}`), false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if strings.HasSuffix(req.URL.Path, "/_ping") {
					w.Header().Set("Api-Version", "1.47")
					return
				}
				tc.handler(w, req)
			}))
			defer srv.Close()
			be, err := New("tcp://" + strings.TrimPrefix(srv.URL, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			defer be.Close()
			_, err = be.Create(context.Background(), backend.Spec{Name: "knoll-x", Image: "x"})
			if err == nil || errors.Is(err, backend.ErrUnavailable) != tc.open {
				t.Fatalf("create: %v, want an open call: %v", err, tc.open)
			}
			if name == "half an answer" {
				return // a start has no answer to read
			}
			if err = be.Start(context.Background(), "c1"); err == nil || errors.Is(err, backend.ErrUnavailable) != tc.open {
				t.Fatalf("start: %v, want an open call: %v", err, tc.open)
			}
		})
	}
}

package runner_test

import (
	"bytes"
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/nodeapi"
	"github.com/mburakdonmez/knoll/internal/runner"
)

type oneSecret struct{ err error }

func (oneSecret) ResolveSecrets(context.Context, string, model.SecretResolveRequest) (model.SecretResolveResponse, error) {
	return model.SecretResolveResponse{}, nil
}

func (s oneSecret) UseSecret(_ context.Context, _ string, req model.SecretUseResolveRequest) (model.SecretUseResolveResponse, error) {
	if s.err != nil {
		return model.SecretUseResolveResponse{}, s.err
	}
	return model.SecretUseResolveResponse{Secret: req.Secret, Version: 1, Value: []byte("hunter-two")}, nil
}

// The activity log has an entry when the node got the value, also when the client goes away during the typing.
func TestCanceledSecretUseIsInTheActivityLog(t *testing.T) {
	for _, tt := range []struct {
		name    string
		action  string
		relay   error
		entries int
	}{
		{"typed", model.SecretUseType, nil, 1},
		{"clipboard", model.SecretUseClipboard, nil, 1},
		{"no value", model.SecretUseType, context.Canceled, 0},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		stop := sync.OnceFunc(func() { close(stopped) })
		r := runner.NewFakeRunner(t, func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
			if opts.Stdin == nil {
				if slices.ContainsFunc(opts.Cmd, func(arg string) bool { return strings.Contains(arg, "KNOLL_INPUT=") }) {
					stop() // this command ends the typing
				}
				return backend.ExecResult{}, ctx.Err()
			}
			cancel()
			// The command goes on until the node ends it. If it ended before, the node could see its end before the cancel.
			var limit <-chan time.Time
			if tt.action == model.SecretUseClipboard {
				limit = time.After(10 * time.Second)
			}
			select {
			case <-stopped: // the typing
			case <-ctx.Done(): // the clipboard: the cancel ends the command
				if tt.action == model.SecretUseType { // the node ends it so when its stop has no effect for 10 s
					t.Errorf("%s: the node did not stop the command", tt.name)
				}
			case <-limit:
				t.Errorf("%s: the cancel did not end the command", tt.name)
			}
			return backend.ExecResult{}, ctx.Err()
		})
		runner.SetSecrets(r, oneSecret{tt.relay})
		a := &actHarness{t: t, r: r, h: nodeapi.New(r), link: "link-1"}
		b := a.create(model.CreateDenRequest{Kind: model.KindDesktop, Name: "dev"})
		req := httptest.NewRequest("POST", "/api/v1/dens/"+b.ID+"/secrets/use", strings.NewReader(`{"secret":"db","action":"`+tt.action+`"}`))
		req.Header.Set(model.SecretUseHeader, "grant")
		rec := httptest.NewRecorder()
		a.h.ServeHTTP(rec, req.WithContext(runner.WithLink(ctx, "link-1")))
		cancel()
		events := a.events(b.ID, "")
		if n := countAction(events, "secret.use"); n != tt.entries {
			t.Errorf("%s: %d entries, want %d", tt.name, n, tt.entries)
		}
		for _, e := range events {
			if e.Action == "secret.use" && (e.Result != model.ActivityFailed || strings.Contains(e.Error, "hunter")) {
				t.Errorf("%s: %+v", tt.name, e)
			}
		}
		if bytes.Contains(rec.Body.Bytes(), []byte("hunter")) {
			t.Errorf("%s: the answer has the value", tt.name)
		}
	}
}

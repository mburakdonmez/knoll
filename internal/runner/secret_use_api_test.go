package runner_test

import (
	"bytes"
	"context"
	"net/http/httptest"
	"strings"
	"testing"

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
		r := runner.NewFakeRunner(t, func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
			if opts.Stdin != nil { // the typing or the clipboard, not the stop
				cancel()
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

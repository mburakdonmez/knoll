package apiclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// oldNode is a hub with one node of version that has no endpoint but /node.
func oldNode(t *testing.T, version string, features []string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/nodes/n1/api/v1/node" {
			json.NewEncoder(w).Encode(model.NodeInfo{ID: "n1", Name: "box", Version: version, APIFeatures: features})
			return
		}
		w.WriteHeader(404)
		json.NewEncoder(w).Encode(model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrNotFound, Message: "no such endpoint: " + r.Method + " /api/v1/prepare"}})
	}))
	t.Cleanup(srv.Close)
	return New(srv.URL, "")
}

func TestOldNodeGetsUpgradeAdviceInsteadOf404(t *testing.T) {
	ctx := context.Background()
	_, err := oldNode(t, "0.2.1", nil).Prepare(ctx, "n1", model.PrepareRequest{})
	if !IsNeedsUpgrade(err) || !IsNotFound(err) {
		t.Fatalf("prepare on 0.2.1: %v", err)
	}
	msg := err.Error()
	for _, want := range []string{"box runs Knoll v0.2.1", "prepare needs Knoll v0.2.2", "knoll update (on that machine)"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q has no %q", msg, want)
		}
	}
	if strings.Contains(msg, "no such endpoint") {
		t.Errorf("message keeps the raw 404: %q", msg)
	}

	// A node that has upgrade gets the remote command.
	_, err = oldNode(t, "0.2.3", []string{model.FeatureUpgrade}).Prepare(ctx, "n1", model.PrepareRequest{})
	if !IsNeedsUpgrade(err) || !strings.Contains(err.Error(), "knoll node upgrade n1") {
		t.Fatalf("prepare on a node without prepare: %v", err)
	}

	// A node that has the feature keeps the plain 404.
	_, err = oldNode(t, "0.2.2", nil).Prepare(ctx, "n1", model.PrepareRequest{})
	if IsNeedsUpgrade(err) || !IsNotFound(err) {
		t.Fatalf("prepare on 0.2.2: %v", err)
	}
}

func TestManualUpdateError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(409)
		json.NewEncoder(w).Encode(model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrConflict, Detail: model.DetailManualUpdate,
			Message: "Installed with Homebrew: run this command on that machine", Command: "brew upgrade mburakdonmez/knoll/knoll", NeedsToken: true}})
	}))
	defer srv.Close()
	_, err := New(srv.URL, "").UpgradeNode(context.Background(), "n1")
	if cmd, ok := IsManualUpdate(err); !ok || cmd != "brew upgrade mburakdonmez/knoll/knoll" {
		t.Fatalf("manual update: %v", err)
	}
	if e, ok := errors.AsType[*Error](err); !ok || !e.NeedsToken {
		t.Fatalf("needs_token: %+v", err)
	}
}

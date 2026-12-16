package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestResolveSecrets(t *testing.T) {
	var got model.SecretResolveRequest
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/nodes/n1/secrets/resolve" || r.Header.Get("Authorization") != "Bearer node-token" {
			http.Error(w, "unexpected request", http.StatusTeapot)
			return
		}
		json.NewDecoder(r.Body).Decode(&got)
		if got.Grant == "gone" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrConflict, Message: "secret db was deleted"}})
			return
		}
		json.NewEncoder(w).Encode(model.SecretResolveResponse{Secrets: []model.ResolvedSecret{
			{Ref: model.SecretRef{Secret: "db", Env: "DB"}, Version: 3, Value: []byte("v\x00\xff")},
		}})
	}))
	srv.Listener = listenTest(t)
	srv.Start()
	defer srv.Close()

	api := &API{BaseURL: srv.URL, Token: "node-token", Team: "ignored"}
	resp, err := api.ResolveSecrets(context.Background(), "n1", model.SecretResolveRequest{DenID: "b1", Grant: "g1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.DenID != "b1" || got.Grant != "g1" {
		t.Fatalf("request %+v", got)
	}
	if len(resp.Secrets) != 1 || string(resp.Secrets[0].Value) != "v\x00\xff" || resp.Secrets[0].Version != 3 || resp.Secrets[0].Ref.Env != "DB" {
		t.Fatalf("answer %+v", resp)
	}

	_, err = api.ResolveSecrets(context.Background(), "n1", model.SecretResolveRequest{DenID: "b1", Grant: "gone"})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusConflict || ae.Message != "secret db was deleted" {
		t.Fatalf("error %v", err)
	}
}

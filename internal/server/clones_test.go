package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// The clone calls go to the relay of the link with its node token, the
// section PUT streams, and error answers keep code and detail.
func TestCloneRelayHTTP(t *testing.T) {
	const cid = "b_0123456789ab"
	firstChunk := make(chan struct{})
	mux := http.NewServeMux()
	auth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no token", http.StatusUnauthorized)
			return false
		}
		return true
	}
	mux.HandleFunc("POST /base/api/v1/nodes/n1/clones/{cid}/prepare", func(w http.ResponseWriter, r *http.Request) {
		var m model.CloneManifest
		if !auth(w, r) || json.NewDecoder(r.Body).Decode(&m) != nil || r.PathValue("cid") != cid || m.CloneID != cid {
			http.Error(w, "bad prepare", http.StatusBadRequest)
			return
		}
		json.NewEncoder(w).Encode(model.Den{ID: m.CloneID, Name: m.Den.Name})
	})
	mux.HandleFunc("PUT /base/api/v1/nodes/n1/clones/{cid}/sections/{name}", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) || r.Header.Get("Content-Type") != "application/zstd" || r.ContentLength != -1 {
			http.Error(w, "bad section", http.StatusBadRequest)
			return
		}
		buf := make([]byte, 5)
		if _, err := io.ReadFull(r.Body, buf); err != nil || string(buf) != "first" {
			http.Error(w, "bad first chunk", http.StatusBadRequest)
			return
		}
		close(firstChunk) // the sender has not closed its body yet
		rest, _ := io.ReadAll(r.Body)
		json.NewEncoder(w).Encode(model.CloneSection{Name: r.PathValue("name"), Bytes: int64(len(buf) + len(rest))})
	})
	mux.HandleFunc("POST /base/api/v1/nodes/n1/clones/{cid}/finish", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrConflict, Message: "section home: checksum differs", Detail: model.DetailChecksum}})
	})
	mux.HandleFunc("GET /base/api/v1/nodes/n1/clones/{cid}", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(model.CloneState{ID: r.PathValue("cid"), State: "finished"})
	})
	mux.HandleFunc("POST /base/api/v1/nodes/n1/clones/{cid}/abort", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<html>bad gateway</html>", http.StatusBadGateway)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	s := &Server{links: []StoredLink{{ID: "l1", RelayURL: ts.URL + "/base/", NodeID: "n1", NodeToken: "tok"}}}
	s.cfg.InsecureRelay = true
	cr := cloneRelay{s}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	b, err := cr.Prepare(ctx, "l1", cid, model.CloneManifest{CloneID: cid, Den: model.Den{Name: "dev-copy"}})
	if err != nil || b.ID != cid || b.Name != "dev-copy" {
		t.Fatalf("prepare: %+v %v", b, err)
	}

	pr, pw := io.Pipe()
	go func() {
		pw.Write([]byte("first"))
		select {
		case <-firstChunk:
			pw.Write([]byte(strings.Repeat("x", 1<<20)))
			pw.Close()
		case <-ctx.Done():
			pw.CloseWithError(errors.New("the relay got nothing before the body ended: not streamed"))
		}
	}()
	sec, err := cr.Send(ctx, "l1", cid, "home", pr)
	if err != nil || sec.Name != "home" || sec.Bytes != 5+1<<20 {
		t.Fatalf("send: %+v %v", sec, err)
	}

	_, err = cr.Finish(ctx, "l1", cid, model.CloneFinish{})
	var re *runner.Error
	if !errors.As(err, &re) || re.Code != model.ErrConflict || re.Detail != model.DetailChecksum || re.Message != "section home: checksum differs" {
		t.Fatalf("finish: %#v", err)
	}
	if st, err := cr.State(ctx, "l1", cid); err != nil || st.State != "finished" || st.ID != cid {
		t.Fatalf("state: %+v %v", st, err)
	}
	if err := cr.Abort(ctx, "l1", cid); !errors.As(err, &re) || re.Code != model.ErrUnavailable {
		t.Fatalf("abort: %#v", err)
	}

	// A lost answer is not a *runner.Error: the runner then asks for the state.
	ts.CloseClientConnections()
	down := &Server{links: []StoredLink{{ID: "l1", RelayURL: "http://127.0.0.1:1/", NodeID: "n1", NodeToken: "tok"}}}
	down.cfg.InsecureRelay = true
	if _, err := (cloneRelay{down}).Finish(ctx, "l1", cid, model.CloneFinish{}); err == nil || errors.As(err, &re) {
		t.Fatalf("transport failure: %#v", err)
	}
	if _, err := cr.Prepare(ctx, "nope", cid, model.CloneManifest{}); err == nil {
		t.Fatal("unknown link")
	}
	if err := (cloneRelay{&Server{}}).Abort(ctx, HostLinkID, cid); err == nil {
		t.Fatal("host link without a relay")
	}
}

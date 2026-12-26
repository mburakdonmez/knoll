package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// httpRelay carries the sections through a real HTTP server, as the tunnel does: the answer of the target node arrives only
// when the client and the server let go of the body.
type httpRelay struct {
	*relayStub
	url  string
	sent chan struct{} // a section call reached the target node
}

func newHTTPRelay(t *testing.T, c *cloneTarget) *httpRelay {
	t.Helper()
	h := &httpRelay{relayStub: c.relay, sent: make(chan struct{}, 10)}
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /{cid}/{name}", func(w http.ResponseWriter, req *http.Request) { // as cloneSection of nodeapi
		h.sent <- struct{}{}
		cid := req.PathValue("cid")
		s, err := c.ReceiveCloneSection(c.relay.ctx(req.Context(), cid), cid, req.PathValue("name"), req.Body)
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(model.ErrorBody{Error: ErrorDetail(err)})
			return
		}
		json.NewEncoder(w).Encode(s)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	h.url = srv.URL
	return h
}

func (h *httpRelay) Send(ctx context.Context, _, id, section string, body io.Reader) (out model.CloneSection, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, h.url+"/"+id+"/"+section, body)
	if err != nil {
		return out, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var eb model.ErrorBody
		if err := json.NewDecoder(resp.Body).Decode(&eb); err != nil {
			return out, err
		}
		return out, &Error{Code: eb.Error.Code, Message: eb.Error.Message}
	}
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// The engine of the source node gives no more bytes. Both jobs end, also when the target node ended the clone and its answer
// cannot arrive. The source den runs, and an update of each node can start.
func TestFrozenSourceEngineEndsTheClone(t *testing.T) {
	setFor(t, &cloneReadTimeout, 500*time.Millisecond)
	const cid = "aaaaaaaaad01"
	for name, tc := range map[string]struct{ open, cancel bool }{
		"in the section":                       {},
		"in the section, cancel on the target": {cancel: true},
		"before the first byte":                {open: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCloneTarget(t, Config{})
			relay := newHTTPRelay(t, c)
			a, f, src := stageSource(t, relay)
			if tc.open {
				f.frozenOpen.Store(true)
			} else {
				f.frozenStage.Store(true)
			}
			id := startHomeClone(t, a, src, cid)
			if tc.cancel {
				within(t, "the section", relay.sent)
				c.cancelJob(t, cid)
			}
			if j := waitJob(t, a, id); j.State != model.JobFailed || j.Error != "send home: the runtime of the source den gave no data for 500ms" {
				t.Fatalf("job %+v", j)
			}
			c.leftOnSource(t, a, f.fakeBackend, src)
			hold(t, a.jobs)()
			waitJob(t, c.Runner, c.job(t, cid).ID)
			c.nothing(t, cid)
			hold(t, c.q)()
		})
	}
}

// slowRelay takes the sections only after a time.
type slowRelay struct {
	*httpRelay
	wait time.Duration
}

func (r *slowRelay) Send(ctx context.Context, link, id, section string, body io.Reader) (model.CloneSection, error) {
	time.Sleep(r.wait)
	s, err := r.httpRelay.Send(ctx, link, id, section, body)
	time.Sleep(r.wait)
	if ctx.Err() != nil {
		return s, ctx.Err()
	}
	return s, err
}

// The limit is only for the engine: a slow network and a slow target node do not count.
func TestReadLimitCountsOnlyTheEngine(t *testing.T) {
	setFor(t, &cloneReadTimeout, 500*time.Millisecond)
	c := newCloneTarget(t, Config{})
	a, _, src := stageSource(t, &slowRelay{newHTTPRelay(t, c), 700 * time.Millisecond})
	if j := waitJob(t, a, startHomeClone(t, a, src, "aaaaaaaaad02")); j.State != model.JobDone {
		t.Fatalf("job %+v", j)
	}
}

// The engine of the target node does not end a load. A cancel there ends the job of the source node at once. The job of the
// target node stays until the load ended, and then nothing stays.
func TestHangingLoadOnTheTarget(t *testing.T) {
	const cid = "aaaaaaaaad03"
	setFor(t, &cloneAbortWait, 50*time.Millisecond)
	c := newCloneTarget(t, Config{})
	relay := newHTTPRelay(t, c)
	a, f, src := stageSource(t, relay)
	g := newGate(t)
	c.f.loadGate = func() func() { _ = g.hook(context.Background()); return func() {} }
	res, err := a.Clone(WithCloneGrant(WithLink(context.Background(), "l1"), cid), src, model.CloneRequest{Node: "node-b"})
	if err != nil {
		t.Fatal(err)
	}
	within(t, "the load", g.in)
	c.cancelJob(t, cid)
	if j := waitJob(t, a, res.Job.ID); j.State != model.JobFailed || !strings.HasSuffix(j.Error, "the clone was canceled on the target node") {
		t.Fatalf("job %+v", j)
	}
	c.leftOnSource(t, a, f.fakeBackend, src)
	hold(t, a.jobs)()
	if err := blocks(c.q); err != nil {
		t.Fatal(err)
	}
	g.open()
	if j := waitJob(t, c.Runner, c.job(t, cid).ID); j.State != model.JobCanceled {
		t.Fatalf("job %+v", j)
	}
	c.nothing(t, cid)
}

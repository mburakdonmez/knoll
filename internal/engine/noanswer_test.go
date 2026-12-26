package engine

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// pingPlatform asks a real endpoint, as the end of the probe of each platform does.
type pingPlatform struct {
	*fakePlatform
	ep string
}

func (p pingPlatform) probe(ctx context.Context) probeResult {
	err := pingDocker(ctx, p.ep, "")
	if err == nil {
		return probeResult{Status: model.EngineRunning, Endpoint: p.ep}
	}
	return probeResult{Status: model.EngineStopped, Ping: err}
}

func pingEngine(t *testing.T, handler http.HandlerFunc) (b *builtin, sock string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "kn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock = filepath.Join(dir, "s")
	if handler != nil {
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: handler}
		go srv.Serve(ln)
		t.Cleanup(func() { srv.Close() })
	}
	return newBuiltin(pingPlatform{&fakePlatform{}, "unix://" + sock}), sock
}

func hangs(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

// A caller that goes away during the ping, for example the look that Check again replaces, says nothing about the engine.
func TestCanceledPingIsNotStopped(t *testing.T) {
	b, _ := pingEngine(t, hangs)
	for range 3 {
		if err := b.Do(context.Background(), model.EngineActionRequest{Action: model.EngineActionRefresh}); err != nil {
			t.Fatal(err)
		}
		if _, err := b.DockerHost(canceledSoon(t)); !errors.Is(err, ErrNoAnswer) {
			t.Fatalf("a canceled call: %v", err)
		}
		if b.Info(canceledSoon(t)).Status == model.EngineStopped {
			t.Fatal("a canceled call says that the engine is stopped")
		}
	}
	if _, err := b.DockerHost(context.Background()); !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("the next call: %v", err)
	}
}

func canceledSoon(t *testing.T) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, cancel)
	t.Cleanup(cancel)
	return ctx
}

func TestWhatThePingProves(t *testing.T) {
	for name, c := range map[string]struct {
		handler http.HandlerFunc
		want    error
	}{
		"no socket": {nil, ErrNotRunning},
		"closed without an answer": {func(w http.ResponseWriter, _ *http.Request) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		}, ErrNotRunning},
		"half an answer": {func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "2")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, ErrNoAnswer},
		"HTTP 503": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }, ErrNoAnswer},
	} {
		t.Run(name, func(t *testing.T) {
			b, _ := pingEngine(t, c.handler)
			if _, err := b.DockerHost(context.Background()); !errors.Is(err, c.want) {
				t.Errorf("DockerHost = %v, want %v", err, c.want)
			}
		})
	}
}

// The advice for an engine that does not answer is to stop it, so the stop must do its work.
func TestStopOfAnEngineThatHangs(t *testing.T) {
	b, _ := pingEngine(t, hangs)
	if a := b.Info(context.Background()).Actions; !slices.Contains(a, model.EngineActionStop) || slices.Contains(a, model.EngineActionStart) {
		t.Errorf("actions %v", a)
	}
	do(t, b, model.EngineActionStop)
	if calls := b.p.(pingPlatform).calls; !slices.Equal(calls, []string{"stop"}) {
		t.Errorf("calls of the platform: %v", calls)
	}
	// An engine that is stopped needs no stop.
	b, _ = pingEngine(t, nil)
	do(t, b, model.EngineActionStop)
	if calls := b.p.(pingPlatform).calls; len(calls) != 0 {
		t.Errorf("calls of the platform: %v", calls)
	}
}

// "Stopped" and "an action of Knoll runs" are two reasons: only after the first one, the engine does not come back soon.
func TestWhyTheEngineDoesNotRun(t *testing.T) {
	ctx := context.Background()
	b, _ := pingEngine(t, nil)
	if _, err := b.DockerHost(ctx); !errors.Is(err, ErrNotRunning) || errors.Is(err, ErrBusy) {
		t.Errorf("stopped: %v", err)
	}
	for name, busy := range map[string]*bool{"a configuration update": &b.upgrading, "a gVisor update": &b.gvisorBusy} {
		b.mu.Lock()
		*busy = true
		b.mu.Unlock()
		if _, err := b.DockerHost(ctx); !errors.Is(err, ErrBusy) || !errors.Is(err, ErrNotRunning) { // also right after a probe
			t.Errorf("%s: %v", name, err)
		}
		b.mu.Lock()
		*busy = false
		b.invalidateLocked()
		b.mu.Unlock()
	}
	gate := make(chan struct{})
	b.p.(pingPlatform).gate = gate
	if err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionStart}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.DockerHost(ctx); !errors.Is(err, ErrBusy) || !errors.Is(err, ErrNotRunning) {
		t.Errorf("a start: %v", err)
	}
	close(gate)
	b.wait()
}

package main

import (
	"context"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
)

// restartHub is a local hub that can stop and start again on the same
// address, in front of a fake node that keeps running.
type restartHub struct {
	t    *testing.T
	node *apiclienttest.Hub
	home string
	addr string
	srv  *httptest.Server
	end  context.CancelFunc

	mu    sync.RWMutex // held while the hub is swapped
	h     *hub.Hub
	token string // "" takes every token
	old   bool   // answers GET /me like a hub of 0.3.1
	fault func(w http.ResponseWriter, r *http.Request, next http.Handler)
}

func newRestartHub(t *testing.T) *restartHub {
	t.Helper()
	r := &restartHub{t: t, node: newHub(t), home: tempDir(t), addr: "127.0.0.1:0"}
	r.start()
	t.Cleanup(func() {
		if r.srv != nil {
			r.stop()
		}
	})
	return r
}

func (r *restartHub) url() string { return "http://" + r.addr }

func (r *restartHub) newHub() *hub.Hub {
	r.t.Helper()
	h, err := hub.New(hub.Config{Backend: hubBackend{r.node}, Home: r.home})
	if err != nil {
		r.t.Fatal(err)
	}
	return h
}

func (r *restartHub) start() {
	r.t.Helper()
	ln, err := net.Listen("tcp", r.addr)
	if err != nil {
		r.t.Fatal(err)
	}
	r.addr = ln.Addr().String()
	r.mu.Lock()
	r.h = r.newHub()
	r.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	r.end = cancel
	r.srv = httptest.NewUnstartedServer(r)
	_ = r.srv.Listener.Close()
	r.srv.Listener = ln
	r.srv.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	r.srv.Start()
}

// stop ends the hub as the end of its process does: no listener, no
// connections, no holds.
func (r *restartHub) stop() {
	r.end()
	r.srv.CloseClientConnections()
	r.srv.Close()
	r.h.Close()
	r.srv = nil
}

// swap restarts the hub between two requests: no client sees an outage.
func (r *restartHub) swap() {
	r.t.Helper()
	next := r.newHub()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.h.Close()
	r.h, r.old = next, false
}

func (r *restartHub) current() *hub.Hub {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.h
}

func (r *restartHub) setFault(f func(http.ResponseWriter, *http.Request, http.Handler)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fault = f
}

// arrivals sends each request that match accepts to the channel, when it arrives.
func (r *restartHub) arrivals(match func(*http.Request) bool) <-chan struct{} {
	ch := make(chan struct{}, 10000)
	r.setFault(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
		if match(req) {
			ch <- struct{}{}
		}
		next.ServeHTTP(w, req)
	})
	return ch
}

// tries gets one value for each try of a command in an outage: it starts with GET /me.
func (r *restartHub) tries() <-chan struct{} {
	return r.arrivals(func(req *http.Request) bool { return req.URL.Path == "/api/v1/me" })
}

// reads gets one value for each read of a forward or an entrance.
func (r *restartHub) reads() <-chan struct{} {
	return r.arrivals(func(req *http.Request) bool {
		return req.Method == http.MethodGet && (strings.HasPrefix(req.URL.Path, "/api/v1/entrances/") || strings.HasPrefix(req.URL.Path, "/api/v1/local/forwards/"))
	})
}

func waitArrivals(t *testing.T, ch <-chan struct{}, n int) {
	t.Helper()
	for range n {
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatal("no more requests")
		}
	}
}

// nodeAPI is a client of the fake node, past the hub.
func (r *restartHub) nodeAPI() *apiclient.Client { return apiclient.New(r.node.URL(), r.node.Token) }

// intoArgs adds --into desk to args.
func intoArgs(into bool, args ...string) []string {
	if into {
		return append(args, "--into", "desk")
	}
	return args
}

func intoName(into bool) string {
	if into {
		return "into"
	}
	return "machine"
}

func (r *restartHub) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.RLock()
	h, token, old, fault := r.h, r.token, r.old, r.fault
	r.mu.RUnlock()
	switch {
	case req.URL.Path == "/healthz":
		return
	case token != "" && req.Header.Get("Authorization") != "Bearer "+token:
		apiError(w, http.StatusUnauthorized, model.ErrUnauthorized, "local token required")
	case fault != nil:
		fault(w, req, h)
	case old && req.URL.Path == "/api/v1/me":
		_ = json.NewEncoder(w).Encode(model.Me{Context: "local", Version: "0.3.1", APIFeatures: model.HubFeatures()})
	default:
		h.ServeHTTP(w, req)
	}
}

func apiError(w http.ResponseWriter, status int, code, msg string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(model.ErrorBody{Error: model.ErrorDetail{Code: code, Message: msg}})
}

// shortForwardTimes makes the times of the watch short for a test.
func shortForwardTimes(t *testing.T, limit, grace time.Duration) {
	t.Helper()
	w, l, g, r, c, h := forwardWatch, forwardRetryLimit, forwardStartGrace, forwardReadLimit, forwardCreateLimit, forwardHoldWait
	forwardWatch, forwardRetryLimit, forwardStartGrace = 10*time.Millisecond, limit, grace
	forwardHoldWait = 10 * time.Second // the machine of the test can be slow
	t.Cleanup(func() {
		forwardWatch, forwardRetryLimit, forwardStartGrace, forwardReadLimit, forwardCreateLimit, forwardHoldWait = w, l, g, r, c, h
	})
}

// background runs cmd until the end of the test. Call shortForwardTimes before it.
func background(t *testing.T, cmd *cobra.Command) (cancel context.CancelFunc, done <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	res, finished := make(chan error, 1), make(chan struct{})
	var end error
	go func() {
		defer close(finished)
		end = cmd.ExecuteContext(ctx)
		res <- end
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
			if t.Failed() {
				t.Logf("the command ended with: %v", end)
			}
		case <-time.After(15 * time.Second):
			t.Error("the command did not end")
		}
	})
	return cancel, res
}

// waitUp waits until the forwards of a command are up. It fails at once when the command ends.
func waitUp(t *testing.T, out *lineBuffer, done <-chan error) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(out.String(), "Ctrl-C stops it"); time.Sleep(time.Millisecond) {
		select {
		case err := <-done:
			t.Fatalf("the command ended before its forwards were up: %v\n%s", err, out.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the forwards are not up:\n%s", out.String())
		}
	}
}

// waitReleased waits until the node saw the end of each hold.
func (r *restartHub) waitReleased() {
	r.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); len(r.node.HeldEntrances()) != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("still held: %v", r.node.HeldEntrances())
		}
	}
}

// forwardTo runs `den forward` with args on the hub and waits until it is up.
func (r *restartHub) forwardTo(args ...string) (out *lineBuffer, cancel context.CancelFunc, done <-chan error) {
	r.t.Helper()
	out = &lineBuffer{}
	cancel, done = background(r.t, portsRootURL(r.t, r.url(), "x", out, io.Discard, append([]string{"forward"}, args...)...))
	waitUp(r.t, out, done)
	return out, cancel, done
}

func portSpec(remote, local int) string { return strconv.Itoa(remote) + ":" + strconv.Itoa(local) }

// freePort returns a free TCP and UDP port below the ephemeral ports, so no
// client connection takes it while the hub is away. A port that answers is
// not free: a program can listen on all addresses, and a listen on 127.0.0.1
// still works on macOS.
func freePort(t *testing.T) int {
	t.Helper()
	for range 1000 {
		port := 20000 + rand.IntN(10000)
		if c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second); err == nil {
			_ = c.Close()
			continue
		}
		ln, err := listenLocal(port)
		if err != nil {
			continue
		}
		pc, err := net.ListenPacket("udp", ln.Addr().String())
		_ = ln.Close()
		if err == nil {
			_ = pc.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

func listenLocal(port int) (net.Listener, error) {
	return net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
}

func wantEcho(t *testing.T, port int) {
	t.Helper()
	c := dialLocal(t, "127.0.0.1:"+strconv.Itoa(port))
	if _, err := c.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	_ = c.CloseWrite()
	if got, err := io.ReadAll(c); err != nil || string(got) != "abc" {
		t.Fatalf("echo %q, %v", got, err)
	}
}

func wantClosed(t *testing.T, port int) {
	t.Helper()
	if c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second); err == nil {
		c.Close()
		t.Fatalf("port %d still listens", port)
	}
}

func wantError(t *testing.T, done <-chan error, parts ...string) {
	t.Helper()
	err := waitDone(t, done)
	for _, p := range parts {
		if err == nil || !strings.Contains(err.Error(), p) {
			t.Fatalf("want an error with %q, got %v", p, err)
		}
	}
}

func wantCount(t *testing.T, out *lineBuffer, text string, n int) {
	t.Helper()
	if got := strings.Count(out.String(), text); got != n {
		t.Fatalf("want %q %d times, got %d:\n%s", text, n, got, out.String())
	}
}

func TestForwardHubRestart(t *testing.T) {
	for _, name := range []string{"outage", "outage of a 0.3.1 hub", "between two polls", "between two reads", "upgrade from 0.3.1 between two polls"} {
		t.Run(name, func(t *testing.T) {
			shortForwardTimes(t, time.Minute, 0)
			r := newRestartHub(t)
			r.old = strings.Contains(name, "0.3.1")
			// The den port is in use here, so the hub picks another local port.
			auto, tcp, udp := freePort(t), freePort(t), freePort(t)
			busy, err := listenLocal(auto)
			if err != nil {
				t.Fatal(err)
			}
			defer busy.Close()
			out, cancel, done := r.forwardTo("dev", portSpec(8000, tcp), portSpec(53, udp)+"/udp", strconv.Itoa(auto))
			before := hubForwardsList(t, r.url())
			if len(before) != 3 || before[2].LocalPort == auto {
				t.Fatalf("forwards before the restart: %+v", before)
			}
			_ = busy.Close()

			if strings.HasPrefix(name, "outage") {
				r.stop()
				out.waitMatch(t, `The Knoll hub at 127\.0\.0\.1:\d+ does not answer: [^/\n]+\. Trying again for 1 minute\.\n`)
				r.start()
			} else if name == "between two reads" {
				var once sync.Once
				second := before[1].ID
				r.setFault(func(w http.ResponseWriter, req *http.Request, _ http.Handler) {
					if strings.HasSuffix(req.URL.Path, "/"+second) {
						once.Do(r.swap)
					}
					r.current().ServeHTTP(w, req)
				})
			} else {
				r.swap()
			}
			for _, f := range before {
				out.waitMatch(t, `Forwarding again 127\.0\.0\.1:`+strconv.Itoa(f.LocalPort)+` -> dev:`+strconv.Itoa(f.RemotePort)+`(/udp)? \(ephemeral, id \w+\)\n`)
			}
			after := hubForwardsList(t, r.url())
			if len(after) != len(before) {
				t.Fatalf("want one forward for each port: %+v", after)
			}
			byPort := func(a, b model.Forward) int { return a.RemotePort - b.RemotePort }
			auto = before[2].LocalPort
			slices.SortFunc(before, byPort)
			slices.SortFunc(after, byPort)
			for i, f := range after {
				b := before[i]
				if f.ID == b.ID || f.LocalPort != b.LocalPort || f.RemotePort != b.RemotePort || f.Protocol != b.Protocol || f.Bind != b.Bind ||
					f.OwnerPID != os.Getpid() || f.Mode != model.ForwardEphemeral || f.State != model.ForwardListening {
					t.Fatalf("forward %d: before %+v, after %+v", i, b, f)
				}
			}
			wantEcho(t, auto)
			wantEcho(t, tcp)
			cancel()
			if err := waitDone(t, done); err != nil {
				t.Fatalf("Ctrl-C must exit 0: %v", err)
			}
			if fs := hubForwardsList(t, r.url()); len(fs) != 0 {
				t.Fatalf("Ctrl-C must remove the new forwards: %+v", fs)
			}
			if ps := r.node.Ports(devID); len(ps) != 0 {
				t.Fatalf("Ctrl-C must remove the den ports that the first hub added: %+v", ps)
			}
			wantCount(t, out, "Forwarding again", 3)
			if strings.HasPrefix(name, "outage") {
				wantCount(t, out, "Trying again", 1)
			}
		})
	}
}

// A hub that stops closes its forwards first and answers for a moment more.
func TestForwardHubAnswersWhileItStops(t *testing.T) {
	shortForwardTimes(t, time.Minute, 0)
	r := newRestartHub(t)
	out, _, _ := r.forwardTo("dev", portSpec(8000, freePort(t)))
	r.h.Close()
	out.waitMatch(t, `The Knoll hub is not ready: the hub stops`)
	r.stop()
	r.start()
	out.waitMatch(t, `Forwarding again`)
	wantCount(t, out, "is gone", 0)
}

func TestForwardHubGone(t *testing.T) {
	for name, tc := range map[string]struct {
		fault func(http.ResponseWriter, *http.Request, http.Handler)
		want  string
	}{
		"no listener": {nil, "200ms: the Knoll hub did not answer: "},
		"no answer":   {func(_ http.ResponseWriter, r *http.Request, _ http.Handler) { <-r.Context().Done() }, "200ms: the Knoll hub did not answer"},
		"502": {func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
			apiError(w, http.StatusBadGateway, model.ErrUnavailable, "bad gateway")
		}, "200ms: bad gateway"},
	} {
		for _, into := range []bool{false, true} {
			t.Run(name+map[bool]string{true: " into"}[into], func(t *testing.T) {
				shortForwardTimes(t, 200*time.Millisecond, 0)
				if name == "no answer" {
					forwardReadLimit = 500 * time.Millisecond
				}
				r := newRestartHub(t)
				args := []string{"dev", portSpec(8000, freePort(t))}
				if into {
					args = append(args, "--into", "desk")
				}
				out, _, done := r.forwardTo(args...)
				if tc.fault == nil {
					r.stop()
				} else {
					r.setFault(tc.fault)
				}
				err := waitDone(t, done)
				if err == nil || !strings.Contains(err.Error(), "did not come back in "+tc.want) || strings.Contains(err.Error(), "/api/") {
					t.Fatalf("want an error with %q, got %v", tc.want, err)
				}
				wantCount(t, out, "Trying again", 1)
			})
		}
	}
}

func TestForwardRefusedAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(r *restartHub, port int)
		want   []string
	}{
		{"den stopped", func(r *restartHub, _ int) {
			r.node.UpdateDen("n1", devID, func(b *model.Den) { b.State = model.StateStopped })
		}, []string{"den dev is stopped"}},
		{"den removed", func(r *restartHub, _ int) {
			if err := apiclient.New(r.node.URL(), r.node.Token).DeleteDen(r.t.Context(), "n1", devID); err != nil {
				r.t.Fatal(err)
			}
		}, []string{"not found"}},
		{"no permission", func(r *restartHub, _ int) {
			r.node.UpdateDen("n1", devID, func(b *model.Den) { b.Allowed = []string{model.ActionView} })
		}, []string{"missing permission forward"}},
		{"local port in use", func(r *restartHub, port int) {
			ln, err := listenLocal(port)
			if err != nil {
				r.t.Fatal(err)
			}
			r.t.Cleanup(func() { ln.Close() })
		}, []string{"is in use by another program", "cannot forward 127.0.0.1:"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shortForwardTimes(t, time.Minute, 50*time.Millisecond)
			r := newRestartHub(t)
			first, second := freePort(t), freePort(t)
			out, _, done := r.forwardTo("dev", portSpec(8000, first), portSpec(8001, second))
			r.stop()
			out.waitMatch(t, `Trying again`)
			tc.change(r, second)
			r.start()
			wantError(t, done, tc.want...)
			if fs := hubForwardsList(t, r.url()); len(fs) != 0 {
				t.Fatalf("the command must stop its other forwards: %+v", fs)
			}
			wantClosed(t, first)
		})
	}
}

// A node that just started can show a running den as stopped.
func TestForwardWaitsForDen(t *testing.T) {
	for name, tc := range map[string]struct {
		grace time.Duration
		err   string
	}{
		"in the first seconds":             {time.Minute, ""},
		"while its runtime is not running": {0, "The Docker runtime is not running."},
	} {
		t.Run(name, func(t *testing.T) {
			shortForwardTimes(t, time.Minute, tc.grace)
			r := newRestartHub(t)
			port := freePort(t)
			out, _, _ := r.forwardTo("dev", portSpec(8000, port))
			r.stop()
			out.waitMatch(t, `Trying again`)
			r.node.UpdateDen("n1", devID, func(b *model.Den) { b.State, b.Error = model.StateStopped, tc.err })
			tries := r.tries()
			r.start()
			waitArrivals(t, tries, 3)
			r.node.UpdateDen("n1", devID, func(b *model.Den) { b.State, b.Error = model.StateRunning, "" })
			out.waitMatch(t, `Forwarding again`)
			wantEcho(t, port)
			wantCount(t, out, "Trying again", 1)
		})
	}
}

func TestForwardCtrlCInOutage(t *testing.T) {
	for _, hang := range []bool{false, true} {
		shortForwardTimes(t, time.Hour, 0)
		r := newRestartHub(t)
		out, cancel, done := r.forwardTo("dev", portSpec(8000, freePort(t)))
		r.setFault(func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
			apiError(w, http.StatusServiceUnavailable, model.ErrUnavailable, "not yet")
		})
		out.waitMatch(t, `Trying again`)
		if hang {
			hangs := make(chan struct{}, 100)
			r.setFault(func(_ http.ResponseWriter, req *http.Request, _ http.Handler) {
				hangs <- struct{}{}
				<-req.Context().Done()
			})
			<-hangs
		}
		start := time.Now()
		cancel()
		if err := waitDone(t, done); err != nil {
			t.Fatalf("Ctrl-C must exit 0: %v", err)
		}
		if d := time.Since(start); d > 4*time.Second {
			t.Fatalf("Ctrl-C took %s", d)
		}
	}
}

func TestForwardShortErrorKeepsForward(t *testing.T) {
	shortForwardTimes(t, time.Minute, 0)
	r := newRestartHub(t)
	out, _, done := r.forwardTo("dev", portSpec(8000, freePort(t)))
	before := hubForwardsList(t, r.url())
	r.setFault(func(http.ResponseWriter, *http.Request, http.Handler) { panic(http.ErrAbortHandler) })
	out.waitMatch(t, `The Knoll hub at \S+ does not answer: [^/\n]+\. Trying`)
	r.setFault(nil)
	out.waitMatch(t, `The Knoll hub answers again\.\n`)
	if after := hubForwardsList(t, r.url()); len(after) != 1 || after[0].ID != before[0].ID {
		t.Fatalf("before %+v, after %+v", before, after)
	}

	// A user who removes it in an outage of the same hub removed it.
	r.setFault(func(http.ResponseWriter, *http.Request, http.Handler) { panic(http.ErrAbortHandler) })
	for strings.Count(out.String(), "does not answer") < 2 {
		time.Sleep(time.Millisecond)
	}
	del := httptest.NewRecorder()
	r.h.ServeHTTP(del, httptest.NewRequest(http.MethodDelete, "/api/v1/local/forwards/"+before[0].ID, nil))
	if del.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", del.Code, del.Body)
	}
	r.setFault(nil)
	wantError(t, done, "no forwarded port is left")
	wantCount(t, out, "Forwarding again", 0)
}

func TestForwardLostCreateAnswer(t *testing.T) {
	for _, into := range []bool{false, true} {
		t.Run(map[bool]string{false: "machine", true: "into"}[into], func(t *testing.T) {
			shortForwardTimes(t, time.Minute, 0)
			r := newRestartHub(t)
			args := []string{"dev", portSpec(8000, freePort(t))}
			if into {
				args = append(args, "--into", "desk")
			}
			out, _, _ := r.forwardTo(args...)
			r.stop()
			var mu sync.Mutex
			creates := 0
			r.fault = func(w http.ResponseWriter, req *http.Request, next http.Handler) {
				if req.Method != http.MethodPost {
					next.ServeHTTP(w, req)
					return
				}
				mu.Lock()
				creates++
				mu.Unlock()
				next.ServeHTTP(httptest.NewRecorder(), req)
				panic(http.ErrAbortHandler)
			}
			r.start()
			out.waitMatch(t, `Forwarding again`)
			mu.Lock()
			defer mu.Unlock()
			if creates != 1 {
				t.Fatalf("want 1 create, got %d", creates)
			}
			if into {
				if es, held := r.node.Entrances("n1"), r.node.HeldEntrances(); len(es) != 1 || len(held) != 1 {
					t.Fatalf("entrances %+v, held %v", es, held)
				}
			} else if fs := hubForwardsList(t, r.url()); len(fs) != 1 {
				t.Fatalf("forwards: %+v", fs)
			}
		})
	}
}

func TestForwardRemovedByUserStaysRemoved(t *testing.T) {
	for _, old := range []bool{false, true} {
		for _, into := range []bool{false, true} {
			shortForwardTimes(t, time.Minute, time.Minute)
			r := newRestartHub(t)
			r.old = old
			args := []string{"dev", portSpec(8000, freePort(t))}
			if into {
				args = append(args, "--into", "desk")
			}
			out, _, done := r.forwardTo(args...)
			var err error
			if c := apiclient.New(r.url(), "x"); into {
				err = c.RemoveEntrance(t.Context(), out.waitMatch(t, `ref (\S+)\)`)[1])
			} else {
				err = c.DeleteForward(t.Context(), out.waitMatch(t, `id (\w+)\)`)[1])
			}
			if err != nil {
				t.Fatal(err)
			}
			wantError(t, done, "no forwarded port is left")
			switch {
			case into:
				wantCount(t, out, "is gone (somebody stopped or removed it, or a den is gone)\n", 1)
			case old: // this hub does not tell a restart
				wantCount(t, out, "is gone (somebody stopped or removed it, or the hub restarted)\n", 1)
			default:
				wantCount(t, out, "is gone (somebody stopped or removed it)\n", 1)
			}
			wantCount(t, out, "again", 0)
		}
	}
}

func TestForwardIntoHubRestart(t *testing.T) {
	for _, name := range []string{"outage", "outage of a 0.3.1 hub", "entrance still on the node"} {
		t.Run(name, func(t *testing.T) {
			shortForwardTimes(t, time.Minute, 0)
			r := newRestartHub(t)
			r.old = strings.Contains(name, "0.3.1")
			survives := strings.HasPrefix(name, "entrance")
			if survives {
				r.node.KeepUnheldEntrances()
			}
			out, cancel, done := r.forwardTo("dev", "5432", "53:5353/udp", "--into", "desk")
			before := r.node.Entrances("n1")
			r.stop()
			out.waitMatch(t, `Trying again`)
			r.waitReleased()
			r.start()
			if survives {
				out.waitMatch(t, `The Knoll hub answers again`)
			} else {
				out.waitMatch(t, `Forwarding again desk:5432 -> dev:5432 \(ephemeral, ref n:n1:be_\w+\)\n`)
				out.waitMatch(t, `Forwarding again desk:5353 -> dev:53/udp \(ephemeral, ref n:n1:be_\w+\)\n`)
			}
			after := r.node.Entrances("n1")
			if len(after) != 2 || len(r.node.HeldEntrances()) != 2 {
				t.Fatalf("entrances %+v, held %v", after, r.node.HeldEntrances())
			}
			for i, e := range after {
				if b := before[i]; (e.ID == b.ID) != survives || e.Port != b.Port || e.Protocol != b.Protocol || e.Bind != b.Bind {
					t.Fatalf("before %+v, after %+v", b, e)
				}
			}
			cancel()
			if err := waitDone(t, done); err != nil {
				t.Fatalf("Ctrl-C must exit 0: %v", err)
			}
			if es := r.node.Entrances("n1"); len(es) != 0 {
				t.Fatalf("Ctrl-C must remove the entrances: %+v", es)
			}
		})
	}
}

// The port of another entrance is a refusal, but only after the old listener had time to end.
func TestForwardIntoPortTaken(t *testing.T) {
	shortForwardTimes(t, time.Minute, 50*time.Millisecond)
	r := newRestartHub(t)
	out, _, done := r.forwardTo("dev", "5432", "8000", "--into", "desk") // 5432 comes back, 8000 does not
	r.stop()
	out.waitMatch(t, `Trying again`)
	for len(r.node.Entrances("n1")) != 0 {
		time.Sleep(time.Millisecond)
	}
	c := apiclient.New(r.node.URL(), r.node.Token)
	if _, err := c.CreateDenEntrance(t.Context(), "n1", deskID, model.EntranceRequest{Den: devID, RemotePort: 1, Port: 8000, CreatedBy: model.ForwardByUI}); err != nil {
		t.Fatal(err)
	}
	r.start()
	wantError(t, done, "cannot forward desk:8000 -> dev:8000 again", "port 8000 is in use in den desk")
	if es := r.node.Entrances("n1"); len(es) != 1 || es[0].RemotePort != 1 {
		t.Fatalf("only the entrance of the other user must stay: %+v", es)
	}
	wantCount(t, out, "Stopped desk:5432", 1)
	wantCount(t, out, "Stopped desk:8000", 0) // it did not come back, so nobody stopped it
}

// A restart can give the hub of the home folder a new address and token.
func TestForwardNewAddressAndToken(t *testing.T) {
	shortForwardTimes(t, time.Minute, 0)
	r := newRestartHub(t)
	r.mu.Lock()
	r.token = "one"
	r.mu.Unlock()
	out := &lineBuffer{}
	cmd := portsRootURL(t, "", "", out, io.Discard, "forward", "dev", portSpec(8000, freePort(t)))
	home := os.Getenv("KNOLL_HOME")
	t.Setenv("KNOLL_LISTEN", "")
	save := func() {
		for name, text := range map[string]string{"local-token": r.token, "config.json": `{"listen":"` + r.addr + `"}`} {
			if err := os.WriteFile(filepath.Join(home, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	save()
	_, done := background(t, cmd)
	waitUp(t, out, done)
	r.stop()
	out.waitMatch(t, `Trying again`)
	r.addr, r.token = "127.0.0.1:0", "two"
	r.start()
	save()
	out.waitMatch(t, `Forwarding again`)

	// A token that the home folder does not have is a refusal.
	r.mu.Lock()
	r.token = "three"
	r.mu.Unlock()
	wantError(t, done, "the Knoll hub at "+r.addr+" refused the token", "Run the command again with the token of the hub")
}

// cutProxy is the network between the command and its hub.
type cutProxy struct {
	addr, to string
	mu       sync.Mutex
	ln       net.Listener
	conns    []net.Conn
}

func newCutProxy(t *testing.T, to string) *cutProxy {
	t.Helper()
	p := &cutProxy{addr: "127.0.0.1:0", to: to}
	p.up(t)
	t.Cleanup(p.down)
	return p
}

func (p *cutProxy) up(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.ln, p.addr = ln, ln.Addr().String()
	p.mu.Unlock()
	go func() {
		for {
			a, err := ln.Accept()
			if err != nil {
				return
			}
			b, err := net.Dial("tcp", p.to)
			if err != nil {
				a.Close()
				continue
			}
			p.mu.Lock()
			if p.ln != ln {
				a.Close()
				b.Close()
			}
			p.conns = append(p.conns, a, b)
			p.mu.Unlock()
			pipe := func(dst, src net.Conn) {
				_, _ = io.Copy(dst, src)
				dst.Close()
				src.Close()
			}
			go pipe(a, b)
			go pipe(b, a)
		}
	}()
}

func (p *cutProxy) down() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln == nil {
		return
	}
	p.ln.Close()
	for _, c := range p.conns {
		c.Close()
	}
	p.ln, p.conns = nil, nil
}

// A cut of the hold ends the entrance on the node. That is no removal by a user.
func TestForwardIntoCutHold(t *testing.T) {
	nodeAway := func(w http.ResponseWriter, req *http.Request, next http.Handler) {
		if strings.HasPrefix(req.URL.Path, "/api/v1/entrances") {
			apiError(w, http.StatusBadGateway, model.ErrUnavailable, "node did not answer")
			return
		}
		next.ServeHTTP(w, req)
	}
	for name, cut := range map[string]struct {
		do    func(t *testing.T, r *restartHub, p *cutProxy, out *lineBuffer)
		tries int
	}{
		"network between the command and the hub": {func(t *testing.T, r *restartHub, p *cutProxy, out *lineBuffer) {
			p.down()
			out.waitMatch(t, `Trying again`)
			for len(r.node.Entrances("n1")) != 0 {
				time.Sleep(time.Millisecond)
			}
			p.up(t)
		}, 1},
		"node away for a time": {func(t *testing.T, r *restartHub, _ *cutProxy, out *lineBuffer) {
			r.setFault(nodeAway)
			out.waitMatch(t, `Trying again`)
			r.node.CutHolds()
			for len(r.node.Entrances("n1")) != 0 {
				time.Sleep(time.Millisecond)
			}
			r.setFault(nil)
		}, 1},
		"between two polls":     {func(_ *testing.T, r *restartHub, _ *cutProxy, _ *lineBuffer) { r.node.CutHolds() }, 0},
		"hold still looks open": {func(_ *testing.T, r *restartHub, _ *cutProxy, _ *lineBuffer) { r.node.ForgetEntrances() }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			shortForwardTimes(t, time.Minute, time.Minute)
			if name == "hold still looks open" {
				forwardHoldWait = 20 * time.Millisecond
			}
			r := newRestartHub(t)
			p := newCutProxy(t, r.addr)
			out := &lineBuffer{}
			cancel, done := background(t, portsRootURL(t, "http://"+p.addr, "x", out, io.Discard, "forward", "dev", "5432", "--into", "desk"))
			waitUp(t, out, done)
			before := r.node.Entrances("n1")
			cut.do(t, r, p, out)
			out.waitMatch(t, `Forwarding again desk:5432 -> dev:5432 \(ephemeral, ref n:n1:be_\w+\)\n`)
			after := r.node.Entrances("n1")
			if len(after) != 1 || after[0].ID == before[0].ID || after[0].Port != 5432 || !slices.Contains(r.node.HeldEntrances(), after[0].ID) {
				t.Fatalf("before %+v, after %+v, held %v", before, after, r.node.HeldEntrances())
			}
			cancel()
			if err := waitDone(t, done); err != nil {
				t.Fatalf("Ctrl-C must exit 0: %v", err)
			}
			wantCount(t, out, "is gone (", 0)
			wantCount(t, out, "Trying again", cut.tries)
			wantCount(t, out, "Forwarding again", 1)
		})
	}

	// The node says it when a user removes the entrance, also while the command cannot read it.
	t.Run("removed by a user", func(t *testing.T) {
		shortForwardTimes(t, time.Minute, time.Minute)
		r := newRestartHub(t)
		out, _, done := r.forwardTo("dev", "5432", "--into", "desk")
		r.setFault(nodeAway)
		out.waitMatch(t, `Trying again`)
		if err := r.nodeAPI().RemoveDenEntrance(t.Context(), "n1", deskID, r.node.Entrances("n1")[0].ID); err != nil {
			t.Fatal(err)
		}
		r.setFault(nil)
		wantError(t, done, "no forwarded port is left")
		wantCount(t, out, "Forwarding again", 0)
		wantCount(t, out, "The node is not available: node did not answer. Trying again for 1 minute.\n", 1)
		wantCount(t, out, "The node is available again.\n", 1)
	})
}

// A hub of 0.3.1 forgets its forwards, and the new version answers a moment later.
func TestForwardUpgradeAfterNotFound(t *testing.T) {
	shortForwardTimes(t, time.Minute, 0)
	r := newRestartHub(t)
	r.old = true
	out, _, _ := r.forwardTo("dev", portSpec(8000, freePort(t)), portSpec(8001, freePort(t)))
	var mu sync.Mutex
	me := 0
	r.setFault(func(w http.ResponseWriter, req *http.Request, _ http.Handler) {
		mu.Lock()
		defer mu.Unlock()
		if req.URL.Path == "/api/v1/me" {
			if me++; me == 2 {
				r.swap()
			}
		}
		switch {
		case me >= 2:
			r.current().ServeHTTP(w, req)
		case req.URL.Path == "/api/v1/me":
			_ = json.NewEncoder(w).Encode(model.Me{Context: "local", Version: "0.3.1", APIFeatures: model.HubFeatures()})
		default:
			apiError(w, http.StatusNotFound, model.ErrNotFound, "no forward")
		}
	})
	out.waitMatch(t, `Forwarding again \S+ -> dev:8000`)
	out.waitMatch(t, `Forwarding again \S+ -> dev:8001`)
	wantCount(t, out, "is gone (", 0)
	if fs := hubForwardsList(t, r.url()); len(fs) != 2 {
		t.Fatalf("forwards: %+v", fs)
	}
}

// A user removes a forward that came back, while another port is not ready.
func TestForwardRemovedAfterRestart(t *testing.T) {
	shortForwardTimes(t, time.Minute, 0)
	r := newRestartHub(t)
	out, _, _ := r.forwardTo("dev", portSpec(8000, freePort(t)), portSpec(8001, freePort(t)))
	r.stop()
	out.waitMatch(t, `Trying again`)
	r.setFault(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
		if req.Method == http.MethodPost {
			body, _ := io.ReadAll(req.Body)
			if strings.Contains(string(body), `"remote_port":8001`) {
				apiError(w, http.StatusServiceUnavailable, model.ErrUnavailable, "node is offline")
				return
			}
			req.Body = io.NopCloser(strings.NewReader(string(body)))
		}
		next.ServeHTTP(w, req)
	})
	r.start()
	id := out.waitMatch(t, `Forwarding again \S+ -> dev:8000 \(ephemeral, id (\w+)\)`)[1]
	if err := apiclient.New(r.url(), "x").DeleteForward(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	out.waitMatch(t, `dev:8000: the forward `+id+` is gone \(`)
	r.setFault(nil)
	out.waitMatch(t, `Forwarding again \S+ -> dev:8001`)
	if fs := hubForwardsList(t, r.url()); len(fs) != 1 || fs[0].RemotePort != 8001 {
		t.Fatalf("the removed forward must stay removed: %+v", fs)
	}
}

// A new registration has the values of the last read, not the ones of the command line.
func TestForwardKeepsEdits(t *testing.T) {
	restart := func(t *testing.T, r *restartHub, out *lineBuffer) {
		waitArrivals(t, r.reads(), 2) // the first read after the edit is complete
		r.stop()
		out.waitMatch(t, `Trying again`)
		for len(r.node.Entrances("n1")) != 0 {
			time.Sleep(time.Millisecond)
		}
		r.start()
	}
	t.Run("machine", func(t *testing.T) {
		shortForwardTimes(t, time.Minute, 0)
		r := newRestartHub(t)
		out, _, _ := r.forwardTo("dev", portSpec(53, freePort(t))+"/udp")
		id := hubForwardsList(t, r.url())[0].ID
		if _, err := apiclient.New(r.url(), "x").UpdateForward(t.Context(), id, model.ForwardPatch{IdleTimeoutSec: new(30)}); err != nil {
			t.Fatal(err)
		}
		restart(t, r, out)
		out.waitMatch(t, `Forwarding again`)
		if f := hubForwardsList(t, r.url())[0]; f.IdleTimeoutSec != 30 {
			t.Fatalf("after the restart: %+v", f)
		}
	})
	t.Run("into", func(t *testing.T) {
		shortForwardTimes(t, time.Minute, 0)
		r := newRestartHub(t)
		out, _, _ := r.forwardTo("dev", "53:5353/udp", "--into", "desk", "--bind", "0.0.0.0")
		ref := out.waitMatch(t, `ref (\S+)\)\n`)[1]
		if _, err := apiclient.New(r.url(), "x").UpdateEntrance(t.Context(), ref,
			model.EntrancePatch{Bind: new("10.0.0.5"), Port: new(6000), IdleTimeoutSec: new(30)}); err != nil {
			t.Fatal(err)
		}
		restart(t, r, out)
		out.waitMatch(t, `Forwarding again`)
		if e := r.node.Entrances("n1")[0]; e.Bind != "10.0.0.5" || e.Port != 6000 || e.IdleTimeoutSec != 30 {
			t.Fatalf("after the restart: %+v", e)
		}
		wantCount(t, out, "Forwarding desk:5353 -> dev:53/udp (ephemeral, bind 0.0.0.0, ref ", 1)
		wantCount(t, out, "Forwarding again desk:6000 -> dev:53/udp (ephemeral, bind 10.0.0.5, ref ", 1)
	})
}

// A new registration does not enable a port that somebody disabled or removed.
func TestForwardPortDisabledInOutage(t *testing.T) {
	for _, into := range []bool{false, true} {
		for _, remove := range []bool{false, true} {
			name := intoName(into) + map[bool]string{false: " disabled", true: " removed"}[remove]
			t.Run(name, func(t *testing.T) {
				shortForwardTimes(t, time.Minute, time.Minute)
				r := newRestartHub(t)
				out, _, done := r.forwardTo(intoArgs(into, "dev", portSpec(8000, freePort(t)))...)
				r.stop()
				out.waitMatch(t, `Trying again`)
				var err error
				if remove {
					err = r.nodeAPI().DeletePort(t.Context(), "n1", devID, 8000, "tcp")
				} else {
					_, err = r.nodeAPI().SetPort(t.Context(), "n1", devID, 8000, "tcp", model.PortRequest{Enabled: new(false)})
				}
				if err != nil {
					t.Fatal(err)
				}
				r.start()
				wantError(t, done, "port 8000 of den dev is not enabled", "knoll den ports enable dev 8000")
				if ps := r.node.Ports(devID); slices.ContainsFunc(ps, func(p model.Port) bool { return p.Enabled }) {
					t.Fatalf("the port must stay disabled: %+v", ps)
				}
				if es := r.node.Entrances("n1"); len(es) != 0 {
					t.Fatalf("entrances: %+v", es)
				}
			})
		}
	}
}

// A den without its container does not come back: no wait, and no advice to start it.
func TestForwardContainerGone(t *testing.T) {
	for _, into := range []bool{false, true} {
		t.Run(intoName(into), func(t *testing.T) {
			shortForwardTimes(t, time.Minute, time.Minute)
			r := newRestartHub(t)
			out, _, done := r.forwardTo(intoArgs(into, "dev", portSpec(8000, freePort(t)))...)
			r.stop()
			out.waitMatch(t, `Trying again`)
			id := devID
			if into {
				id = deskID
			}
			r.node.UpdateDen("n1", id, func(b *model.Den) {
				b.State, b.Error = model.StateError, "the container was removed outside knoll"
			})
			r.start()
			err := waitDone(t, done)
			if err == nil || !strings.Contains(err.Error(), "has an error: the container was removed outside knoll") || strings.Contains(err.Error(), "start it") {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// graceClock replaces the clock of the grace until the end of the test. The
// result moves it forward. Call it before background.
func graceClock(t *testing.T) (move func(time.Duration)) {
	t.Helper()
	var ahead atomic.Int64
	now := forwardNow
	forwardNow = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	t.Cleanup(func() { forwardNow = now })
	return func(d time.Duration) { ahead.Add(int64(d)) }
}

// The grace starts again while the runtime is down: a den can stay stopped for
// a moment after the runtime starts.
func TestForwardRuntimeStartsLate(t *testing.T) {
	for _, into := range []bool{false, true} {
		t.Run(intoName(into), func(t *testing.T) {
			shortForwardTimes(t, time.Minute, time.Minute)
			move := graceClock(t)
			r := newRestartHub(t)
			out, _, _ := r.forwardTo(intoArgs(into, "dev", portSpec(8000, freePort(t)))...)
			den := devID // the den that must run
			if into {
				den = deskID
			}
			set := func(s model.DenState, text string) {
				r.node.UpdateDen("n1", den, func(b *model.Den) { b.State, b.Error = s, text })
			}
			r.stop()
			out.waitMatch(t, `Trying again`)
			set(model.StateStopped, "The Docker runtime is not running.")
			var reads atomic.Int32
			r.setFault(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
				if req.Method != http.MethodGet || !strings.HasSuffix(req.URL.Path, "/dens/"+den) {
					next.ServeHTTP(w, req)
					return
				}
				switch reads.Add(1) {
				case 1: // the runtime is down for longer than the grace
					move(2 * time.Minute)
					next.ServeHTTP(w, req)
				case 2: // it started, the den did not yet
					set(model.StateStopped, "")
					next.ServeHTTP(w, req)
					set(model.StateRunning, "")
				default:
					next.ServeHTTP(w, req)
				}
			})
			r.start()
			out.waitMatch(t, `Forwarding again`)
		})
	}
}

// The grace starts when the node answers again, not when the hub does.
func TestForwardNodeAwayPastGrace(t *testing.T) {
	for _, into := range []bool{false, true} {
		t.Run(intoName(into), func(t *testing.T) {
			shortForwardTimes(t, time.Minute, time.Minute)
			move := graceClock(t)
			r := newRestartHub(t)
			out, _, _ := r.forwardTo(intoArgs(into, "dev", portSpec(8000, freePort(t)))...)
			den := devID // the den that must run
			if into {
				den = deskID
			}
			set := func(s model.DenState) { r.node.UpdateDen("n1", den, func(b *model.Den) { b.State = s }) }
			var away, comesBack atomic.Bool
			away.Store(true)
			fault := func(w http.ResponseWriter, req *http.Request, next http.Handler) {
				if away.Load() && (strings.HasPrefix(req.URL.Path, "/api/v1/entrances") || strings.HasPrefix(req.URL.Path, "/api/v1/nodes/")) {
					if comesBack.Load() {
						// The hub answered this try before. This is the last call without the node.
						move(2 * time.Minute)
						set(model.StateStopped)
						away.Store(false)
					}
					apiError(w, http.StatusServiceUnavailable, model.ErrUnavailable, "node is offline")
					return
				}
				next.ServeHTTP(w, req)
				if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/dens/"+den) {
					set(model.StateRunning) // the command read it as stopped one time
				}
			}
			if into {
				r.setFault(fault)
				out.waitMatch(t, `Trying again`)
				r.node.CutHolds()
			} else {
				r.stop()
				out.waitMatch(t, `Trying again`)
				r.setFault(fault)
				r.start()
			}
			comesBack.Store(true)
			out.waitMatch(t, `Forwarding again`)
			wantCount(t, out, "Trying again", 1)
		})
	}
}

// A refusal that counts only after the grace says how long the command waits.
func TestForwardRefusalLine(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		into       bool
	}{
		{"machine, den stopped", "den dev is stopped", false},
		{"into, den stopped", "den desk is stopped", true},
		{"into, port in use", "port 8000 is in use in den desk", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shortForwardTimes(t, 2*time.Minute, 15*time.Second)
			r := newRestartHub(t)
			port := freePort(t)
			from := "127.0.0.1:" + strconv.Itoa(port)
			if tc.into {
				port, from = 8000, "desk:8000"
			}
			out, _, _ := r.forwardTo(intoArgs(tc.into, "dev", portSpec(8000, port))...)
			var release func()
			if strings.Contains(tc.want, "port") {
				var once sync.Once
				rival := make(chan string, 1)
				r.setFault(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
					if req.Method == http.MethodPost {
						once.Do(func() {
							e, err := r.nodeAPI().CreateDenEntrance(context.Background(), "n1", deskID, model.EntranceRequest{Den: devID, RemotePort: 1, Port: 8000})
							if err != nil {
								t.Error(err)
								e = &model.Entrance{}
							}
							rival <- e.ID
						})
					}
					next.ServeHTTP(w, req)
				})
				release = func() {
					if err := r.nodeAPI().RemoveDenEntrance(t.Context(), "n1", deskID, <-rival); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				set := func(s model.DenState) {
					for _, id := range []string{devID, deskID} {
						r.node.UpdateDen("n1", id, func(b *model.Den) { b.State = s })
					}
				}
				set(model.StateStopped)
				release = func() { set(model.StateRunning) }
			}
			if tc.into {
				r.node.CutHolds()
			} else {
				r.swap()
			}
			out.waitMatch(t, `Trying again`)
			release()
			out.waitMatch(t, `Forwarding again`)
			wantCount(t, out, "Cannot forward "+from+" -> dev:8000 again: "+tc.want+". Trying again for 15 seconds.\n", 1)
		})
	}
}

// The end error of a refused token says what to do. A relay that refuses its session is another cause.
func TestForwardTokenRefused(t *testing.T) {
	for _, tc := range []struct {
		name         string
		into, outage bool
	}{{"outage", false, true}, {"between two polls", false, false}, {"into between two polls", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			shortForwardTimes(t, time.Minute, 0)
			r := newRestartHub(t)
			out, _, done := r.forwardTo(intoArgs(tc.into, "dev", portSpec(8000, freePort(t)))...)
			if tc.outage {
				r.stop()
				out.waitMatch(t, `Trying again`)
			}
			r.mu.Lock()
			r.token = "two"
			r.mu.Unlock()
			if tc.outage {
				r.start()
			}
			wantError(t, done, "the Knoll hub at "+r.addr+" refused the token, so the forward ended", "Run the command again with the token of the hub")
		})
	}
	t.Run("relay session", func(t *testing.T) {
		shortForwardTimes(t, time.Minute, 0)
		r := newRestartHub(t)
		_, _, done := r.forwardTo("dev", "5432", "--into", "desk")
		r.setFault(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
			if req.URL.Path == "/api/v1/me" {
				next.ServeHTTP(w, req)
				return
			}
			apiError(w, http.StatusUnauthorized, model.ErrUnauthorized, "sign in first")
		})
		if err := waitDone(t, done); err == nil || !strings.Contains(err.Error(), "sign in first") || strings.Contains(err.Error(), "refused the token") {
			t.Fatalf("got %v", err)
		}
	})
}

// The line names what is away, without the raw network error of the hub.
func TestForwardNodeAwayLine(t *testing.T) {
	for _, tc := range []struct {
		name, code, msg, line, end string
		status                     int
	}{
		{"relay away", model.ErrUnavailable, "relay did not answer: dial tcp 127.0.0.1:1: connect: connection refused",
			"The node is not available: relay did not answer. Trying again for 200ms.\n", "200ms: relay did not answer", http.StatusBadGateway},
		{"node offline", model.ErrUnavailable, "node is offline",
			"The node is not available: node is offline. Trying again for 200ms.\n", "200ms: node is offline", http.StatusServiceUnavailable},
		{"node error", model.ErrInternal, "the disk is full",
			"The node is not available: the disk is full. Trying again for 200ms.\n", "200ms: the disk is full", http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shortForwardTimes(t, 200*time.Millisecond, 0)
			r := newRestartHub(t)
			out, _, done := r.forwardTo("dev", "5432", "--into", "desk")
			r.setFault(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
				if req.URL.Path == "/api/v1/me" {
					next.ServeHTTP(w, req)
					return
				}
				apiError(w, tc.status, tc.code, tc.msg)
			})
			if err := waitDone(t, done); err == nil || !strings.HasSuffix(err.Error(), tc.end) {
				t.Fatalf("want an error with %q at its end, got %v", tc.end, err)
			}
			wantCount(t, out, tc.line, 1)
		})
	}
}

// A read before a hold that fails still gives its values to the new entrance.
func TestForwardKeepsEditsWithoutHold(t *testing.T) {
	shortForwardTimes(t, time.Minute, 0)
	r := newRestartHub(t)
	r.node.KeepUnheldEntrances()
	out, _, _ := r.forwardTo("dev", "5432", "--into", "desk")
	id := r.node.Entrances("n1")[0].ID
	r.stop()
	out.waitMatch(t, `Trying again`)
	r.waitReleased()
	holds := make(chan struct{}, 10000)
	r.setFault(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
		if strings.HasSuffix(req.URL.Path, "/hold") {
			apiError(w, http.StatusBadGateway, model.ErrUnavailable, "node did not answer")
			holds <- struct{}{} // the command read the entrance before
			return
		}
		next.ServeHTTP(w, req)
	})
	r.start()
	waitArrivals(t, holds, 1)
	if _, err := r.nodeAPI().UpdateDenEntrance(t.Context(), "n1", deskID, id, model.EntrancePatch{Bind: new("10.0.0.5"), Port: new(6000)}); err != nil {
		t.Fatal(err)
	}
	for len(holds) > 0 {
		<-holds
	}
	waitArrivals(t, holds, 2)
	r.node.ForgetEntrances()
	r.setFault(nil)
	out.waitMatch(t, `Forwarding again`)
	if e := r.node.Entrances("n1")[0]; e.Bind != "10.0.0.5" || e.Port != 6000 {
		t.Fatalf("the new entrance must have the last values: %+v", e)
	}
}

// The check of the den port uses the port that the create uses, not the one of the last answer.
func TestForwardIntoChecksCreatePort(t *testing.T) {
	shortForwardTimes(t, time.Minute, time.Minute)
	r := newRestartHub(t)
	out, _, done := r.forwardTo("dev", "8000", "--into", "desk")
	if _, err := r.nodeAPI().SetPort(t.Context(), "n1", devID, 8001, "tcp", model.PortRequest{Enabled: new(true)}); err != nil {
		t.Fatal(err)
	}
	reads := make(chan struct{}, 10000)
	r.setFault(func(w http.ResponseWriter, req *http.Request, next http.Handler) {
		if req.Method != http.MethodGet || !strings.HasPrefix(req.URL.Path, "/api/v1/entrances/") {
			next.ServeHTTP(w, req)
			return
		}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, req)
		w.WriteHeader(rec.Code)
		_, _ = io.WriteString(w, strings.Replace(rec.Body.String(), `"remote_port":8000`, `"remote_port":8001`, 1))
		reads <- struct{}{}
	})
	waitArrivals(t, reads, 2) // the command has the first answer
	if _, err := r.nodeAPI().SetPort(t.Context(), "n1", devID, 8000, "tcp", model.PortRequest{Enabled: new(false)}); err != nil {
		t.Fatal(err)
	}
	r.node.CutHolds()
	wantError(t, done, "port 8000 of den dev is not enabled")
	if es := r.node.Entrances("n1"); len(es) != 0 {
		t.Fatalf("entrances: %+v", es)
	}
	wantCount(t, out, "Forwarding again", 0)
}

// Another program can take the address of the hub: the error names the address.
func TestForwardOtherProgramOnHubAddress(t *testing.T) {
	shortForwardTimes(t, time.Minute, 0)
	r := newRestartHub(t)
	out, _, done := r.forwardTo("dev", portSpec(8000, freePort(t)))
	r.stop()
	out.waitMatch(t, `Trying again`)
	r.setFault(func(w http.ResponseWriter, req *http.Request, _ http.Handler) { http.NotFound(w, req) })
	r.start()
	wantError(t, done, "the program at "+r.addr+" does not answer as a Knoll hub: 404 page not found")
}

func TestLimitText(t *testing.T) {
	for d, want := range map[time.Duration]string{2 * time.Minute: "2 minutes", 15 * time.Second: "15 seconds", time.Second: "1 second", 200 * time.Millisecond: "200ms"} {
		if got := limitText(d); got != want {
			t.Errorf("%s: got %q, want %q", d, got, want)
		}
	}
}

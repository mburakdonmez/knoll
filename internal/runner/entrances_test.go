package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// shortEntranceTimes makes the entrance pass, the check and the hold grace
// fast. Call it before the runner starts: Cleanup restores them after it closed.
func shortEntranceTimes(t *testing.T) {
	t.Helper()
	tick, check, grace := entranceTick, entranceCheckEvery, entranceHoldGrace
	entranceTick, entranceCheckEvery, entranceHoldGrace = 50*time.Millisecond, 100*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { entranceTick, entranceCheckEvery, entranceHoldGrace = tick, check, grace })
}

// procListening answers listeningScript with a TCP socket that listens on
// each of ports (as root, so no fd listing follows).
func procListening(ports ...int) func(context.Context, backend.ExecOptions) (backend.ExecResult, error) {
	return func(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
		if len(opts.Cmd) == 3 && opts.Cmd[2] == listeningScript && opts.Stdout != nil {
			fmt.Fprintln(opts.Stdout, "#tcp")
			for i, p := range ports {
				fmt.Fprintf(opts.Stdout, "  %d: 0100007F:%04X 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 %d 1\n", i, p, 1000+i)
			}
		}
		return backend.ExecResult{}, nil
	}
}

func containerOf(t *testing.T, r *Runner, id string) string {
	t.Helper()
	rec, err := r.store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return rec.ContainerID
}

// waitEntrance waits until entrance eid of den listen has state want.
func waitEntrance(t *testing.T, r *Runner, listen, eid, want string) model.Entrance {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		es, err := r.DenEntrances(context.Background(), listen)
		if err != nil {
			t.Fatal(err)
		}
		var got *model.Entrance
		for i := range es {
			if es[i].ID == eid {
				got = &es[i]
			}
		}
		if got != nil && got.State == want {
			return *got
		}
		if time.Now().After(deadline) {
			t.Fatalf("entrance %s: %+v, want state %s", eid, got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitEntranceCounts waits until the listening entrance has counted the traffic: the counters
// are updated after the proxied connection closes, so a read right after the echo can miss them.
func waitEntranceCounts(t *testing.T, r *Runner, listen, eid string, ok func(model.Entrance) bool) model.Entrance {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := waitEntrance(t, r, listen, eid, model.ForwardListening)
		if ok(got) {
			return got
		}
		if time.Now().After(deadline) {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitListener(t *testing.T, f *fakeBackend, cid, proto string, port int) *fakeListener {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if l := f.listener(cid, proto, port); l != nil {
			return l
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s listener on port %d", proto, port)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func echoThrough(t *testing.T, addr, msg string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != msg {
		t.Fatalf("echo %q %v", buf, err)
	}
}

func actions(t *testing.T, r *Runner, id string) []string {
	t.Helper()
	r.act.Flush()
	page, err := r.act.Query(context.Background(), id, activity.Query{Groups: []string{model.ActivityGroupPorts}})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range page.Events {
		out = append(out, e.Action)
	}
	return out
}

func hasAction(as []string, a string) bool {
	for _, x := range as {
		if x == a {
			return true
		}
	}
	return false
}

func TestEntrancesSameNode(t *testing.T) {
	shortEntranceTimes(t)
	f := seedImages(newFake())
	f.ports = map[int]string{5432: echoListener(t)}
	f.execHook = procListening(5432)
	f.busyPorts = map[int]bool{6000: true}
	home := tempHome(t)
	r := newTestRunner(t, home, f, Config{})
	ctx := context.Background()
	db, app := runningShell(t, r), runningShell(t, r)
	appCID := containerOf(t, r, app.ID)
	req := model.EntranceRequest{Den: db.ID, RemotePort: 5432, Mode: model.ForwardPersistent, CreatedBy: "cli"}

	if _, err := r.CreateEntrance(ctx, app.ID, req, ""); Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "enable port 5432 on den "+db.Name+" first") {
		t.Fatalf("create before the port is enabled: %v", err)
	}
	if _, err := r.SetPort(ctx, db.ID, 5432, "tcp", model.PortRequest{}, "local"); err != nil {
		t.Fatal(err)
	}
	// Port 5432 has a socket in the den: the automatic port is the next one.
	e, err := r.CreateEntrance(ctx, app.ID, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if !entranceIDRe.MatchString(e.ID) || e.Port != 5433 || e.State != model.ForwardListening || e.Bind != "127.0.0.1" ||
		e.Kind != model.EntranceDen || e.Mode != model.ForwardPersistent || e.CreatedBy != "cli" || e.IdleTimeoutSec != 3600 ||
		e.DenName != db.Name || e.ListenDenName != app.Name || e.Node != "" {
		t.Fatalf("entrance %+v", e)
	}
	l := waitListener(t, f, appCID, "tcp", 5433)
	echoThrough(t, l.addr(), "hello")
	if got := waitEntranceCounts(t, r, app.ID, e.ID, func(e model.Entrance) bool { return e.BytesIn == 5 && e.BytesOut == 5 }); got.BytesIn != 5 || got.BytesOut != 5 {
		t.Fatalf("bytes %+v", got)
	}
	for _, id := range []string{app.ID, db.ID} {
		if as := actions(t, r, id); !hasAction(as, "entrance.create") || !hasAction(as, "entrance.start") {
			t.Fatalf("activity of %s: %v", id, as)
		}
	}

	// A taken port answers port_in_use with a free port.
	for _, tc := range []struct{ port, suggested int }{{5432, 5434}, {5433, 5434}, {6000, 6001}} {
		r2 := req
		r2.Port, r2.Mode = tc.port, ""
		_, err := r.CreateEntrance(ctx, app.ID, r2, "")
		// The Node API reads the body through this interface.
		var de interface{ ErrorDetail() model.ErrorDetail }
		if !errors.As(err, &de) {
			t.Fatalf("port %d: %v has no error detail", tc.port, err)
		}
		d := de.ErrorDetail()
		if Code(err) != model.ErrConflict || d.Detail != model.DetailPortInUse || d.SuggestedPort != tc.suggested {
			t.Fatalf("port %d: %v %+v", tc.port, err, d)
		}
	}
	if es, _ := r.Entrances(ctx); len(es) != 1 {
		t.Fatalf("failed creates left entrances: %+v", es)
	}

	// B stops: waiting. B starts: listening again.
	if _, err := r.Stop(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	waitEntrance(t, r, app.ID, e.ID, model.ForwardWaiting)
	if f.listener(appCID, "tcp", 5433) != nil {
		t.Fatal("the listener runs in a stopped den")
	}
	if _, err := r.Start(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	waitEntrance(t, r, app.ID, e.ID, model.ForwardListening)
	echoThrough(t, waitListener(t, f, appCID, "tcp", 5433).addr(), "again")

	// A dead listener starts again.
	f.listener(appCID, "tcp", 5433).Close()
	waitListener(t, f, appCID, "tcp", 5433)
	waitEntrance(t, r, app.ID, e.ID, model.ForwardListening)

	// The target port disabled: error. Enabled again: listening.
	if _, err := r.SetPort(ctx, db.ID, 5432, "tcp", model.PortRequest{Enabled: new(false)}, "local"); err != nil {
		t.Fatal(err)
	}
	got := waitEntrance(t, r, app.ID, e.ID, model.ForwardError)
	if !strings.Contains(got.Message, "Port 5432 is not enabled on den "+db.Name) {
		t.Fatalf("message %q", got.Message)
	}
	if as := actions(t, r, app.ID); !hasAction(as, "entrance.error") {
		t.Fatalf("activity %v", as)
	}
	if _, err := r.SetPort(ctx, db.ID, 5432, "tcp", model.PortRequest{Enabled: new(true)}, "local"); err != nil {
		t.Fatal(err)
	}
	waitEntrance(t, r, app.ID, e.ID, model.ForwardListening)

	// A persistent entrance starts with the next runner.
	r.Close()
	r = newTestRunner(t, home, f, Config{})
	waitEntrance(t, r, app.ID, e.ID, model.ForwardListening)
	echoThrough(t, waitListener(t, f, appCID, "tcp", 5433).addr(), "restart")

	// Stop and change the port, then delete the listen den.
	got, err = r.UpdateEntrance(ctx, app.ID, e.ID, model.EntrancePatch{Running: new(false)})
	if err != nil || got.State != model.ForwardStopped {
		t.Fatalf("stop: %+v %v", got, err)
	}
	got, err = r.UpdateEntrance(ctx, app.ID, e.ID, model.EntrancePatch{Running: new(true), Port: new(7000)})
	if err != nil || got.State != model.ForwardListening || got.Port != 7000 {
		t.Fatalf("start on 7000: %+v %v", got, err)
	}
	waitListener(t, f, appCID, "tcp", 7000)
	if err := r.Delete(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	if es, _ := r.Entrances(ctx); len(es) != 0 {
		t.Fatalf("entrances after the delete of the listen den: %+v", es)
	}
	if rows, err := r.store.Entrances(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("rows %+v %v", rows, err)
	}
}

func TestEntranceTargetDeletedAndStoppedListenDen(t *testing.T) {
	shortEntranceTimes(t)
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	db, app := runningShell(t, r), runningShell(t, r)
	r.SetPort(ctx, db.ID, 5432, "tcp", model.PortRequest{}, "local")
	if _, err := r.Stop(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	req := model.EntranceRequest{Den: db.ID, RemotePort: 5432}
	if _, err := r.CreateEntrance(ctx, app.ID, req, ""); Code(err) != model.ErrConflict {
		t.Fatalf("ephemeral entrance in a stopped den: %v", err)
	}
	req.Mode = model.ForwardPersistent
	e, err := r.CreateEntrance(ctx, app.ID, req, "")
	if err != nil || e.State != model.ForwardWaiting || e.Port != 5432 {
		t.Fatalf("persistent entrance in a stopped den: %+v %v", e, err)
	}
	if err := r.Delete(ctx, db.ID); err != nil {
		t.Fatal(err)
	}
	got := waitEntrance(t, r, app.ID, e.ID, model.ForwardError)
	if !strings.Contains(got.Message, "is gone") {
		t.Fatalf("message %q", got.Message)
	}
	if err := r.DeleteEntrance(ctx, app.ID, e.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteEntrance(ctx, app.ID, e.ID); Code(err) != model.ErrNotFound {
		t.Fatalf("second delete: %v", err)
	}
}

// The target den goes while an entrance pass starts the listener. The pass read the den before: its listener does not
// stay, and "is gone" stays the state.
func TestEntranceTargetDeletedDuringPass(t *testing.T) {
	f := seedImages(newFake())
	listens, release := make(chan struct{}, 16), make(chan struct{})
	f.listenHook = func() { listens <- struct{}{}; <-release }
	r := newTestRunner(t, tempHome(t), f, Config{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free) // before the Close of the runner, which waits for the pass
	ctx := context.Background()
	db, app := runningShell(t, r), runningShell(t, r)
	r.SetPort(ctx, db.ID, 5432, "tcp", model.PortRequest{}, "local")
	if _, err := r.Stop(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	v, err := r.CreateEntrance(ctx, app.ID, model.EntranceRequest{Den: db.ID, RemotePort: 5432, Mode: model.ForwardPersistent}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Start(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	within(t, "the listener of the pass", listens)
	deleted := make(chan error, 1)
	go func() { deleted <- r.Delete(ctx, db.ID) }()
	err = within(t, "the end of the delete", deleted)
	free()
	if err != nil {
		t.Fatal(err)
	}
	e, _, err := r.findEntrance(ctx, app.ID, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.op.Lock() // the pass ended
	defer e.op.Unlock()
	if got := waitEntrance(t, r, app.ID, v.ID, model.ForwardError); !strings.Contains(got.Message, "is gone") {
		t.Fatalf("message %q", got.Message)
	}
	if f.listener(containerOf(t, r, app.ID), "tcp", 5432) != nil {
		t.Fatal("a listener to a deleted den stays")
	}
	if as := actions(t, r, app.ID); hasAction(as, "entrance.start") {
		t.Fatalf("the entrance started after the delete: %v", as)
	}
}

// A pass read the dens of an entrance, and then the target goes. The listen den is stopped, so the pass starts no
// listener: only the check before its decision can see the delete.
func TestEntranceTargetDeletedAfterTheReads(t *testing.T) {
	ctx := context.Background()
	var r *Runner
	var target atomic.Value
	var once sync.Once
	target.Store("")
	t.Cleanup(func() { entranceRead = func(string) {} }) // after the runner closes: it reads it
	entranceRead = func(string) {
		if id := target.Load().(string); id != "" {
			once.Do(func() { r.Delete(ctx, id) })
		}
	}
	r = newTestRunner(t, tempHome(t), seedImages(newFake()), Config{})
	db, app := runningShell(t, r), runningShell(t, r)
	r.SetPort(ctx, db.ID, 5432, "tcp", model.PortRequest{}, "local")
	if _, err := r.Stop(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	v, err := r.CreateEntrance(ctx, app.ID, model.EntranceRequest{Den: db.ID, RemotePort: 5432, Mode: model.ForwardPersistent}, "")
	if err != nil {
		t.Fatal(err)
	}
	e, _, err := r.findEntrance(ctx, app.ID, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.op.Lock() // no other pass
	defer e.op.Unlock()
	target.Store(db.ID)
	r.syncEntrance(e)
	if !isGone(r, db.ID) {
		t.Fatal("the pass did not read the dens")
	}
	r.ents.mu.Lock()
	defer r.ents.mu.Unlock()
	if e.state != model.ForwardError || !strings.Contains(e.message, "is gone") {
		t.Fatalf("an old pass wrote over the delete: %s %q", e.state, e.message)
	}
}

// The target den goes during a create or a change of an entrance, or before a start. The answer says that it is gone,
// and no listener stays.
func TestEntranceTargetDeletedDuringCall(t *testing.T) {
	for _, call := range []string{"create", "move", "move back", "start"} {
		t.Run(call, func(t *testing.T) {
			tick := entranceTick
			t.Cleanup(func() { entranceTick = tick })
			entranceTick = time.Hour // a pass corrects nothing
			ctx := context.Background()
			f := seedImages(newFake())
			f.busyPorts = map[int]bool{7001: true}
			var remove atomic.Int32 // the delete comes in this Listen from now
			var r *Runner
			var db model.Den
			f.listenHook = func() {
				if remove.Load() > 0 && remove.Add(-1) == 0 {
					if err := r.Delete(ctx, db.ID); err != nil {
						t.Error(err)
					}
				}
			}
			r = newTestRunner(t, tempHome(t), f, Config{})
			app := runningShell(t, r)
			db = runningShell(t, r)
			r.SetPort(ctx, db.ID, 5432, "tcp", model.PortRequest{}, "local")
			create := func() model.Entrance {
				t.Helper()
				v, err := r.CreateEntrance(ctx, app.ID, model.EntranceRequest{Den: db.ID, RemotePort: 5432, Mode: model.ForwardPersistent}, "")
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			update := func(id string, p model.EntrancePatch) (model.Entrance, error) {
				return r.UpdateEntrance(ctx, app.ID, id, p)
			}
			var v model.Entrance
			var err error
			switch call {
			case "create":
				remove.Store(1)
				v = create()
			case "move":
				v = create()
				remove.Store(1)
				v, err = update(v.ID, model.EntrancePatch{Port: new(7000)})
			case "move back": // port 7001 is busy: the entrance listens on its old port again
				v = create()
				remove.Store(2)
				if _, err := update(v.ID, model.EntrancePatch{Port: new(7001)}); err == nil {
					t.Fatal("a move to a busy port")
				}
				v = waitEntrance(t, r, app.ID, v.ID, model.ForwardError)
			case "start":
				v = create()
				if _, err := update(v.ID, model.EntrancePatch{Running: new(false)}); err != nil {
					t.Fatal(err)
				}
				if err := r.Delete(ctx, db.ID); err != nil {
					t.Fatal(err)
				}
				v, err = update(v.ID, model.EntrancePatch{Running: new(true)})
			}
			if err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			open := len(f.listeners)
			f.mu.Unlock()
			if v.State != model.ForwardError || v.Message != "Den "+db.Name+" is gone" || open != 0 {
				t.Fatalf("the answer is %s %q, %d listeners", v.State, v.Message, open)
			}
		})
	}
}

// The target den goes after CreateEntrance read it and before the runner knows the entrance.
func TestEntranceTargetDeletedBeforeStart(t *testing.T) {
	ctx := context.Background()
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	db, app := runningShell(t, r), runningShell(t, r)
	if err := r.Delete(ctx, db.ID); err != nil {
		t.Fatal(err)
	}
	listen, err := r.store.Get(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	e := &entrance{Entrance: store.Entrance{ID: "be_00000000000b", ListenDen: app.ID, Bind: "127.0.0.1", Protocol: "tcp",
		TargetDen: db.ID, TargetPort: 5432, Running: true}, persistent: true, ended: make(chan struct{}), conns: map[io.Closer]struct{}{}}
	e.op.Lock()
	defer e.op.Unlock()
	r.ents.mu.Lock()
	r.ents.byID[e.ID] = e
	r.ents.mu.Unlock()
	if v, err := r.startNewEntrance(ctx, e, listen, 0); Code(err) != model.ErrNotFound || f.listener(listen.ContainerID, "tcp", 5432) != nil {
		t.Fatalf("an entrance to a deleted den: %+v %v", v, err)
	}
}

// The target is a clone, and the user deletes it during its copy. The entrance shows it at once, not at the next pass.
func TestEntranceTargetCloneCanceled(t *testing.T) {
	tick := entranceTick
	t.Cleanup(func() { entranceTick = tick })
	entranceTick = time.Hour
	ctx := context.Background()
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	src, app := cloneSourceDen(t, r, f, "dev"), runningShell(t, r)
	r.SetPort(ctx, src.ID, 5432, "tcp", model.PortRequest{}, "local")
	block := make(chan struct{})
	free := sync.OnceFunc(func() { close(block) })
	t.Cleanup(free) // before the Close of the runner, which waits for the copy
	f.mu.Lock()
	f.commitBlock = block
	f.mu.Unlock()
	res, err := r.Clone(ctx, src.ID, model.CloneRequest{Live: true})
	if err != nil {
		t.Fatal(err)
	}
	v, err := r.CreateEntrance(ctx, app.ID, model.EntranceRequest{Den: res.Clone.ID, RemotePort: 5432, Mode: model.ForwardPersistent}, "")
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, free)
	if err := r.Delete(ctx, res.Clone.ID); err != nil {
		t.Fatal(err)
	}
	if got := waitEntrance(t, r, app.ID, v.ID, model.ForwardError); got.Message != "Den "+res.Clone.Name+" is gone" {
		t.Fatalf("message %q", got.Message)
	}
	if f.listener(containerOf(t, r, app.ID), "tcp", 5432) != nil {
		t.Fatal("a listener to a deleted clone stays")
	}
}

// After a restart, a stopped entrance does not know the name of its target. The text has the id then.
func TestEntranceTargetDeletedWithoutName(t *testing.T) {
	ctx := context.Background()
	f, home := seedImages(newFake()), tempHome(t)
	r := newTestRunner(t, home, f, Config{})
	db, app := runningShell(t, r), runningShell(t, r)
	r.SetPort(ctx, db.ID, 5432, "tcp", model.PortRequest{}, "local")
	v, err := r.CreateEntrance(ctx, app.ID, model.EntranceRequest{Den: db.ID, RemotePort: 5432, Mode: model.ForwardPersistent}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.UpdateEntrance(ctx, app.ID, v.ID, model.EntrancePatch{Running: new(false)}); err != nil {
		t.Fatal(err)
	}
	r.Close()
	r = newTestRunner(t, home, f, Config{})
	if err := r.Delete(ctx, db.ID); err != nil {
		t.Fatal(err)
	}
	if got := waitEntrance(t, r, app.ID, v.ID, model.ForwardError); got.Message != "Den "+db.ID+" is gone" {
		t.Fatalf("message %q", got.Message)
	}
}

func TestEntranceScope(t *testing.T) {
	shortEntranceTimes(t)
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	linked := WithLink(ctx, "link-1")
	b, err := r.Create(linked, model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	other := waitState(t, r, b.ID, model.StateRunning)
	local := runningShell(t, r)
	r.SetPort(ctx, other.ID, 80, "tcp", model.PortRequest{}, "local")

	if _, err := r.CreateEntrance(ctx, local.ID, model.EntranceRequest{Den: other.ID, RemotePort: 80}, ""); Code(err) != model.ErrBadRequest ||
		!strings.Contains(err.Error(), "different scopes") {
		t.Fatalf("a target of another link: %v", err)
	}
	if _, err := r.CreateEntrance(ctx, local.ID, model.EntranceRequest{Node: "node-2", Den: other.ID, RemotePort: 80}, ""); Code(err) != model.ErrBadRequest ||
		err.Error() != msgEntranceNoRelay {
		t.Fatalf("another node without a link: %v", err)
	}
	if _, err := r.CreateEntrance(linked, other.ID, model.EntranceRequest{Den: other.ID, RemotePort: 80}, ""); Code(err) != model.ErrForbidden ||
		err.Error() != "Update the relay to Knoll v"+model.NodeFeatureSince[model.FeatureEntrances]+" for den entrances" {
		t.Fatalf("a link without a grant: %v", err)
	}
	// The link does not see the local den.
	if _, err := r.CreateEntrance(linked, other.ID, model.EntranceRequest{Den: local.ID, RemotePort: 80}, "be_0123456789ab"); Code(err) != model.ErrNotFound {
		t.Fatalf("a target the link does not see: %v", err)
	}
	for _, bad := range []model.EntranceRequest{
		{Den: other.ID, RemotePort: 80, Access: &model.EntranceAccess{Who: model.AccessTeam}},
		{Den: other.ID, RemotePort: 0},
		{Den: other.ID, RemotePort: 80, Protocol: "sctp"},
		{Den: other.ID, RemotePort: 80, Bind: "eth0"},
		{Den: other.ID, RemotePort: 80, Mode: model.ForwardPersistent, Hold: true},
		{Den: other.ID, RemotePort: 80, IdleTimeoutSec: 86401},
	} {
		if _, err := r.CreateEntrance(linked, other.ID, bad, "be_0123456789ab"); Code(err) != model.ErrBadRequest {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	e, err := r.CreateEntrance(linked, other.ID, model.EntranceRequest{Den: other.ID, RemotePort: 80}, "be_0123456789ab")
	if err != nil || e.ID != "be_0123456789ab" {
		t.Fatalf("a create with a grant: %+v %v", e, err)
	}
	if es, _ := r.Entrances(linked); len(es) != 1 {
		t.Fatalf("the link sees %+v", es)
	}
	if es, _ := r.Entrances(WithLink(ctx, "link-2")); len(es) != 0 {
		t.Fatalf("another link sees %+v", es)
	}
}

// fakeEntranceRelay is the relay of the check-loop and cross-node tests.
type fakeEntranceRelay struct {
	mu     sync.Mutex
	err    error
	refuse map[string]string // id -> message
	checks int
	dial   string // TCP address of the target
	udp    string // UDP address of the target
	idles  []int
}

func (f *fakeEntranceRelay) Dial(ctx context.Context, linkID, eid string, idleSec int) (backend.Conn, error) {
	f.mu.Lock()
	f.idles = append(f.idles, idleSec)
	addr := f.dial
	f.mu.Unlock()
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	return c.(*net.TCPConn), nil
}

func (f *fakeEntranceRelay) DialUDP(ctx context.Context, linkID, eid string, idleSec int) (backend.DatagramConn, error) {
	f.mu.Lock()
	addr := f.udp
	f.mu.Unlock()
	var d net.Dialer
	c, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return nil, err
	}
	return fakeDatagram{c}, nil
}

func (f *fakeEntranceRelay) Check(_ context.Context, linkID string, ids []string) (model.EntranceCheckResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	if f.err != nil {
		return model.EntranceCheckResponse{}, f.err
	}
	var out model.EntranceCheckResponse
	for _, id := range ids {
		msg, refused := f.refuse[id]
		res := model.EntranceCheckResult{ID: id, OK: !refused}
		if refused {
			res.Code, res.Message = model.ErrForbidden, msg
		}
		out.Results = append(out.Results, res)
	}
	return out, nil
}

func (f *fakeEntranceRelay) checkCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checks
}

// A relay that does not answer keeps the entrance; a refusal stops it.
func TestEntranceCheckLoop(t *testing.T) {
	shortEntranceTimes(t)
	f := seedImages(newFake())
	f.ports = map[int]string{80: echoListener(t)}
	relay := &fakeEntranceRelay{err: errors.New("relay down"), refuse: map[string]string{}, dial: echoListener(t)}
	r := newTestRunner(t, tempHome(t), f, Config{Entrances: relay})
	ctx := context.Background()
	linked := activity.WithCaller(WithLink(ctx, "link-1"), activity.Caller{Actor: model.ActivityActor{Kind: model.ActorUser, ID: "u1", Client: "ui"}})
	b, err := r.Create(linked, model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	b = waitState(t, r, b.ID, model.StateRunning)
	r.SetPort(ctx, b.ID, 80, "tcp", model.PortRequest{}, "local")
	same, err := r.CreateEntrance(linked, b.ID, model.EntranceRequest{Den: b.ID, RemotePort: 80, Port: 8080, Mode: model.ForwardPersistent}, "be_00000000000a")
	if err != nil {
		t.Fatal(err)
	}
	if same.CreatedBy != "ui" {
		t.Fatalf("created_by %q", same.CreatedBy)
	}
	cross, err := r.CreateEntrance(linked, b.ID, model.EntranceRequest{Node: "node-2", Den: "0123456789ab", RemotePort: 5432, IdleTimeoutSec: 90}, "be_00000000000b")
	if err != nil || cross.Node != "node-2" || cross.State != model.ForwardListening || cross.Port != 5432 {
		t.Fatalf("cross node: %+v %v", cross, err)
	}
	cid := containerOf(t, r, b.ID)
	echoThrough(t, waitListener(t, f, cid, "tcp", 5432).addr(), "far")
	relay.mu.Lock()
	idles := relay.idles
	relay.mu.Unlock()
	if len(idles) != 1 || idles[0] != 90 {
		t.Fatalf("dial idles %v", idles)
	}
	rows, _ := r.store.Entrances(ctx)
	if len(rows) != 1 || rows[0].LinkID != "link-1" || rows[0].CreatedBy != "u1" {
		t.Fatalf("rows %+v", rows)
	}

	for n := relay.checkCount(); relay.checkCount() < n+3; {
		time.Sleep(20 * time.Millisecond)
	}
	waitEntrance(t, r, b.ID, same.ID, model.ForwardListening)
	waitEntrance(t, r, b.ID, cross.ID, model.ForwardListening)

	relay.mu.Lock()
	relay.err = nil
	relay.refuse[same.ID] = "ann@example.com may no longer forward ports of den db (missing permission forward)"
	relay.mu.Unlock()
	got := waitEntrance(t, r, b.ID, same.ID, model.ForwardError)
	if got.Message != "ann@example.com may no longer forward ports of den db (missing permission forward)" {
		t.Fatalf("message %q", got.Message)
	}
	// The state changes under the lock; the listener closes right after it.
	for end := time.Now().Add(2 * time.Second); f.listener(cid, "tcp", 8080) != nil; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("a refused entrance still listens")
		}
	}
	if rows, _ := r.store.Entrances(ctx); len(rows) != 1 || rows[0].Running {
		t.Fatalf("rows after the refusal %+v", rows)
	}
	waitEntrance(t, r, b.ID, cross.ID, model.ForwardListening)
}

func TestEntranceUDPAndHold(t *testing.T) {
	shortEntranceTimes(t)
	f := seedImages(newFake())
	f.udpPorts = map[int]string{53: udpEcho(t)}
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	dns, app := runningShell(t, r), runningShell(t, r)
	appCID := containerOf(t, r, app.ID)
	req := model.EntranceRequest{Den: dns.ID, RemotePort: 53, Protocol: "udp", IdleTimeoutSec: 1}
	if _, err := r.CreateEntrance(ctx, app.ID, req, ""); Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "enable UDP port 53 on den "+dns.Name+" first") {
		t.Fatalf("udp before enable: %v", err)
	}
	r.SetPort(ctx, dns.ID, 53, "udp", model.PortRequest{}, "local")
	e, err := r.CreateEntrance(ctx, app.ID, req, "")
	if err != nil || e.Protocol != "udp" || e.Port != 53 || e.IdleTimeoutSec != 1 {
		t.Fatalf("udp entrance %+v %v", e, err)
	}
	l := waitListener(t, f, appCID, "udp", 53)
	c, err := net.Dial("udp", l.udpAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte("query"))
	buf := make([]byte, 64)
	if n, err := c.Read(buf); err != nil || string(buf[:n]) != "query" {
		t.Fatalf("udp echo %q %v", buf[:n], err)
	}
	if got := waitEntranceCounts(t, r, app.ID, e.ID, func(e model.Entrance) bool { return e.Flows == 1 && e.BytesIn == 5 && e.BytesOut == 5 }); got.Flows != 1 || got.BytesIn != 5 || got.BytesOut != 5 {
		t.Fatalf("udp entrance %+v", got)
	}
	// The idle flow ends and the listener forgets it.
	deadline := time.Now().Add(5 * time.Second)
	for l.forgotten() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the idle flow is not forgotten")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := r.DeleteEntrance(ctx, app.ID, e.ID); err != nil {
		t.Fatal(err)
	}

	// An entrance with hold ends without a hold, or when its hold ends.
	treq := model.EntranceRequest{Den: dns.ID, RemotePort: 53, Protocol: "udp", Hold: true}
	lone, err := r.CreateEntrance(ctx, app.ID, treq, "")
	if err != nil {
		t.Fatal(err)
	}
	held, err := r.CreateEntrance(ctx, app.ID, treq, "")
	if err != nil || held.Port != 54 {
		t.Fatalf("second entrance %+v %v", held, err)
	}
	ended, release, err := r.HoldEntrance(ctx, app.ID, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * entranceHoldGrace / 2)
	es, _ := r.DenEntrances(ctx, app.ID)
	if len(es) != 1 || es[0].ID != held.ID {
		t.Fatalf("after the grace %+v (lone %s)", es, lone.ID)
	}
	release()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the entrance did not end with its hold")
	}
	if es, _ := r.DenEntrances(ctx, app.ID); len(es) != 0 {
		t.Fatalf("after the release %+v", es)
	}
	plain, _ := r.CreateEntrance(ctx, app.ID, model.EntranceRequest{Den: dns.ID, RemotePort: 53, Protocol: "udp"}, "")
	if _, _, err := r.HoldEntrance(ctx, app.ID, plain.ID); Code(err) != model.ErrConflict {
		t.Fatalf("hold of an entrance without hold: %v", err)
	}
}

package relay

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
)

// testHold is one hold WebSocket. err is its end, after done.
type testHold struct {
	t    *testing.T
	c    *websocket.Conn
	done chan struct{}
	err  error
}

func holdCount(rl *Relay, id string) int {
	rl.entr.mu.Lock()
	defer rl.entr.mu.Unlock()
	if h := rl.entr.holds[id]; h != nil {
		return h.n
	}
	return 0
}

// ephemeral makes a connect entrance to den, without --persist.
func (env *portEnv) ephemeral(token, den, name string) model.Entrance {
	env.tr.t.Helper()
	var e model.Entrance
	if code := env.tr.call("POST", "/api/v1/teams/"+env.team.ID+"/entrances", token, model.EntranceRequest{Kind: model.EntranceConnect,
		Node: "n1", Den: den, RemotePort: 5432, Name: name}, &e); code != 201 || e.Mode != model.ForwardEphemeral {
		env.tr.t.Fatalf("create %s = %d %+v", name, code, e)
	}
	return e
}

// hold opens a hold of e and waits until the relay counts it.
func (env *portEnv) hold(token string, e model.Entrance) *testHold {
	t := env.tr.t
	t.Helper()
	before := holdCount(env.tr.rl, e.ID)
	u := "ws" + strings.TrimPrefix(env.tr.srv.URL, "http") + "/api/v1/teams/" + e.TeamID + "/entrances/" + e.ID + "/hold"
	c, _, err := websocket.Dial(t.Context(), u, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if err != nil {
		t.Fatalf("hold %s: %v", e.Name, err)
	}
	h := &testHold{t: t, c: c, done: make(chan struct{})}
	go func() {
		defer close(h.done)
		_, _, h.err = c.Read(t.Context())
	}()
	t.Cleanup(func() { c.CloseNow() })
	waitFor(t, "the hold of "+e.Name, func() bool { return holdCount(env.tr.rl, e.ID) == before+1 })
	return h
}

// wantEnded waits for the close of the relay: status 1000, as a node does for a den entrance.
func (h *testHold) wantEnded(what string) {
	h.t.Helper()
	select {
	case <-h.done:
	case <-time.After(5 * time.Second):
		h.t.Errorf("%s: the hold is still open", what)
		return
	}
	var ce websocket.CloseError
	if !errors.As(h.err, &ce) || ce.Code != websocket.StatusNormalClosure || ce.Reason != "the entrance ended" {
		h.t.Errorf("%s: the hold ended with %v", what, h.err)
	}
}

// wantOpen makes sure that the relay still answers on the hold.
func (h *testHold) wantOpen(what string) {
	h.t.Helper()
	if err := h.c.Ping(h.t.Context()); err != nil {
		h.t.Fatalf("%s: the hold is not open: %v", what, err)
	}
}

func (env *portEnv) exists(e model.Entrance) bool {
	return env.tr.call("GET", "/api/v1/teams/"+e.TeamID+"/entrances/"+e.ID, env.owner.Token, nil, nil) == 200
}

func TestEntranceHoldEndsWhenUserRemoves(t *testing.T) {
	env := newPortEnv(t, 1)
	env.setModes("team", "connect", "port")
	routes := "http://*.localhost:1"
	env.tr.want(200, "", req{method: "PATCH", path: "/api/v1/admin/entrances", token: env.owner.Token, in: model.EntranceSettingsRequest{RoutesURL: &routes}})
	port := relayPortReq("tcp", env.lo)
	port.Name = "mc"
	for _, in := range []model.EntranceRequest{
		{Kind: model.EntranceRoute, Name: "app"}, port, {Kind: model.EntranceConnect, Name: "db"},
	} {
		in.Mode = model.ForwardEphemeral
		e, _ := env.create(env.owner.Token, in, 201)
		first, second := env.hold(env.owner.Token, e), env.hold(env.owner.Token, e)
		if in.Kind == model.EntranceConnect { // a team member uses the entrance
			c, code := dialConnect(t, env, env.mem.Token, e.Name)
			if code != 101 {
				t.Fatalf("connect = %d", code)
			}
			defer c.CloseNow()
			if err := c.Write(t.Context(), websocket.MessageBinary, []byte("ping")); err != nil {
				t.Fatal(err)
			}
			if _, data, err := c.Read(t.Context()); err != nil || string(data) != "ping" {
				t.Fatalf("echo = %q %v", data, err)
			}
		}
		env.tr.want(204, "", req{method: "DELETE", path: "/api/v1/entrances/" + url.PathEscape(e.Ref), token: env.owner.Token})
		first.wantEnded(e.Kind)
		second.wantEnded(e.Kind)
		if env.exists(e) {
			t.Errorf("%s: the entrance is still there", e.Kind)
		}
	}
	if _, err := echoTCP(env.lo, "x"); err == nil {
		t.Error("the relay port still answers")
	}
}

// Each way in which an entrance goes with something else ends its holds, also after it became persistent.
func TestEntranceHoldEndsWithItsDenNodeTeamAndCreator(t *testing.T) {
	env := newPortEnv(t, 1)
	tr, owner, mem := env.tr, env.owner.Token, env.mem.Token
	den := func(token, name string, deleteOnStop bool) string {
		t.Helper()
		var b model.Den
		if code := tr.call("POST", "/api/v1/nodes/n1/api/v1/dens", token, model.CreateDenRequest{Name: name, Kind: model.KindShell, DeleteOnStop: deleteOnStop}, &b); code != 201 {
			t.Fatalf("create den = %d", code)
		}
		return b.ID
	}
	n := 0
	held := func(token, den string) [2]*testHold {
		t.Helper()
		n++
		e, p := env.ephemeral(token, den, "e"+strconv.Itoa(n)), env.ephemeral(token, den, "p"+strconv.Itoa(n))
		holds := [2]*testHold{env.hold(token, e), env.hold(token, p)}
		env.patch(p.ID, model.EntrancePatch{Mode: new(model.ForwardPersistent)})
		return holds
	}
	ended := func(what string, holds [2]*testHold) {
		t.Helper()
		holds[0].wantEnded(what + ", ephemeral")
		holds[1].wantEnded(what + ", now persistent")
	}
	other := held(owner, env.den) // it must stay until its node goes

	a := den(owner, "a", false)
	holds := held(owner, a)
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/nodes/n1/api/v1/dens/" + a, token: owner})
	ended("den deleted", holds)

	b := den(owner, "b", true)
	holds = held(owner, b)
	tr.want(200, "", req{method: "POST", path: "/api/v1/nodes/n1/api/v1/dens/" + b + "/stop", token: owner})
	ended("den deleted by its stop", holds)

	c := den(owner, "c", false)
	holds = held(owner, c)
	env.node.mu.Lock()
	delete(env.node.dens, c)
	env.node.mu.Unlock()
	tr.clock.add(time.Second) // the list is newer than the den
	tr.rl.refresh(t.Context(), tr.rl.getLink(nodeKey{team: env.team.ID, node: "n1"}))
	ended("den gone from the list of the node", holds)

	holds = held(mem, den(mem, "d", false))
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/admin/users/" + env.mem.User.ID, token: owner})
	ended("creator deleted", holds)

	other[0].wantOpen("another den")
	other[1].wantOpen("another den")
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/nodes/n1", token: owner, team: env.team.ID})
	ended("node removed", other)

	var team model.Team
	if code := tr.call("POST", "/api/v1/teams", owner, model.CreateTeamRequest{Name: "Second"}, &team); code != 201 {
		t.Fatalf("create team = %d", code)
	}
	env.team = team
	tr.onlineNodeWith(owner, team.ID, "n1", model.NodeFeatures()).add(1)
	holds = held(owner, "000000b00001")
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/teams/" + team.ID, token: owner})
	ended("team deleted", holds)

	waitFor(t, "the end of each hold on the relay", func() bool {
		tr.rl.entr.mu.Lock()
		defer tr.rl.entr.mu.Unlock()
		return len(tr.rl.entr.mem) == 0 && len(tr.rl.entr.holds) == 0 && len(tr.rl.entr.grace) == 0
	})
}

// A hold is open as long as the entrance is there, also when the mode changes.
func TestEntranceHoldStaysOpenWhenModeChanges(t *testing.T) {
	env := newPortEnv(t, 1)
	e := env.ephemeral(env.owner.Token, env.den, "db")
	first, second := env.hold(env.owner.Token, e), env.hold(env.owner.Token, e)
	first.c.Close(websocket.StatusNormalClosure, "")
	waitFor(t, "the end of the first hold", func() bool { return holdCount(env.tr.rl, e.ID) == 1 })
	second.wantOpen("one of two holds closed")
	for _, mode := range []string{model.ForwardPersistent, model.ForwardEphemeral, model.ForwardPersistent} {
		if got := env.patch(e.ID, model.EntrancePatch{Mode: &mode}); got.Mode != mode {
			t.Errorf("the answer of the change has mode %s, want %s", got.Mode, mode)
		}
		var got model.Entrance
		if env.tr.call("GET", "/api/v1/teams/"+e.TeamID+"/entrances/"+e.ID, env.owner.Token, nil, &got); got.Mode != mode {
			t.Fatalf("mode = %s, want %s", got.Mode, mode)
		}
		second.wantOpen(mode)
	}
	second.c.Close(websocket.StatusNormalClosure, "")
	waitFor(t, "the end of the second hold", func() bool { return holdCount(env.tr.rl, e.ID) == 0 })
	if !env.exists(e) {
		t.Fatal("a persistent entrance went with its hold")
	}
}

// The last hold ends while a user removes the entrance: one of them wins, and the den log gets one entry.
func TestEntranceHoldEndsWithRemove(t *testing.T) {
	env := newPortEnv(t, 1)
	const rounds = 40
	for i := range rounds {
		e := env.ephemeral(env.owner.Token, env.den, "e"+strconv.Itoa(i))
		h := env.hold(env.owner.Token, e)
		var wg sync.WaitGroup
		wg.Go(func() { h.c.CloseNow() })
		wg.Go(func() {
			if code := env.tr.call("DELETE", "/api/v1/teams/"+env.team.ID+"/entrances/"+e.ID, env.owner.Token, nil, nil); code != 204 && code != 404 {
				t.Errorf("delete = %d", code)
			}
		})
		wg.Wait()
		waitFor(t, "the end of "+e.Name, func() bool { return !env.exists(e) && holdCount(env.tr.rl, e.ID) == 0 })
	}
	removed := func() (n int) {
		for _, r := range env.node.activityReports() {
			if r.report.Action == "entrance.remove" {
				n++
			}
		}
		return n
	}
	waitFor(t, "the activity reports", func() bool { return removed() >= rounds })
	if n := removed(); n != rounds {
		t.Errorf("%d reports of a removal, want %d", n, rounds)
	}
}

// row reads entrance e as the relay keeps it.
func (env *portEnv) row(e model.Entrance) entranceRow {
	env.tr.t.Helper()
	r, err := env.tr.rl.entranceByID(env.tr.t.Context(), e.ID)
	if err != nil {
		env.tr.t.Fatalf("read %s: %v", e.Name, err)
	}
	return r
}

// storeStepCtx calls step one time, directly before relay.db starts to work with this context.
type storeStepCtx struct {
	context.Context
	once sync.Once
	step func()
}

func (c *storeStepCtx) Done() <-chan struct{} {
	c.once.Do(c.step)
	return c.Context.Done()
}

// A request read the entrance, and then a user removed it: the late change must not bring it back.
func TestEntranceChangeAfterRemove(t *testing.T) {
	env := newPortEnv(t, 1)
	rl := env.tr.rl
	for _, persistent := range []bool{false, true} {
		e := env.ephemeral(env.owner.Token, env.den, "db")
		if persistent {
			env.patch(e.ID, model.EntrancePatch{Mode: new(model.ForwardPersistent)})
		}
		old := env.row(e)
		if err := rl.dropEntrance(t.Context(), e.ID); err != nil {
			t.Fatal(err)
		}
		next := old
		next.Ephemeral = !old.Ephemeral
		if err := rl.saveEntrance(t.Context(), old, next); !errors.Is(err, errNotFound) {
			t.Errorf("persistent %v: change after the removal = %v, want %v", persistent, err, errNotFound)
		}
		if env.exists(e) {
			t.Fatalf("persistent %v: the removed entrance is back", persistent)
		}
	}
}

// An entrance moves between memory and relay.db, or goes, in one step: relay.db works under the lock.
func TestEntranceStoreStepIsUnderTheLock(t *testing.T) {
	env := newPortEnv(t, 1)
	rl := env.tr.rl
	run := func(what string, f func(context.Context) error) {
		t.Helper()
		called := false
		err := f(&storeStepCtx{Context: t.Context(), step: func() {
			called = true
			if rl.entr.mu.TryLock() {
				rl.entr.mu.Unlock()
				t.Errorf("%s: relay.db works without the lock", what)
			}
		}})
		if err != nil || !called {
			t.Fatalf("%s: err %v, relay.db used %v", what, err, called)
		}
	}
	change := func(e model.Entrance, ephemeral bool) func(context.Context) error {
		old := env.row(e)
		next := old
		next.Ephemeral = ephemeral
		return func(ctx context.Context) error { return rl.saveEntrance(ctx, old, next) }
	}
	e := env.ephemeral(env.owner.Token, env.den, "db")
	run("to persistent", change(e, false))
	run("to ephemeral", change(e, true))
	run("to persistent again", change(e, false))
	run("remove", func(ctx context.Context) error { return rl.dropEntrance(ctx, e.ID) })
	run("den removed", func(ctx context.Context) error { return rl.forgetDen(ctx, env.team.ID, "n1", env.den) })
}

// The end of the last hold reports a removal only when it did the removal itself.
func TestEntranceReleaseReportsItsOwnRemoval(t *testing.T) {
	env := newPortEnv(t, 1)
	rl := env.tr.rl
	open := func(name string) (model.Entrance, *entranceHold) {
		t.Helper()
		e := env.ephemeral(env.owner.Token, env.den, name)
		h := rl.openHold(t.Context(), env.row(e))
		if h == nil {
			t.Fatal("no hold")
		}
		return e, h
	}

	e, h := open("removed")
	if err := rl.dropEntrance(t.Context(), e.ID); err != nil {
		t.Fatal(err)
	}
	if rl.releaseHold(e.ID, h) {
		t.Error("the end of the hold reports the removal of the user a second time")
	}

	e, h = open("last")
	rl.entr.mu.Lock()
	gone := rl.entr.releaseLocked(e.ID, h)
	left := rl.entr.mem[e.ID] != nil // a removal by a user can come as soon as the lock is free
	rl.entr.mu.Unlock()
	if !gone || left {
		t.Errorf("the last hold ended: reported %v, entrance still there %v", gone, left)
	}
	if err := rl.dropEntrance(t.Context(), e.ID); !errors.Is(err, errNotFound) {
		t.Errorf("a removal after the last hold = %v, want %v", err, errNotFound)
	}
}

// The removal of a den ends its holds before it deletes the rows. A change to
// persistent then finds no entrance, and cannot leave a stored one behind.
func TestEntranceHoldEndsBeforeDenRowsGo(t *testing.T) {
	env := newPortEnv(t, 1)
	rl := env.tr.rl
	e, p := env.ephemeral(env.owner.Token, env.den, "e"), env.ephemeral(env.owner.Token, env.den, "p")
	old := env.row(e)
	he, hp := rl.openHold(t.Context(), old), rl.openHold(t.Context(), env.row(p))
	env.patch(p.ID, model.EntrancePatch{Mode: new(model.ForwardPersistent)})
	ended := func(h *entranceHold) bool {
		select {
		case <-h.ended:
			return true
		default:
			return false
		}
	}
	ctx := &storeStepCtx{Context: t.Context(), step: func() {
		if !ended(he) || !ended(hp) {
			t.Errorf("the rows go first: hold ended = %v, now persistent %v", ended(he), ended(hp))
		}
	}}
	if err := rl.forgetDen(ctx, env.team.ID, "n1", env.den); err != nil {
		t.Fatal(err)
	}
	next := old
	next.Ephemeral = false
	if err := rl.saveEntrance(t.Context(), old, next); !errors.Is(err, errNotFound) {
		t.Errorf("change to persistent after the removal of the den = %v, want %v", err, errNotFound)
	}
	if env.exists(e) || env.exists(p) {
		t.Error("an entrance of the removed den is still there")
	}
}

// A relay that stops did not remove the entrance: no status 1000.
func TestEntranceHoldCutWhenRelayStops(t *testing.T) {
	env := newPortEnv(t, 1)
	e := env.ephemeral(env.owner.Token, env.den, "db")
	first, second := env.hold(env.owner.Token, e), env.hold(env.owner.Token, e)
	env.tr.rl.Close()
	for _, h := range []*testHold{first, second} {
		select {
		case <-h.done:
		case <-time.After(5 * time.Second):
			t.Fatal("the hold is still open")
		}
		if websocket.CloseStatus(h.err) == websocket.StatusNormalClosure {
			t.Errorf("the hold ended with %v", h.err)
		}
	}
}

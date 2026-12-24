package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// linkDen makes a running den through a link.
func linkDen(t *testing.T, r *Runner, link string, req model.CreateDenRequest) model.Den {
	t.Helper()
	req.Kind = model.KindShell
	b, err := r.Create(WithSecretsGrant(WithLink(context.Background(), link), testGrant, testUser), req)
	if err != nil {
		t.Fatal(err)
	}
	return waitState(t, r, b.ID, model.StateRunning)
}

func stopDens(t *testing.T, r *Runner, dens ...model.Den) {
	t.Helper()
	for _, d := range dens {
		if _, err := r.Stop(context.Background(), d.ID); err != nil {
			t.Fatal(err)
		}
	}
}

func logTexts(t *testing.T, r *Runner, ctx context.Context, id string) []string {
	t.Helper()
	if _, err := r.ActivityScope(ctx, id); err != nil {
		t.Fatal(err)
	}
	r.act.Flush()
	p, err := r.act.Query(ctx, id, activity.Query{Floor: r.ActivityAfter(ctx, id), Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range p.Events {
		out = append(out, e.Action)
	}
	return out
}

// A move to a team takes the dens and leaves what belongs to the old relay: secrets, entrances of its
// members, and its activity.
func TestMoveLinkDens(t *testing.T) {
	shortEntranceTimes(t)
	f := seedImages(newFake())
	f.ports = map[int]string{80: echoListener(t)}
	r := newTestRunner(t, tempHome(t), f, Config{Entrances: &fakeEntranceRelay{dial: echoListener(t)}})
	ctx := context.Background()
	old, next := WithLink(ctx, "old"), WithLink(ctx, "new")
	a, b := linkDen(t, r, "old", model.CreateDenRequest{}), linkDen(t, r, "old", model.CreateDenRequest{Labels: map[string]string{"app": "x"}})
	keep, local := linkDen(t, r, "keep", model.CreateDenRequest{}), runningShell(t, r)
	if _, err := r.SetPort(ctx, b.ID, 80, "tcp", model.PortRequest{}, "local"); err != nil {
		t.Fatal(err)
	}
	for id, req := range map[string]model.EntranceRequest{
		"be_00000000000a": {Den: b.ID, RemotePort: 80, Port: 8080, Mode: model.ForwardPersistent},
		"be_00000000000b": {Node: "node-2", Den: "0123456789ab", RemotePort: 5432},
	} {
		if _, err := r.CreateEntrance(old, a.ID, req, id); err != nil {
			t.Fatal(err)
		}
	}
	mine, err := r.CreateEntrance(ctx, a.ID, model.EntranceRequest{Den: b.ID, RemotePort: 80, Port: 9090, Mode: model.ForwardPersistent}, "")
	if err != nil {
		t.Fatal(err)
	}

	stopDens(t, r, a, b)
	n, err := r.MoveLinkDens(ctx, "old", "new")
	if err != nil || n != 2 {
		t.Fatalf("move = %d, %v", n, err)
	}
	if got := ids(t, r, next); len(got) != 2 || !got[a.ID] || !got[b.ID] {
		t.Fatalf("the new link sees %v", got)
	}
	if got := ids(t, r, old); len(got) != 0 {
		t.Fatalf("the old link sees %v", got)
	}
	if got := ids(t, r, WithLink(ctx, "keep")); len(got) != 1 || !got[keep.ID] {
		t.Fatalf("another link sees %v", got)
	}
	if rec, _ := r.store.Get(ctx, b.ID); rec.Labels[backend.LabelLink] != "new" || rec.Labels["app"] != "x" {
		t.Fatalf("labels %v", rec.Labels)
	}
	if rec, _ := r.store.Get(ctx, local.ID); rec.LinkID != "" || rec.Labels[backend.LabelLink] != "" {
		t.Fatalf("local den %q %v", rec.LinkID, rec.Labels)
	}
	if es, err := r.Entrances(ctx); err != nil || len(es) != 1 || es[0].ID != mine.ID {
		t.Fatalf("entrances %+v, %v", es, err)
	}
	if rows, err := r.store.Entrances(ctx); err != nil || len(rows) != 1 || rows[0].ID != mine.ID {
		t.Fatalf("rows %+v, %v", rows, err)
	}

	// The operator reads all entries, the new team only the ones after the move.
	if got := logTexts(t, r, next, a.ID); !slices.Equal(got, []string{"den.move"}) {
		t.Fatalf("the new team reads %v", got)
	}
	if got := logTexts(t, r, ctx, a.ID); !slices.Contains(got, "entrance.create") || !slices.Contains(got, "den.move") {
		t.Fatalf("the operator reads %v", got)
	}
	if _, err := r.ActivityScope(old, a.ID); Code(err) != model.ErrNotFound {
		t.Fatalf("the old link reads the log: %v", err)
	}
}

// A move to no link gives local dens, and a restart of the node keeps them so.
func TestMoveLinkDensToLocal(t *testing.T) {
	home := tempHome(t)
	f := seedImages(newFake())
	r := newTestRunner(t, home, f, Config{})
	a := linkDen(t, r, "old", model.CreateDenRequest{})
	if n, err := r.MoveLinkDens(context.Background(), "old", ""); err != nil || n != 1 {
		t.Fatalf("move = %d, %v", n, err)
	}
	r.Close()
	r = newTestRunner(t, home, f, Config{})
	rec, err := r.store.Get(context.Background(), a.ID)
	if _, labeled := rec.Labels[backend.LabelLink]; err != nil || rec.LinkID != "" || labeled {
		t.Fatalf("link %q, labels %v, %v", rec.LinkID, rec.Labels, err)
	}
	if got := ids(t, r, WithLink(context.Background(), "old")); len(got) != 0 {
		t.Fatalf("the old link sees %v", got)
	}
}

// A running den can have secret values of its old team in memory, also when no secret is attached any more. So a
// move to a team needs all dens stopped, and the engine decides which den runs. A move to local does not.
func TestMoveLinkDensNeedsStop(t *testing.T) {
	ctx := context.Background()
	fs := newSecretsFS()
	f := seedImages(newFake())
	f.execHook = fs.exec
	r := newTestRunner(t, tempHome(t), f, Config{Secrets: &fakeResolver{}})
	a := linkDen(t, r, "old", model.CreateDenRequest{Name: "with-secret", Secrets: secretRefs()})
	b := linkDen(t, r, "old", model.CreateDenRequest{Name: "plain"})
	refused := func(want ...string) {
		t.Helper()
		_, err := r.MoveLinkDens(ctx, "old", "new")
		for _, w := range want {
			if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), w) {
				t.Fatalf("move = %v, want %q", err, w)
			}
		}
		if got := ids(t, r, WithLink(ctx, "old")); len(got) != 2 {
			t.Fatalf("a refused move took a den: the old link sees %v", got)
		}
	}
	refused("with-secret", "plain")
	// A detach does not take the values out of the den.
	if _, err := r.SetSecrets(ctx, a.ID, model.DenSecretsRequest{}); err != nil {
		t.Fatal(err)
	}
	stopDens(t, r, b)
	refused("with-secret")
	on := true
	if _, _, err := r.Update(ctx, a.ID, model.UpdateDenRequest{DeleteOnStop: &on}); err != nil {
		t.Fatal(err)
	}
	refused("Turn off Delete when stopped")
	on = false
	if _, _, err := r.Update(ctx, a.ID, model.UpdateDenRequest{DeleteOnStop: &on}); err != nil {
		t.Fatal(err)
	}
	// A den in error can still run.
	if err := r.store.SetState(ctx, a.ID, model.StateError, "not ready in time"); err != nil {
		t.Fatal(err)
	}
	refused("with-secret")
	stopDens(t, r, a)
	if n, err := r.MoveLinkDens(ctx, "old", "new"); err != nil || n != 2 {
		t.Fatalf("move = %d, %v", n, err)
	}
	if b, err := r.Start(ctx, a.ID); err != nil || b.State != model.StateRunning {
		t.Fatalf("start after the move: %v, %v", b.State, err)
	}
	if n, err := r.MoveLinkDens(ctx, "new", ""); err != nil || n != 2 {
		t.Fatalf("move of a running den to local = %d, %v", n, err)
	}
}

// "The engine does not know the container" is no proof that a den is stopped: after a loss of docker_endpoint, the
// den can run in another Docker engine. A move to local does not need the proof.
func TestMoveLinkDensOtherEngine(t *testing.T) {
	ctx := context.Background()
	home := tempHome(t)
	r := newTestRunner(t, home, seedImages(newFake()), Config{})
	linkDen(t, r, "old", model.CreateDenRequest{Name: "elsewhere"})
	r.Close()

	other := seedImages(newFake())
	other.seq = 100 // else its first container has the id of the first container of the other engine
	r = newTestRunner(t, home, other, Config{})
	refused := func(want ...string) string {
		t.Helper()
		_, err := r.MoveLinkDens(ctx, "old", "new")
		if Code(err) != model.ErrConflict {
			t.Fatalf("move = %v", err)
		}
		for _, w := range append(want, "elsewhere", "Set the Docker endpoint again", "--local", "delete") {
			if !strings.Contains(err.Error(), w) {
				t.Fatalf("move = %v, want %q", err, w)
			}
		}
		if got := ids(t, r, WithLink(ctx, "new")); len(got) != 0 {
			t.Fatalf("a refused move gave the new link %v", got)
		}
		return err.Error()
	}
	if text := refused(); strings.Contains(text, "These dens run") {
		t.Fatalf("no den of this engine runs, but the error says %q", text)
	}
	linkDen(t, r, "old", model.CreateDenRequest{Name: "here"})
	refused("These dens run: here.")
	if n, err := r.MoveLinkDens(ctx, "old", ""); err != nil || n != 2 {
		t.Fatalf("move to local = %d, %v", n, err)
	}
}

// The label of a container keeps the old link. When knoll.db is lost after a move, the den comes back with that
// link, and its log must follow at once: the other team reads nothing any more, the old one what comes from now on.
func TestAdoptedDenHasItsLog(t *testing.T) {
	ctx := context.Background()
	home := tempHome(t)
	f := seedImages(newFake())
	r := newTestRunner(t, home, f, Config{})
	a := linkDen(t, r, "old", model.CreateDenRequest{})
	stopDens(t, r, a)
	if n, err := r.MoveLinkDens(ctx, "old", "new"); err != nil || n != 1 {
		t.Fatalf("move = %d, %v", n, err)
	}
	r.Close()
	for _, name := range []string{"knoll.db", "knoll.db-wal", "knoll.db-shm"} {
		_ = os.Remove(filepath.Join(home, name))
	}
	r = newTestRunner(t, home, f, Config{})
	old, next := WithLink(ctx, "old"), WithLink(ctx, "new")
	if got := ids(t, r, old); !got[a.ID] {
		t.Fatalf("the old link sees %v", got)
	}
	r.LogEvent(activity.NodeCaller().Event(a.ID, model.ActivityGroupLifecycle, "den.start"), nil)
	if _, err := r.ActivityScope(next, a.ID); Code(err) != model.ErrNotFound {
		t.Fatalf("the other team reads the log of a den that it does not have: %v", err)
	}
	if got := logTexts(t, r, old, a.ID); !slices.Equal(got, []string{"den.start", "den.adopt"}) { // newest first
		t.Fatalf("the old team reads %v", got)
	}
	if got := logTexts(t, r, ctx, a.ID); !slices.Contains(got, "den.move") {
		t.Fatalf("the operator reads %v", got)
	}
}

// Attached secrets stay with the relay of the old link.
func TestMoveLinkDensDetachesSecrets(t *testing.T) {
	ctx := context.Background()
	fs := newSecretsFS()
	f := seedImages(newFake())
	f.execHook = fs.exec
	r := newTestRunner(t, tempHome(t), f, Config{Secrets: &fakeResolver{}})
	a := linkDen(t, r, "old", model.CreateDenRequest{Secrets: secretRefs()})
	stopDens(t, r, a)
	if n, err := r.MoveLinkDens(ctx, "old", "new"); err != nil || n != 1 {
		t.Fatalf("move = %d, %v", n, err)
	}
	rec, err := r.store.Get(ctx, a.ID)
	if err != nil || len(rec.Secrets) != 0 || rec.SecretsGrant != "" || rec.SecretsBy != "" {
		t.Fatalf("secrets %+v grant %q by %q, %v", rec.Secrets, rec.SecretsGrant, rec.SecretsBy, err)
	}
}

// A den in work does not move, and then no den moves.
func TestMoveLinkDensBusy(t *testing.T) {
	ctx := context.Background()
	r := newTestRunner(t, tempHome(t), seedImages(newFake()), Config{})
	a := linkDen(t, r, "old", model.CreateDenRequest{})
	stopDens(t, r, a, linkDen(t, r, "old", model.CreateDenRequest{}))
	refused := func(want string) {
		t.Helper()
		if _, err := r.MoveLinkDens(ctx, "old", "new"); Code(err) != model.ErrConflict || !strings.Contains(err.Error(), want) {
			t.Fatalf("move = %v, want %q", err, want)
		}
		if got := ids(t, r, WithLink(ctx, "old")); len(got) != 2 {
			t.Fatalf("the old link sees %v", got)
		}
	}
	unlock := r.lock(a.ID)
	refused("is busy")
	unlock()
	if err := r.store.PutClone(ctx, store.Clone{ID: "cccccccccccc", SourceID: a.ID, Direction: store.CloneOut, Phase: "x"}); err != nil {
		t.Fatal(err)
	}
	refused("a clone")
	if err := r.store.DeleteClone(ctx, "cccccccccccc"); err != nil {
		t.Fatal(err)
	}
	if n, err := r.MoveLinkDens(ctx, "old", "new"); err != nil || n != 2 {
		t.Fatalf("move = %d, %v", n, err)
	}
}

// A den can move while its delete waits. The delete looks at the den again under its lock, so it keeps a den that
// moved. A den that the engine deletes does not move.
func TestDeleteAndMoveAtTheSameTime(t *testing.T) {
	ctx := context.Background()
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	old := WithLink(ctx, "old")
	a := linkDen(t, r, "old", model.CreateDenRequest{})
	op := &createOp{done: make(chan struct{})}
	op.cancel = func() { // Delete calls it after its first look at the den and before it takes the lock
		defer close(op.done)
		r.mu.Lock()
		delete(r.creating, a.ID)
		r.mu.Unlock()
		if n, err := r.MoveLinkDens(ctx, "old", ""); err != nil || n != 1 {
			t.Errorf("move = %d, %v", n, err)
		}
	}
	r.mu.Lock()
	r.creating[a.ID] = op
	r.mu.Unlock()
	if err := r.Delete(old, a.ID); Code(err) != model.ErrNotFound {
		t.Errorf("delete of a den that moved = %v", err)
	}
	if rec, err := r.store.Get(ctx, a.ID); err != nil || rec.LinkID != "" {
		t.Fatalf("the den that moved: link %q, %v", rec.LinkID, err)
	}

	stop := WithDeleteCheck(ctx, func() error {
		if unlock, ok := r.tryLock(a.ID); ok {
			unlock()
			t.Error("the check runs without the lock of the den")
		}
		return conflict("stop")
	})
	if err := r.Delete(stop, a.ID); Code(err) != model.ErrConflict {
		t.Errorf("delete that the check stops = %v", err)
	}
	if _, err := r.store.Get(ctx, a.ID); err != nil {
		t.Fatalf("the check did not keep the den: %v", err)
	}

	b := linkDen(t, r, "old", model.CreateDenRequest{})
	second := make(chan error, 1)
	f.mu.Lock()
	f.onRemove = func() {
		f.mu.Lock()
		f.onRemove = nil
		f.mu.Unlock()
		if _, err := r.MoveLinkDens(ctx, "old", ""); Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "is busy") {
			t.Errorf("move during the delete = %v", err)
		}
		go func() { second <- r.Delete(old, b.ID) }()
	}
	f.mu.Unlock()
	if err := r.Delete(old, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil && Code(err) != model.ErrNotFound {
		t.Fatalf("the second delete = %v", err)
	}
	if _, err := r.store.Get(ctx, b.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the den is there: %v", err)
	}
}

// A den that the check keeps does not lose its creation.
func TestDeleteCheckKeepsTheCreation(t *testing.T) {
	ctx := context.Background()
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	block := make(chan struct{})
	f.mu.Lock()
	f.startBlock = block // the creation waits at the start of the container
	f.mu.Unlock()
	d, err := r.Create(WithLink(ctx, "old"), model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	keep := WithDeleteCheck(WithLink(ctx, "old"), func() error { return conflict("the link is back") })
	if err := r.Delete(keep, d.ID); Code(err) != model.ErrConflict {
		t.Errorf("delete that the check stops = %v", err)
	}
	// The link comes back after Delete canceled the creation: the den stays, and it does not look as if it still comes.
	looks := 0
	late := WithDeleteCheck(WithLink(ctx, "old"), func() error {
		if looks++; looks == 1 {
			return nil
		}
		return conflict("the link is back")
	})
	if err := r.Delete(late, d.ID); Code(err) != model.ErrConflict {
		t.Errorf("delete that the second check stops = %v", err)
	}
	if rec := stored(t, r, d.ID); rec.State != model.StateError || rec.Error != msgCreationCanceled || rec.LinkID != "old" {
		t.Fatalf("the den shows %s %q, link %q", rec.State, rec.Error, rec.LinkID)
	}
	close(block)
}

// A creation that the check keeps gets ready.
func TestDeleteCheckLetsTheCreationEnd(t *testing.T) {
	ctx := context.Background()
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	block := make(chan struct{})
	f.mu.Lock()
	f.startBlock = block
	f.mu.Unlock()
	d, err := r.Create(WithLink(ctx, "old"), model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	keep := WithDeleteCheck(WithLink(ctx, "old"), func() error { return conflict("the link is back") })
	if err := r.Delete(keep, d.ID); Code(err) != model.ErrConflict {
		t.Errorf("delete that the check stops = %v", err)
	}
	close(block)
	waitState(t, r, d.ID, model.StateRunning)
}

// A removal of a link marks its dens, and the start deletes the marked ones. The mark stays while the den cannot go
// (another engine is in use, or Knoll stops in the delete), and it ends with the record.
func TestDeleteOfAMarkedDen(t *testing.T) {
	ctx := context.Background()
	type env struct {
		r      *Runner
		own    *fakeBackend
		socket fakeSocket
		home   string
		id     string
	}
	setup := func(t *testing.T) env {
		own, home := seedImages(newFake()), tempHome(t)
		e := env{own: own, socket: newSocket(own), home: home}
		e.r = newEngineTestRunner(t, home, twoEngines(nil, e.socket), Config{})
		e.id = linkDen(t, e.r, "old", model.CreateDenRequest{Name: "dev"}).ID
		if err := e.r.store.MarkRemoved(ctx, "old", []string{e.id}); err != nil {
			t.Fatal(err)
		}
		return e
	}
	marked := func(t *testing.T, e env) []string {
		t.Helper()
		uses, err := store.LinkUses(ctx, filepath.Join(e.home, "knoll.db"))
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, u := range uses {
			ids = append(ids, u.Removed...)
		}
		return ids
	}
	// remove deletes the den as the server does.
	remove := func(ctx context.Context, r *Runner, id string) error {
		return r.Delete(WithDeleteCheck(WithReachableOnly(WithLink(ctx, "old")), func() error { return nil }), id)
	}
	t.Run("in another engine", func(t *testing.T) {
		e := setup(t)
		useEngine(t, e.r, e.socket, secondEngine())
		wantDetail(t, "delete", remove(ctx, e.r, e.id), model.DetailEngineOther)
		if got := marked(t, e); !slices.Equal(got, []string{e.id}) {
			t.Fatalf("marks %v", got)
		}
		useEngine(t, e.r, e.socket, e.own)
		if got := marked(t, e); !slices.Equal(got, []string{e.id}) {
			t.Fatalf("marks after the engine is back: %v", got)
		}
		if err := remove(ctx, e.r, e.id); err != nil || !isGone(e.r, e.id) || e.own.count() != 0 {
			t.Fatalf("delete in its engine = %v, containers %d", err, e.own.count())
		}
	})
	t.Run("removed from Knoll only", func(t *testing.T) {
		e := setup(t)
		shellDen(t, e.r, "stay") // without a den, a list asks no engine
		useEngine(t, e.r, e.socket, secondEngine())
		if err := e.r.Forget(ctx, e.id); err != nil {
			t.Fatal(err)
		}
		useEngine(t, e.r, e.socket, e.own)
		if rec := stored(t, e.r, e.id); rec.LinkID != "" || len(marked(t, e)) != 0 {
			t.Fatalf("the den came back with link %q, marks %v", rec.LinkID, marked(t, e))
		}
		if err := remove(ctx, e.r, e.id); Code(err) != model.ErrNotFound || e.own.count() != 2 {
			t.Fatalf("delete with the old link = %v, containers %d", err, e.own.count())
		}
	})
	t.Run("Knoll stops in the delete", func(t *testing.T) {
		e := setup(t)
		cctx, cancel := context.WithCancel(ctx)
		e.own.mu.Lock()
		e.own.onRemove = func() { cancel(); e.r.Close() }
		e.own.mu.Unlock()
		if err := remove(cctx, e.r, e.id); err == nil {
			t.Fatal("the delete says that it is complete")
		}
		if got := marked(t, e); !slices.Equal(got, []string{e.id}) {
			t.Fatalf("marks %v", got)
		}
		e.own.mu.Lock()
		e.own.onRemove = nil
		e.own.mu.Unlock()
		r := newEngineTestRunner(t, e.home, twoEngines(nil, e.socket), Config{})
		if err := remove(ctx, r, e.id); err != nil || !isGone(r, e.id) || e.own.count() != 0 {
			t.Fatalf("delete after the next start = %v, containers %d", err, e.own.count())
		}
	})
}

// The delete of a removed link keeps a den whose engine does not answer: else its container comes back later
// as a den of a link that nobody removes any more.
func TestDeleteReachableOnly(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	a := linkDen(t, r, "old", model.CreateDenRequest{})
	f.mu.Lock()
	f.infoErr = errors.New("down")
	f.mu.Unlock()
	r.engineMu.Lock()
	for _, c := range r.conns {
		c.infoAt = c.infoAt.Add(-engineInfoTTL * 2)
	}
	r.engineMu.Unlock()
	ctx := WithLink(context.Background(), "old")
	if err := r.Delete(WithReachableOnly(ctx), a.ID); ErrorDetail(err).Detail != model.DetailEngineNotReady {
		t.Fatalf("delete = %v", err)
	}
	if _, err := r.store.Get(ctx, a.ID); err != nil {
		t.Fatalf("the den is forgotten: %v", err)
	}
	if err := r.Delete(ctx, a.ID); err != nil {
		t.Fatalf("a delete by a user = %v", err)
	}
}

package runner

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func lastActive(t *testing.T, r *Runner, id string) time.Time {
	t.Helper()
	b, err := r.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if b.LastActiveAt == nil {
		t.Fatalf("den %s has no last_active_at", id)
	}
	return b.LastActiveAt.UTC()
}

func TestLastActiveAtThrottledAndPersisted(t *testing.T) {
	home := tempHome(t)
	f := seedImages(newFake())
	r := newTestRunner(t, home, f, Config{})
	clock := newClock()
	r.now = clock.now
	ctx := context.Background()

	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	created := clock.now()
	if got := lastActive(t, r, b.ID); !got.Equal(created) {
		t.Fatalf("after create: last_active_at %v, want %v", got, created)
	}
	waitState(t, r, b.ID, model.StateRunning)

	// Within activityEvery an exec does not write.
	clock.add(4 * time.Second)
	if _, err := r.Exec(ctx, b.ID, model.ExecRequest{Shell: "true"}); err != nil {
		t.Fatal(err)
	}
	if got := lastActive(t, r, b.ID); !got.Equal(created) {
		t.Fatalf("exec 4 s after create wrote %v; the throttle allows one write per %v", got, activityEvery)
	}

	// After activityEvery the next use writes the new time.
	clock.add(7 * time.Second)
	if err := r.WriteFile(ctx, b.ID, "/tmp/x", strings.NewReader(""), nil, false); err != nil {
		t.Fatal(err)
	}
	second := clock.now()
	if got := lastActive(t, r, b.ID); !got.Equal(second) {
		t.Fatalf("file write 11 s after create: last_active_at %v, want %v", got, second)
	}

	// Stop does not count; start does.
	clock.add(time.Minute)
	if _, err := r.Stop(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if got := lastActive(t, r, b.ID); !got.Equal(second) {
		t.Fatalf("stop changed last_active_at to %v", got)
	}
	if _, err := r.Start(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	started := clock.now()
	if got := lastActive(t, r, b.ID); !got.Equal(started) {
		t.Fatalf("after start: last_active_at %v, want %v", got, started)
	}
	r.Close()

	// The value survives a restart of the node.
	r2 := newTestRunner(t, home, f, Config{})
	if got := lastActive(t, r2, b.ID); !got.Equal(started) {
		t.Fatalf("after restart: last_active_at %v, want %v", got, started)
	}
}

func TestVNCWritesCountAsActivity(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	clock := newClock()
	r.now = clock.now
	ctx := context.Background()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindDesktop})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	conn, err := r.DialVNC(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	go func() { // drain the banner so writes do not block on the pipe
		buf := make([]byte, 64)
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	}()
	clock.add(30 * time.Second)
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	_, _ = conn.Write([]byte("x"))
	if got, want := lastActive(t, r, b.ID), clock.now(); !got.Equal(want) {
		t.Fatalf("VNC input: last_active_at %v, want %v", got, want)
	}
	// Screenshots (the notch view thumbnails) are not activity.
	clock.add(30 * time.Second)
	_, _ = r.Screenshot(ctx, b.ID)
	if got, want := lastActive(t, r, b.ID), clock.now().Add(-30*time.Second); !got.Equal(want) {
		t.Fatalf("screenshot changed last_active_at to %v", got)
	}
}

package runner_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/nodeapi"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// A stop and a delete end a restart that waits. The restart answers 409, and each call has one entry in the activity log.
func TestStopEndsARestartInTheAPI(t *testing.T) {
	for _, by := range []string{"stop", "delete"} {
		for _, temporary := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, temporary %v", by, temporary), func(t *testing.T) {
				var waits atomic.Bool
				in := make(chan struct{})
				tell := sync.OnceFunc(func() { close(in) })
				r := runner.NewFakeRunner(t, func(context.Context, backend.ExecOptions) (backend.ExecResult, error) {
					if waits.Load() {
						tell()
						return backend.ExecResult{ExitCode: 1}, nil // the den is not ready
					}
					return backend.ExecResult{}, nil
				})
				a := &actHarness{t: t, r: r, h: nodeapi.New(r)}
				b := a.create(model.CreateDenRequest{Kind: model.KindShell, Name: "dev", DeleteOnStop: temporary})
				p := "/api/v1/dens/" + b.ID
				waits.Store(true)
				restart := make(chan int, 1)
				go func() { restart <- a.call("POST", p+"/restart", nil, nil) }()
				<-in
				var got model.Den
				if by == "stop" {
					if code := a.call("POST", p+"/stop", nil, &got); code != 200 || got.Deleted != temporary || got.State != model.StateStopped {
						t.Fatalf("stop: %d %+v", code, got)
					}
				} else if code := a.call("DELETE", p, nil, nil); code != 204 {
					t.Fatalf("delete: %d", code)
				}
				select {
				case code := <-restart:
					if code != 409 {
						t.Fatalf("restart: %d", code)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the restart goes on")
				}
				want := "The restart of den dev ended, because a " + by + " came"
				if e := a.one(b.ID, "den.restart"); e.Result != model.ActivityFailed || e.Error != want {
					t.Fatalf("restart entry %+v", e)
				}
				if e := a.one(b.ID, "den."+by); e.Result != model.ActivityOK {
					t.Fatalf("%s entry %+v", by, e)
				}
				if n := countAction(a.events(b.ID, ""), "den.delete"); by == "stop" && n != 0 {
					t.Fatalf("%d delete entries", n)
				}
			})
		}
	}
}

package launch

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/update"
)

// WatchFlag makes the executable of the app its crash watcher: main calls RunWatcher and exits.
const WatchFlag = "--watch-app"

const (
	// watchMinLife is the shortest time from one start of the app to the next one by a watcher.
	watchMinLife = time.Minute
	// watchExitWait is how long an app that closed its pipe has to end.
	watchExitWait = 10 * time.Minute
	// watchStop is the line of a wanted end. After a crash, the pipe closes without it.
	watchStop = "stop\n"
)

// WatchOrder is the first line on the stdin of the watcher.
type WatchOrder struct {
	PID      int           `json:"pid"`      // the app
	Started  time.Time     `json:"started"`  // when the app started
	Relaunch update.Launch `json:"relaunch"` // starts the app again
}

// Watcher keeps one watcher process of this app while it is on. The app holds the write end of its stdin.
type Watcher struct {
	Args  []string // the arguments that make Order.Relaunch.Path a watcher
	Order WatchOrder

	mu    sync.Mutex
	in    io.WriteCloser // nil: no watcher runs
	ended bool
}

// Set starts or stops the watcher process. It does nothing when the state is right already, or after End.
func (w *Watcher) Set(on bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ended || on == (w.in != nil) {
		return nil
	}
	if !on {
		w.stop()
		return nil
	}
	order, err := json.Marshal(w.Order)
	if err != nil {
		return err
	}
	cmd := exec.Command(w.Order.Relaunch.Path, w.Args...)
	cmd.SysProcAttr = update.DetachAttr() // the end of the app must not end the watcher
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	_, err = in.Write(append(order, '\n'))
	if err == nil {
		w.in = in
	}
	go func() {
		cmd.Wait()
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.in == in { // it ended by itself: the next Set starts another one
			w.in = nil
		}
	}()
	return err
}

// End tells the watcher that the app ends because it wants to. No watcher starts after it.
func (w *Watcher) End() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ended = true
	w.stop()
}

func (w *Watcher) stop() {
	if w.in != nil {
		io.WriteString(w.in, watchStop)
		w.in.Close()
		w.in = nil
	}
}

// WatchSys is what the watcher does on the host. Tests replace it.
type WatchSys struct {
	Now     func() time.Time
	Sleep   func(time.Duration)
	WaitPID func(pid int, timeout time.Duration) bool
	Start   func(update.Launch) error
}

// RunWatcher is the watcher process: it reads its order from in, waits for the end of the app, and starts the app again
// after a crash.
func RunWatcher(in io.Reader, sys WatchSys) error {
	r := bufio.NewReader(in)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("read the order: %w", err)
	}
	var o WatchOrder
	if err := json.Unmarshal(line, &o); err != nil {
		return fmt.Errorf("read the order: %w", err)
	}
	if end, _ := r.ReadString('\n'); end == watchStop {
		return nil
	}
	if !sys.WaitPID(o.PID, watchExitWait) {
		return fmt.Errorf("the app (process %d) closed its pipe, but it did not end", o.PID)
	}
	if wait := min(watchMinLife-sys.Now().Sub(o.Started), watchMinLife); wait > 0 {
		sys.Sleep(wait)
	}
	return sys.Start(o.Relaunch)
}

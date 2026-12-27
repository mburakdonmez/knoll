//go:build desktop

package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"github.com/mburakdonmez/knoll/desktop/internal/autostart"
	"github.com/mburakdonmez/knoll/desktop/internal/launch"
	"github.com/mburakdonmez/knoll/internal/server"
	"github.com/mburakdonmez/knoll/internal/update"
)

// hubStuckExitWait is how long hubStuck waits for the server to stop before it exits anyway.
const hubStuckExitWait = 30 * time.Second

// hubStuck starts a new copy of the app that waits for this process, and exits.
// A new process also clears a stuck Go runtime or toolkit, which a server restart alone would keep.
func (d *desktop) hubStuck(_ *server.Server, dump string) {
	if l, err := selfRelaunch(os.Getpid(), true); err != nil {
		go slog.Error("hub stuck: cannot start the app again; quitting", "err", err, "goroutine_dump", dump)
	} else if _, err := update.StartDetached(l); err != nil {
		go slog.Error("hub stuck: cannot start the app again; quitting", "err", err, "goroutine_dump", dump)
	} else {
		go slog.Warn("hub stuck: restarting the app", "goroutine_dump", dump)
	}
	done := make(chan struct{})
	go func() { d.shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(hubStuckExitWait):
	}
	os.Exit(1)
}

// runWatcher is this executable as the crash watcher of the app that started it (launch.Watcher).
func runWatcher() int {
	err := launch.RunWatcher(os.Stdin, launch.WatchSys{Now: time.Now, Sleep: time.Sleep, WaitPID: update.WaitPID, Start: func(l update.Launch) error {
		_, err := update.StartDetached(l)
		logWatcher(err)
		return err
	}})
	if err != nil {
		return 1
	}
	return 0
}

// logWatcher writes the result of a start after a crash into the log of the app.
func logWatcher(err error) {
	home, herr := server.HomeFromEnv()
	if herr != nil {
		return
	}
	f, ferr := launch.OpenLog(home)
	if ferr != nil {
		return
	}
	defer f.Close()
	log := slog.New(slog.NewTextHandler(f, nil))
	if err != nil {
		log.Error("the app ended without a quit, and it cannot start again", "err", err)
		return
	}
	log.Warn("the app ended without a quit: starting it again")
}

// newWatcher is nil when the app cannot find its own executable.
func newWatcher() *launch.Watcher {
	l, err := selfRelaunch(os.Getpid(), true)
	if err != nil {
		slog.Warn("no start after a crash: cannot find this app", "err", err)
		return nil
	}
	return &launch.Watcher{Args: []string{launch.WatchFlag}, Order: launch.WatchOrder{PID: os.Getpid(), Started: time.Now(), Relaunch: l}}
}

// hostsRelay reports whether the server in this app runs a relay.
func (d *desktop) hostsRelay() bool {
	srv := d.srv.Load()
	return srv != nil && srv.RelayHost()
}

// syncWatcher keeps the crash watcher while the server in this app runs a relay.
func (d *desktop) syncWatcher() {
	if d.watcher == nil {
		return
	}
	if err := d.watcher.Set(d.hostsRelay()); err != nil {
		slog.Warn("cannot start the crash watcher", "err", err)
	}
}

// selfRelaunch is the command that starts this app again once process pid
// has exited. background: without its window.
func selfRelaunch(pid int, background bool) (update.Launch, error) {
	exe, err := os.Executable()
	if err != nil {
		return update.Launch{}, err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	// An AppImage runs from a mount point that goes away with this process.
	if ai := os.Getenv("APPIMAGE"); runtime.GOOS == "linux" && filepath.IsAbs(ai) {
		exe = ai
	}
	args := []string{update.WaitFlag + "=" + strconv.Itoa(pid)}
	if background {
		args = append(args, autostart.BackgroundFlag)
	}
	return update.Launch{Path: exe, Args: append(args, relaunchArgs()...)}, nil
}

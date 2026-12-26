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
	"github.com/mburakdonmez/knoll/internal/server"
	"github.com/mburakdonmez/knoll/internal/update"
)

// hubStuckExitWait is how long hubStuck waits for the server to stop before it exits anyway.
const hubStuckExitWait = 30 * time.Second

// hubStuck starts a new copy of the app that waits for this process, and exits.
// A new process also clears a stuck Go runtime or toolkit, which a server restart alone would keep.
func (d *desktop) hubStuck(_ *server.Server, dump string) {
	if l, err := selfRelaunch(os.Getpid()); err != nil {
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

// selfRelaunch is the command that starts this app again in the background
// once process pid has exited.
func selfRelaunch(pid int) (update.Launch, error) {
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
	args := append([]string{update.WaitFlag + "=" + strconv.Itoa(pid), autostart.BackgroundFlag}, relaunchArgs()...)
	return update.Launch{Path: exe, Args: args}, nil
}

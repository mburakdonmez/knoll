package main

import (
	"os"
	"os/exec"

	"github.com/mburakdonmez/knoll/internal/server"
	"github.com/mburakdonmez/knoll/internal/update"
)

// execLaunch starts l in this console and exits: Windows has no exec. It names the new process for the updater.
func execLaunch(l update.Launch) error {
	c := exec.Command(l.Path, l.Args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Start(); err != nil {
		return err
	}
	home, err := server.HomeFromEnv() // --home is there too (serveConfig)
	if err == nil {
		err = update.Restarted(home, os.Getpid(), c.Process.Pid)
	}
	if err != nil {
		sayln(os.Stderr, "knoll: cannot name the new process for the updater:", err)
	}
	os.Exit(0)
	return nil
}

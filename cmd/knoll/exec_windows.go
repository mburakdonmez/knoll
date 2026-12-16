package main

import (
	"os"
	"os/exec"

	"github.com/mburakdonmez/knoll/internal/update"
)

// execLaunch starts l in this console and exits: Windows has no exec.
func execLaunch(l update.Launch) error {
	c := exec.Command(l.Path, l.Args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Start(); err != nil {
		return err
	}
	os.Exit(0)
	return nil
}

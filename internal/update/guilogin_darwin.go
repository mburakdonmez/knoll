package update

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// HostGUILogin reports whether the user of this process is logged in to the desktop: launchd has the
// gui/<uid> domain. `open` starts an app only there. It is true when launchctl cannot tell.
func HostGUILogin() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/launchctl", "print", "gui/"+strconv.Itoa(os.Getuid()))
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	var ee *exec.ExitError
	// launchctl exits with 112 ("Could not find domain for user gui") when the domain does not exist.
	if err := cmd.Run(); errors.As(err, &ee) && ee.ExitCode() == 112 {
		return false
	}
	return true
}

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// reloadWait is how long dockerd may take to show the new runsc arguments
// after a reload.
var reloadWait = 10 * time.Second

// dockerdState is what GET /info of the engine tells about runsc.
type dockerdState struct {
	RunscArgs []string  // runtimeArgs of runsc that dockerd uses now
	Now       time.Time // clock of the engine
}

func readDockerd(ctx context.Context, host, tlsDir string) (dockerdState, error) {
	c, base, err := dockerHTTP(host, tlsDir)
	if err != nil {
		return dockerdState{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/info", nil)
	if err != nil {
		return dockerdState{}, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return dockerdState{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return dockerdState{}, fmt.Errorf("docker info: %s", resp.Status)
	}
	var info struct {
		SystemTime string
		Runtimes   map[string]struct {
			Args []string `json:"runtimeArgs"`
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&info); err != nil {
		return dockerdState{}, fmt.Errorf("docker info: %w", err)
	}
	st := dockerdState{RunscArgs: info.Runtimes["runsc"].Args}
	st.Now, _ = time.Parse(time.RFC3339Nano, info.SystemTime)
	return st, nil
}

// fixConfig gives runsc the current arguments in daemon.json. It returns
// the modification time of a file that was already right, else zero.
func fixConfig(ctx context.Context, p platform) (time.Time, error) {
	old, mtime, err := p.readConfig(ctx)
	if err != nil {
		return time.Time{}, err
	}
	fixed, changed, err := fixDaemonJSON(old)
	if err != nil || !changed {
		return mtime, err
	}
	return time.Time{}, p.writeConfig(ctx, fixed)
}

// upgradeRunsc gives runsc the current arguments with a dockerd reload, else a restart when no container runs.
// It returns since when (engine clock) dockerd uses them; zero: not yet.
func upgradeRunsc(ctx context.Context, p platform, host, tlsDir string) (time.Time, error) {
	mtime, err := fixConfig(ctx, p)
	if err != nil {
		return time.Time{}, err
	}
	st, err := readDockerd(ctx, host, tlsDir)
	if err != nil {
		return time.Time{}, err
	}
	if slices.Equal(st.RunscArgs, runscArgs) {
		if mtime.IsZero() || (!st.Now.IsZero() && mtime.After(st.Now)) {
			return st.Now, nil
		}
		return mtime, nil
	}
	if err := p.reload(ctx); err != nil {
		slog.Warn("built-in engine: reload of dockerd failed", "err", err)
	} else if since, ok := waitRunscArgs(ctx, host, tlsDir); ok {
		return since, nil
	}
	n, err := runningContainers(ctx, host, tlsDir)
	if err != nil {
		return time.Time{}, err
	}
	if n > 0 {
		return time.Time{}, fmt.Errorf("dockerd did not take the new runsc arguments and %d containers run: the next start of the engine applies them", n)
	}
	if err := p.restart(ctx); err != nil {
		return time.Time{}, err
	}
	st, err = readDockerd(ctx, host, tlsDir)
	if err != nil {
		return time.Time{}, err
	}
	if !slices.Equal(st.RunscArgs, runscArgs) {
		return time.Time{}, fmt.Errorf("dockerd runs runsc with %q after a restart, want %q", st.RunscArgs, runscArgs)
	}
	return st.Now, nil
}

// waitRunscArgs polls the engine until dockerd uses runscArgs. It returns
// the engine time when it saw them.
func waitRunscArgs(ctx context.Context, host, tlsDir string) (time.Time, bool) {
	ctx, cancel := context.WithTimeout(ctx, reloadWait)
	defer cancel()
	for {
		if st, err := readDockerd(ctx, host, tlsDir); err == nil && slices.Equal(st.RunscArgs, runscArgs) {
			return st.Now, true
		}
		select {
		case <-ctx.Done():
			return time.Time{}, false
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// statCat is the shell command that prints the modification time of path
// (Unix seconds) on one line, then the file.
func statCat(path string) string { return "stat -c %Y " + path + " && cat " + path }

// parseStatCat splits the output of statCat. Other lines (warnings of a
// remote shell) before the time are skipped.
func parseStatCat(out string) ([]byte, time.Time, error) {
	for line := range strings.Lines(out) {
		if sec, err := strconv.ParseInt(strings.TrimSpace(line), 10, 64); err == nil {
			return jsonObject(out), time.Unix(sec, 0), nil
		}
	}
	return nil, time.Time{}, fmt.Errorf("no modification time in %q", lastLines(out, 3))
}

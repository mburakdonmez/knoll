package roothelper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// InstallOptions is one `knoll root-helper install`: it runs as root.
type InstallOptions struct {
	Paths    Paths
	Source   string   // the knoll binary that becomes the helper
	User     User     // the user that may call it (added to the users of an existing config)
	Binaries []string // Knoll binaries that binary.* may replace
	Units    []string // more system services that service.restart may restart
	Env      []string // KEY=VALUE for the service (tests: the update test key)
	Log      io.Writer
	// Refresh copies Source and rewrites the service of an existing helper, with its users.
	Refresh bool
	// NoRestart leaves the running helper alone (the postinst of a package that the helper installs):
	// the helper restarts itself after the install.
	NoRestart bool
}

// Install copies the helper, writes its config and (re)starts its service. It keeps the users and
// binaries of an existing config, so a second user or a system install adds to it.
func Install(ctx context.Context, o InstallOptions) error {
	if o.Log == nil {
		o.Log = io.Discard
	}
	if err := checkInstallPaths(o.Paths); err != nil {
		return err
	}
	c := &Config{}
	if old, err := LoadConfig(o.Paths.Config); err == nil {
		c = old
	} else if o.Refresh {
		return fmt.Errorf("no root helper to refresh: %w", err)
	} else if !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(o.Log, "Replacing the config: %v\n", err)
	}
	c.Socket, c.Service, c.Exe = o.Paths.Socket, o.Paths.Service, o.Paths.Exe
	if !o.Refresh {
		c.AddUser(o.User)
	}
	for _, b := range o.Binaries {
		c.AddBinary(filepath.Clean(b))
	}
	for _, u := range o.Units {
		if !containsString(c.Units, u) {
			c.Units = append(c.Units, u)
		}
	}
	if err := c.validate(); err != nil {
		return err
	}
	if err := installExe(o.Source, o.Paths.Exe); err != nil {
		return fmt.Errorf("copy the helper to %s: %w", o.Paths.Exe, err)
	}
	fmt.Fprintf(o.Log, "Copied the helper to %s\n", o.Paths.Exe)
	if err := prepareConfigDir(filepath.Dir(o.Paths.Config)); err != nil {
		return err
	}
	if err := writeConfig(o.Paths.Config, c); err != nil {
		return fmt.Errorf("write %s: %w", o.Paths.Config, err)
	}
	fmt.Fprintf(o.Log, "Wrote %s\n", o.Paths.Config)
	if err := installService(ctx, o); err != nil {
		return fmt.Errorf("set up the service %s: %w", o.Paths.Service, err)
	}
	if o.NoRestart {
		fmt.Fprintf(o.Log, "Updated the service %s: it restarts after this install\n", o.Paths.Service)
		return nil
	}
	fmt.Fprintf(o.Log, "Started the service %s\n", o.Paths.Service)
	return waitReady(ctx, &Client{Path: o.Paths.Socket}, 30*time.Second)
}

// waitReady waits until the helper answers a ping.
func waitReady(ctx context.Context, c *Client, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		_, err := c.Ping(ctx)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the helper does not answer on %s: %w", c.Path, err)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func checkInstallPaths(p Paths) error {
	if p.Config == "" || p.Socket == "" || p.Exe == "" || p.Service == "" {
		return errors.New("the helper paths are incomplete")
	}
	for _, f := range []string{p.Config, p.Exe} {
		if !filepath.IsAbs(f) || filepath.Clean(f) != f {
			return fmt.Errorf("%q is not a clean absolute path", f)
		}
	}
	return nil
}

// installExe copies src to dst in one step (root-owned, 0755). The same file stays.
func installExe(src, dst string) error {
	if same(src, dst) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, 0o755)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return ReplaceFile(tmp, dst)
}

func same(a, b string) bool {
	fa, err1 := os.Stat(a)
	fb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(fa, fb)
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

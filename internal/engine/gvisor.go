package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/mburakdonmez/knoll/internal/configfile"
)

// DockerFacts is what `docker info` and the endpoint tell about a Docker engine.
type DockerFacts struct {
	Host            string // endpoint in use, for example unix:///Users/me/.orbstack/run/docker.sock
	OperatingSystem string // "OrbStack", "Docker Desktop", "Ubuntu 24.04.3 LTS"
	Name            string
	KernelVersion   string
	Labels          []string
	Rootless        bool
	Arch            string // GOARCH style
}

// GVisorEnv is the machine as the gVisor drivers see it. Tests replace each part.
type GVisorEnv struct {
	Home     string // $KNOLL_HOME: downloads and temporary files
	UserHome string
	GOOS     string
	Proc     string // /proc (Linux)
	Getenv   func(string) string
	LookPath func(string) (string, error)
	// Run runs a program with stdin (nil: none) and returns its combined output.
	Run func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
	// Root does the root steps of a Docker Engine on Linux (the root helper). Nil where Knoll has no way to root.
	Root GVisorRoot
	// Download gets the verified gVisor release tarball for arch (aarch64, x86_64); t gets the bytes of step id.
	Download     func(ctx context.Context, arch string, t *Tracker, id string) (string, error)
	DownloadSize func(arch string) int64
}

// GVisorRoot are the root steps of the gVisor driver of Docker Engine on Linux: operations of the root helper.
type GVisorRoot interface {
	ReadConfig(ctx context.Context, path string) (data []byte, exists bool, err error)
	// WriteConfig writes data to path (nil removes it); backup keeps the current file as <path>.bak-knoll first.
	WriteConfig(ctx context.Context, path string, data []byte, backup bool) error
	InstallRunsc(ctx context.Context, tarball, release string) (runsc string, err error)
	PruneRunsc(ctx context.Context, keep string) error
	RestartUnit(ctx context.Context, unit string) error
}

// GVisorDriver adds runsc to one kind of Docker engine. The steps of every
// action are the same: place runsc, change the daemon config, restart, wait, verify.
type GVisorDriver interface {
	Flavor() string // a model.GVisor* setup
	Name() string   // "OrbStack"
	// ConfigPath names the daemon config that the driver changes.
	ConfigPath() string
	// Problem says why the driver cannot act now ("" when it can).
	Problem() string
	// Arch is the gVisor architecture of the engine (aarch64, x86_64).
	Arch() string
	// ReadConfig returns the daemon.json content (nil when there is none).
	ReadConfig(ctx context.Context) ([]byte, error)
	// WriteConfig writes the daemon.json content (nil removes it). With backup, the current content goes to a .bak-knoll copy first.
	WriteConfig(ctx context.Context, data []byte, backup bool) error
	// Install places runsc of the release where dockerd can run it and returns that path as dockerd sees it.
	Install(ctx context.Context, tarball, release string) (string, error)
	// Owns returns the release of a runsc path that Install made.
	Owns(runsc string) (release string, ok bool)
	// Prune removes the installed releases other than keep ("" removes all).
	Prune(ctx context.Context, keep string) error
	// Restart restarts the Docker engine so that it reads the config again.
	Restart(ctx context.Context) error
}

// GVisorRelease is the gVisor release that this Knoll pins.
func GVisorRelease() string { return gvisorRelease }

// GVisorArch maps a GOARCH to the gVisor release architecture ("" when gVisor has no build).
func GVisorArch(goarch string) string {
	switch goarch {
	case "arm64", "aarch64":
		return "aarch64"
	case "amd64", "x86_64":
		return "x86_64"
	}
	return ""
}

// GVisorConfig is the runsc runtime in the daemon config of an engine.
type GVisorConfig struct {
	Present bool   // runtimes.runsc is set
	Path    string // its path
	Ours    bool   // Knoll set it up
	Version string // the release Knoll set up ("" when not Ours)
}

type runscEntry struct {
	Path        string   `json:"path"`
	RuntimeArgs []string `json:"runtimeArgs,omitempty"`
}

// ReadGVisorConfig reads the runsc runtime of the daemon config of d.
func ReadGVisorConfig(ctx context.Context, d GVisorDriver) (GVisorConfig, error) {
	b, err := d.ReadConfig(ctx)
	if err != nil {
		return GVisorConfig{}, err
	}
	keys, err := configKeys(b)
	if err != nil {
		return GVisorConfig{}, err
	}
	rts, err := runtimesOf(keys)
	if err != nil {
		return GVisorConfig{}, err
	}
	raw, ok := rts["runsc"]
	if !ok {
		return GVisorConfig{}, nil
	}
	var e runscEntry
	_ = json.Unmarshal(raw, &e) // a runsc entry of the user can have any form
	c := GVisorConfig{Present: true, Path: e.Path}
	if rel, ok := d.Owns(e.Path); ok {
		c.Ours, c.Version = true, rel
	}
	return c, nil
}

// Restore puts back the daemon config of before a change.
type Restore func(ctx context.Context) error

// ConfigureGVisor sets runtimes.runsc to runsc with the runsc arguments of Knoll and keeps every other key.
// changed is false when the config already had that entry.
func ConfigureGVisor(ctx context.Context, d GVisorDriver, runsc string) (Restore, bool, error) {
	return changeConfig(ctx, d, func(rts map[string]json.RawMessage) (bool, error) {
		b, err := json.Marshal(runscEntry{Path: runsc, RuntimeArgs: runscArgs})
		if err != nil {
			return false, err
		}
		if old, ok := rts["runsc"]; ok && sameJSON(old, b) {
			return false, nil
		}
		if old, ok := rts["runsc"]; ok {
			var e runscEntry
			if json.Unmarshal(old, &e) != nil {
				return false, errors.New("the daemon config has a runsc runtime that Knoll did not set up: Knoll does not change it")
			}
			if _, ours := d.Owns(e.Path); !ours {
				return false, fmt.Errorf("the daemon config has a runsc runtime that Knoll did not set up (%s): Knoll does not change it", e.Path)
			}
		}
		rts["runsc"] = b
		return true, nil
	})
}

// UnconfigureGVisor removes runtimes.runsc when Knoll set it up, and the runtimes key when it is then empty.
func UnconfigureGVisor(ctx context.Context, d GVisorDriver) (Restore, bool, error) {
	return changeConfig(ctx, d, func(rts map[string]json.RawMessage) (bool, error) {
		b, ok := rts["runsc"]
		if !ok {
			return false, nil
		}
		var e runscEntry
		if err := json.Unmarshal(b, &e); err != nil {
			return false, errors.New("the runsc runtime in the daemon config is not one that Knoll set up: Knoll does not change it")
		}
		if _, ours := d.Owns(e.Path); !ours {
			return false, fmt.Errorf("the runsc runtime in the daemon config (%s) is not one that Knoll set up: Knoll does not change it", e.Path)
		}
		delete(rts, "runsc")
		return true, nil
	})
}

func changeConfig(ctx context.Context, d GVisorDriver, fn func(rts map[string]json.RawMessage) (bool, error)) (Restore, bool, error) {
	noop := func(context.Context) error { return nil }
	old, err := d.ReadConfig(ctx)
	if err != nil {
		return noop, false, err
	}
	keys, err := configKeys(old)
	if err != nil {
		return noop, false, err
	}
	rts, err := runtimesOf(keys)
	if err != nil {
		return noop, false, err
	}
	changed, err := fn(rts)
	if err != nil || !changed {
		return noop, false, err
	}
	if len(rts) == 0 {
		delete(keys, "runtimes")
	} else {
		b, err := json.Marshal(rts)
		if err != nil {
			return noop, false, err
		}
		keys["runtimes"] = b
	}
	out, err := json.MarshalIndent(keys, "", "  ")
	if err != nil {
		return noop, false, err
	}
	if err := d.WriteConfig(ctx, append(out, '\n'), true); err != nil {
		return noop, false, err
	}
	return func(ctx context.Context) error { return d.WriteConfig(ctx, old, false) }, true, nil
}

func configKeys(b []byte) (map[string]json.RawMessage, error) {
	keys := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(b)) == 0 {
		return keys, nil
	}
	if err := json.Unmarshal(b, &keys); err != nil {
		return nil, fmt.Errorf("the daemon config is not a JSON object: %w", err)
	}
	return keys, nil
}

func runtimesOf(keys map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	rts := map[string]json.RawMessage{}
	if b, ok := keys["runtimes"]; ok && string(b) != "null" {
		if err := json.Unmarshal(b, &rts); err != nil {
			return nil, fmt.Errorf("the daemon config: runtimes is not an object: %w", err)
		}
	}
	return rts, nil
}

func sameJSON(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return bytes.Equal(xa, ya)
}

// releaseIn returns the release of a runsc path dir/<release>/runsc.
func releaseIn(dir, runsc string) (string, bool) {
	if dir == "" || runsc == "" {
		return "", false
	}
	rest, ok := strings.CutPrefix(runsc, strings.TrimSuffix(dir, "/")+"/")
	if !ok {
		return "", false
	}
	rel, file, ok := strings.Cut(rest, "/")
	if !ok || file != "runsc" || rel == "" || rel == "." || rel == ".." {
		return "", false
	}
	return rel, true
}

// unpackRunsc unpacks runsc and its helpers from the release tarball to dir and replaces dir.
func unpackRunsc(tarball, dir string) error {
	tmp := dir + ".tmp"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	if err := extract(tarball, tmp, gvisorMembers); err != nil {
		os.RemoveAll(tmp)
		return fmt.Errorf("unpack gVisor: %w", err)
	}
	if !exists(filepath.Join(tmp, "runsc")) {
		os.RemoveAll(tmp)
		return errors.New("unpack gVisor: the release has no runsc")
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.Rename(tmp, dir)
}

// hostDir keeps the releases in a folder of this machine that the engine sees at vm(path).
type hostDir struct {
	dir string
	vm  func(string) string // nil: the same path
}

func (h hostDir) vmPath(p string) string {
	if h.vm == nil {
		return p
	}
	return h.vm(p)
}

func (h hostDir) install(tarball, release string) (string, error) {
	dir := filepath.Join(h.dir, release)
	if err := unpackRunsc(tarball, dir); err != nil {
		return "", err
	}
	return h.vmPath(filepath.Join(dir, "runsc")), nil
}

func (h hostDir) owns(runsc string) (string, bool) {
	return releaseIn(h.vmPath(h.dir), runsc)
}

func (h hostDir) prune(keep string) error {
	if keep == "" {
		return os.RemoveAll(h.dir)
	}
	ents, err := os.ReadDir(h.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		if e.Name() != keep {
			errs = append(errs, os.RemoveAll(filepath.Join(h.dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// hostFile is a daemon config file on this machine that the user owns.
type hostFile struct{ path string }

func (f hostFile) read() ([]byte, error) {
	b, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

func (f hostFile) write(data []byte, backup bool) error {
	perm := fs.FileMode(0o600)
	if fi, err := os.Stat(f.path); err == nil {
		perm = fi.Mode().Perm()
	}
	if backup {
		old, err := f.read()
		if err != nil {
			return err
		}
		if old != nil {
			if err := configfile.WriteAtomic(f.path+".bak-knoll", old, perm); err != nil {
				return fmt.Errorf("back up %s: %w", filepath.Base(f.path), err)
			}
		}
	}
	if data == nil {
		if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	if err := configfile.WriteAtomic(f.path, data, perm); err != nil {
		return fmt.Errorf("write %s: %w", f.path, err)
	}
	return nil
}

// findTool finds a program on PATH, then in the extra places, then (on macOS)
// in the usual tool folders. The desktop app starts from launchd with the PATH
// /usr/bin:/bin:/usr/sbin:/sbin, so Homebrew, /usr/local/bin and the CLI links
// of Docker Desktop and others are not on it.
func (e *GVisorEnv) findTool(name string, extra ...string) (string, error) {
	if e.LookPath != nil {
		if p, err := e.LookPath(name); err == nil {
			return p, nil
		}
	}
	places := extra
	if e.GOOS == "darwin" {
		for _, dir := range []string{"/opt/homebrew/bin", "/usr/local/bin", filepath.Join(e.UserHome, ".local", "bin")} {
			places = append(places, filepath.Join(dir, name))
		}
	}
	for _, p := range places {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("Knoll cannot find %s", name)
}

// runTool runs a program and adds its output to an error.
func (e *GVisorEnv) runTool(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	out, err := e.Run(ctx, stdin, name, args...)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			return out, fmt.Errorf("%s %s: %w", filepath.Base(name), strings.Join(args, " "), err)
		}
		return out, fmt.Errorf("%s %s: %w: %s", filepath.Base(name), strings.Join(args, " "), err, lastLines(msg, 5))
	}
	return out, nil
}

// shQuote quotes s for sh.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

type rootKey struct{}

// AllowRoot lets the drivers ask for root in ctx (a job). Status reads never ask: a desktop root prompt must not pop up on a poll.
func AllowRoot(ctx context.Context) context.Context { return context.WithValue(ctx, rootKey{}, true) }

func rootAllowed(ctx context.Context) bool { v, _ := ctx.Value(rootKey{}).(bool); return v }

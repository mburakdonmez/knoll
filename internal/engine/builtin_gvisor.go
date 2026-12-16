package engine

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// gVisor update of an installed built-in engine: bin/runsc becomes a symlink into gvisor/<release>/,
// and runsc finds gvisor-bin/ next to its resolved path, so one rename switches both (docs/runtimes.md).

// gvisorSys is the Linux system of an installed built-in engine where runsc lives.
type gvisorSys interface {
	// gvisorLinux returns the names of that system and its gVisor architecture (aarch64, x86_64).
	gvisorLinux() (linuxConfig, string)
	// engineDir is $KNOLL_HOME/engine, with state/state.json and the downloads.
	engineDir() string
	// gvisorSwap places release to of the tarball and points bin/runsc to it (gvisorSwapScript), as root.
	gvisorSwap(ctx context.Context, from, to, tarball string) error
	// gvisorRollback points bin/runsc back to from (gvisorRollbackScript), as root.
	gvisorRollback(ctx context.Context, from, to string) error
	// gvisorPrune deletes every release but keep (gvisorPruneScript), as root.
	gvisorPrune(ctx context.Context, keep string) error
	// runscVersion returns the output of `<runsc> --version` there.
	runscVersion(ctx context.Context, runsc string) (string, error)
}

// scriptGVisor is a gvisorSys whose root steps are sh scripts in a VM: stage runs script(src) with the
// kept members of the tarball (src "": a tar on stdin), root runs a script.
type scriptGVisor interface {
	gvisorLinux() (linuxConfig, string)
	gvisorStage(ctx context.Context, tarball string, script func(src string) string) error
	gvisorRoot(ctx context.Context, script string) error
}

func swapByScript(ctx context.Context, s scriptGVisor, from, to, tarball string) error {
	c, _ := s.gvisorLinux()
	return s.gvisorStage(ctx, tarball, func(src string) string { return c.gvisorSwapScript(from, to, src) })
}

func rollbackByScript(ctx context.Context, s scriptGVisor, from, to string) error {
	c, _ := s.gvisorLinux()
	return s.gvisorRoot(ctx, c.gvisorRollbackScript(from, to))
}

func pruneByScript(ctx context.Context, s scriptGVisor, keep string) error {
	c, _ := s.gvisorLinux()
	return s.gvisorRoot(ctx, c.gvisorPruneScript(keep))
}

// gvisorFetch downloads and verifies the gVisor release tarball (tests replace it).
var gvisorFetch = fetch

// rollbackTimeout bounds putting the old runsc back after a failure or a cancel.
const rollbackTimeout = 2 * time.Minute

// gvisorReleaseRe is the form of a gVisor release name: it goes into root scripts.
var gvisorReleaseRe = regexp.MustCompile(`^[0-9]{8}\.[0-9]+$`)

// parseRunscVersion reads the release from `runsc --version` ("runsc version release-20261130.0").
func parseRunscVersion(out string) (string, error) {
	for line := range strings.Lines(out) {
		if rel, ok := strings.CutPrefix(strings.TrimSpace(line), "runsc version release-"); ok && gvisorReleaseRe.MatchString(rel) {
			return rel, nil
		}
	}
	return "", fmt.Errorf("runsc --version shows no gVisor release: %q", lastLines(out, 3))
}

// GVisorUpdate is the result of UpdateGVisor: the gVisor release before and after.
type GVisorUpdate struct {
	From, To string
}

// engineVersions lists the components of an engine on goos with the installed versions of state.
func engineVersions(installed map[string]string, goos string) []model.EngineVersion {
	pinned := pinnedVersions()
	comps := []struct{ id, name string }{{componentGVisor, "gVisor"}, {componentDocker, "Docker Engine"}}
	if goos == "darwin" {
		comps = append(comps, struct{ id, name string }{componentLima, "Lima"})
	}
	out := make([]model.EngineVersion, 0, len(comps))
	for _, c := range comps {
		v := model.EngineVersion{Component: c.id, Name: c.name, Installed: installed[c.id], Pinned: pinned[c.id]}
		v.Outdated = v.Installed != v.Pinned && (v.Installed != "" || c.id == componentGVisor)
		if c.id == componentGVisor {
			v.Action = model.EngineActionUpdateGVisor
		}
		out = append(out, v)
	}
	return out
}

// versions are the component versions of the installed engine, nil when the platform has no gVisor update.
func (b *builtin) versions() []model.EngineVersion {
	sys, ok := b.p.(gvisorSys)
	if !ok {
		return nil
	}
	st, err := loadState(sys.engineDir())
	if err != nil {
		slog.Warn("built-in engine: read the state", "err", err)
	}
	return engineVersions(parseVersions(st.Versions), runtime.GOOS)
}

// gvisorOutdated reports whether the gVisor of vs is not the pinned one.
func gvisorOutdated(vs []model.EngineVersion) bool {
	i := slices.IndexFunc(vs, func(v model.EngineVersion) bool { return v.Component == componentGVisor })
	return i >= 0 && vs[i].Outdated
}

// GVisorUpdateSteps are the progress steps of UpdateGVisor.
func (b *builtin) GVisorUpdateSteps() []Step {
	var size int64
	if sys, ok := b.p.(gvisorSys); ok {
		_, arch := sys.gvisorLinux()
		if a, err := gvisorArtifact(arch); err == nil {
			size = a.Size
		}
	}
	return []Step{
		{ID: "download", Label: "gVisor " + gvisorRelease, Bytes: size},
		{ID: "swap", Label: "Place and switch runsc", Secs: 8},
		{ID: "verify", Label: "Test a gVisor container", Secs: 5},
		{ID: "cleanup", Label: "Delete the old gVisor", Secs: 2},
	}
}

// UpdateGVisor replaces runsc of the running engine with the pinned gVisor release. test starts a
// gVisor container on the engine: when it fails, the old runsc comes back. Running containers keep
// running, and dockerd does not restart.
func (b *builtin) UpdateGVisor(ctx context.Context, t *Tracker, test func(context.Context) error) (GVisorUpdate, error) {
	sys, ok := b.p.(gvisorSys)
	if !ok {
		return GVisorUpdate{}, fmt.Errorf("%w: this built-in engine cannot update gVisor", ErrConflict)
	}
	b.mu.Lock()
	switch {
	case b.op != "":
		b.mu.Unlock()
		return GVisorUpdate{}, fmt.Errorf("%w: the engine is busy (%s)", ErrConflict, opStatus(b.op))
	case b.upgrading:
		b.mu.Unlock()
		return GVisorUpdate{}, fmt.Errorf("%w: the engine is updating its configuration. Try again in a minute", ErrConflict)
	case b.gvisorBusy:
		b.mu.Unlock()
		return GVisorUpdate{}, fmt.Errorf("%w: the engine updates gVisor already", ErrConflict)
	}
	b.invalidateLocked()
	if st := b.probeLocked(ctx).Status; st != model.EngineRunning {
		b.mu.Unlock()
		return GVisorUpdate{}, fmt.Errorf("%w (%s)", ErrNotRunning, st)
	}
	b.gvisorBusy = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.gvisorBusy = false
		b.invalidateLocked()
		b.mu.Unlock()
	}()
	return updateGVisor(ctx, sys, b.p, t.inner(), test)
}

// updateGVisor runs the update on sys. p reads daemon.json.
func updateGVisor(ctx context.Context, sys gvisorSys, p platform, t *tracker, test func(context.Context) error) (GVisorUpdate, error) {
	c, arch := sys.gvisorLinux()
	runsc := c.bin() + "/runsc"
	to := gvisorRelease
	res := GVisorUpdate{To: to}
	out, err := sys.runscVersion(ctx, runsc)
	if err != nil {
		return res, fmt.Errorf("read the gVisor release of the engine: %w", err)
	}
	if res.From, err = parseRunscVersion(out); err != nil {
		return res, err
	}
	if res.From == to {
		for _, id := range []string{"download", "swap", "verify", "cleanup"} {
			t.done(id)
		}
		return res, recordGVisor(sys.engineDir(), to)
	}
	if err := checkRunscPath(ctx, p, runsc); err != nil {
		return res, err
	}

	t.begin("download")
	a, err := gvisorArtifact(arch)
	if err != nil {
		return res, err
	}
	tarball, err := gvisorFetch(ctx, a, filepath.Join(sys.engineDir(), "images"), t, "download")
	if err != nil {
		return res, err
	}
	t.done("download")

	// From here on a failure or a cancel puts the old runsc back.
	rollback := func(cause error) error {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		if err := sys.gvisorRollback(rctx, res.From, to); err != nil {
			slog.Error("built-in engine: put the old runsc back", "release", res.From, "err", err)
			return fmt.Errorf("%w. Putting gVisor %s back failed too: %v", cause, res.From, err)
		}
		slog.Info("built-in engine: the old runsc is back", "release", res.From)
		return fmt.Errorf("%w. Knoll put gVisor %s back", cause, res.From)
	}
	t.begin("swap")
	if err := sys.gvisorSwap(ctx, res.From, to, tarball); err != nil {
		return res, rollback(fmt.Errorf("place gVisor %s: %w", to, err))
	}
	out, err = sys.runscVersion(ctx, runsc)
	if err == nil {
		var got string
		if got, err = parseRunscVersion(out); err == nil && got != to {
			err = fmt.Errorf("%s runs gVisor %s after the switch", runsc, got)
		}
	}
	if err != nil {
		return res, rollback(err)
	}
	t.done("swap")
	slog.Info("built-in engine: runsc switched", "from", res.From, "to", to)

	t.begin("verify")
	if err := test(ctx); err != nil {
		return res, rollback(fmt.Errorf("test of gVisor %s: %w", to, err))
	}
	t.done("verify")

	t.begin("cleanup")
	if err := sys.gvisorPrune(ctx, to); err != nil {
		slog.Warn("built-in engine: delete the old gVisor", "err", err) // the new one works
	}
	os.Remove(tarball)
	if err := recordGVisor(sys.engineDir(), to); err != nil {
		return res, err
	}
	t.done("cleanup")
	return res, nil
}

// checkRunscPath makes sure that daemon.json runs runsc from the path that the update switches.
func checkRunscPath(ctx context.Context, p platform, runsc string) error {
	b, _, err := p.readConfig(ctx)
	if err != nil {
		return fmt.Errorf("read daemon.json: %w", err)
	}
	var d struct {
		Runtimes map[string]struct {
			Path string `json:"path"`
		} `json:"runtimes"`
	}
	if err := json.Unmarshal(jsonObject(string(b)), &d); err != nil {
		return fmt.Errorf("daemon.json: %w", err)
	}
	if got := d.Runtimes["runsc"].Path; got != runsc {
		return fmt.Errorf("daemon.json runs runsc from %q, not from %q: Knoll does not change it", got, runsc)
	}
	return nil
}

// gvisorTar streams the kept members of the gVisor tarball as a tar (to the shell of a VM).
func gvisorTar(tarball string) *io.PipeReader {
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		err := repack(tw, tarball, "", gvisorMembers)
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
	}()
	return pr
}

// gvisorScriptHead starts each root script of the update with its names checked.
func (c linuxConfig) gvisorScriptHead(releases ...string) string {
	for _, r := range releases {
		if !gvisorReleaseRe.MatchString(r) {
			// The names come from parseRunscVersion and the pin: a bad one is a bug.
			panic(errors.New("gvisor release " + r + " has a bad form"))
		}
	}
	return fmt.Sprintf(`set -eu
umask 022
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
dir=%s
bin=%s
`, shellQuote(c.gvisorDir()), shellQuote(c.bin()))
}

// gvisorSwapScript places release to (from src, else a tar on stdin) next to the runsc of release
// from, keeps from in its own folder, and points bin/runsc to to with one rename.
func (c linuxConfig) gvisorSwapScript(from, to, src string) string {
	unpack := `tar -x -f - -C "$dir/$new.tmp"`
	if src != "" {
		unpack = `cp -R ` + shellQuote(src) + `/. "$dir/$new.tmp/"`
	}
	return c.gvisorScriptHead(from, to) + fmt.Sprintf(`old=%s
new=%s
mkdir -p "$dir"
rm -rf "$dir/$new.tmp"
mkdir "$dir/$new.tmp"
%s
if [ "$(id -u)" = 0 ]; then chown -R 0:0 "$dir/$new.tmp"; fi
chmod -R go-w "$dir/$new.tmp"
v=$("$dir/$new.tmp/runsc" --version 2>&1 || true)
case "$v" in
*"release-$new"*) ;;
*) rm -rf "$dir/$new.tmp"; echo "the new runsc answers: $v" >&2; exit 1 ;;
esac
rm -rf "$dir/$new"
mv "$dir/$new.tmp" "$dir/$new"
if [ -L "$bin/runsc" ]; then
	if [ "$(readlink "$bin/runsc")" != "$dir/$old/runsc" ]; then
		echo "$bin/runsc points to $(readlink "$bin/runsc"), not to gVisor $old" >&2
		exit 1
	fi
else
	rm -rf "$dir/$old.tmp"
	mkdir "$dir/$old.tmp"
	cp -p "$bin/runsc" "$dir/$old.tmp/runsc"
	if [ -d "$bin/gvisor-bin" ]; then cp -Rp "$bin/gvisor-bin" "$dir/$old.tmp/gvisor-bin"; fi
	rm -rf "$dir/$old"
	mv "$dir/$old.tmp" "$dir/$old"
fi
rm -f "$bin/runsc.next"
ln -s "$dir/$new/runsc" "$bin/runsc.next"
mv -f "$bin/runsc.next" "$bin/runsc"
echo "runsc is gVisor $new"
`, from, to, unpack)
}

// gvisorRollbackScript points bin/runsc back to release from when it points to to, and deletes to.
// A runsc file of the install that the swap never replaced stays, and the release folders go.
func (c linuxConfig) gvisorRollbackScript(from, to string) string {
	return c.gvisorScriptHead(from, to) + fmt.Sprintf(`old=%s
new=%s
rm -f "$bin/runsc.next"
if [ -L "$bin/runsc" ]; then
	if [ "$(readlink "$bin/runsc")" = "$dir/$new/runsc" ]; then
		ln -s "$dir/$old/runsc" "$bin/runsc.next"
		mv -f "$bin/runsc.next" "$bin/runsc"
	fi
	rm -rf "$dir/$new" "$dir/$new.tmp"
else
	rm -rf "$dir"
fi
echo "runsc is $(readlink "$bin/runsc" || echo "$bin/runsc")"
`, from, to)
}

// gvisorPruneScript deletes every release but keep, and the gvisor-bin of the install, once
// bin/runsc points to keep.
func (c linuxConfig) gvisorPruneScript(keep string) string {
	return c.gvisorScriptHead(keep) + fmt.Sprintf(`new=%s
if [ "$(readlink "$bin/runsc")" != "$dir/$new/runsc" ]; then
	echo "$bin/runsc does not point to gVisor $new" >&2
	exit 1
fi
for d in "$dir"/*; do
	[ "$d" = "$dir/$new" ] || rm -rf "$d"
done
rm -rf "$bin/gvisor-bin"
`, keep)
}

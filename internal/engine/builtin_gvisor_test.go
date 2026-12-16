package engine

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

const oldRelease = "20261019.0"

// shGVisor is the Linux system of an engine in a temp folder: its root scripts run with sh here.
type shGVisor struct {
	*fakePlatform
	t     *testing.T
	cfg   linuxConfig
	dir   string // engineDir
	stdin bool   // gvisorStage sends a tar on stdin (VM), else a folder (Linux host)

	mu      sync.Mutex
	scripts int
}

func runscBody(release string) string {
	return "#!/bin/sh\necho 'runsc version release-" + release + "'\necho 'spec: 1.2.1'\n"
}

// newSHGVisor installs runsc of release old in bin/, as an install does.
func newSHGVisor(t *testing.T) *shGVisor {
	t.Helper()
	root := t.TempDir()
	s := &shGVisor{t: t, cfg: linuxConfig{Name: "knoll-engine", Root: root}, dir: filepath.Join(root, "home", "engine")}
	s.fakePlatform = &fakePlatform{status: model.EngineRunning, noSize: true}
	s.config = []byte(`{"runtimes":{"runsc":{"path":"` + s.cfg.bin() + `/runsc","runtimeArgs":["--platform=systrap","--overlay2=none","--allow-suid"]}}}`)
	write(t, s.cfg.bin()+"/runsc", runscBody(oldRelease), 0o755)
	write(t, s.cfg.bin()+"/gvisor-bin/gvisor_sentry", "old sentry", 0o755)
	if err := saveState(s.dir, engineState{Installed: true, Versions: "docker 29.9.2, gvisor " + oldRelease + ", lima 2.2.1"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func write(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func (s *shGVisor) gvisorLinux() (linuxConfig, string) { return s.cfg, "x86_64" }
func (s *shGVisor) engineDir() string                  { return s.dir }

func (s *shGVisor) sh(ctx context.Context, script string, stdin io.Reader) error {
	s.mu.Lock()
	s.scripts++
	s.mu.Unlock()
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Stdin = stdin
	out, err := cmd.CombinedOutput()
	if err != nil {
		return errors.New(string(out))
	}
	return nil
}

func (s *shGVisor) gvisorStage(ctx context.Context, tarball string, script func(string) string) error {
	if s.stdin {
		pr := gvisorTar(tarball)
		err := s.sh(ctx, script(""), pr)
		pr.CloseWithError(err)
		return err
	}
	src := filepath.Join(s.dir, "gvisor.new")
	if err := unpackRunsc(tarball, src); err != nil {
		return err
	}
	defer os.RemoveAll(src)
	return s.sh(ctx, script(src), nil)
}

func (s *shGVisor) gvisorRoot(ctx context.Context, script string) error {
	return s.sh(ctx, script, nil)
}

func (p *shGVisor) gvisorSwap(ctx context.Context, from, to, tarball string) error {
	return swapByScript(ctx, p, from, to, tarball)
}

func (p *shGVisor) gvisorRollback(ctx context.Context, from, to string) error {
	return rollbackByScript(ctx, p, from, to)
}

func (p *shGVisor) gvisorPrune(ctx context.Context, keep string) error {
	return pruneByScript(ctx, p, keep)
}

func (s *shGVisor) runscVersion(ctx context.Context, runsc string) (string, error) {
	out, err := exec.CommandContext(ctx, runsc, "--version").CombinedOutput()
	return string(out), err
}

// release is the gVisor release that bin/runsc answers with.
func (s *shGVisor) release() string {
	s.t.Helper()
	out, err := s.runscVersion(context.Background(), s.cfg.bin()+"/runsc")
	if err != nil {
		s.t.Fatalf("runsc --version: %v %s", err, out)
	}
	rel, err := parseRunscVersion(out)
	if err != nil {
		s.t.Fatal(err)
	}
	return rel
}

func (s *shGVisor) link() string {
	l, _ := os.Readlink(s.cfg.bin() + "/runsc")
	return l
}

func (s *shGVisor) stateGVisor() string {
	st, _ := loadState(s.dir)
	return parseVersions(st.Versions)[componentGVisor]
}

// fakeRelease serves a release tarball whose runsc answers with answer instead of the download.
func fakeRelease(t *testing.T, answer string) *int {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gvisor.tgz")
	writeTgz(t, p, []entry{
		{name: "runsc", body: runscBody(answer), typ: tar.TypeReg},
		{name: "gvisor-bin/", typ: tar.TypeDir},
		{name: "gvisor-bin/gvisor_sentry", body: "new sentry", typ: tar.TypeReg},
		{name: "containerd-shim-runsc-v1", body: "x", typ: tar.TypeReg},
	})
	calls := new(int)
	old := gvisorFetch
	gvisorFetch = func(_ context.Context, _ artifact, dir string, _ *tracker, _ string) (string, error) {
		*calls++
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		dst := filepath.Join(dir, "gvisor.tgz")
		b, _ := os.ReadFile(p)
		return dst, os.WriteFile(dst, b, 0o644)
	}
	t.Cleanup(func() { gvisorFetch = old })
	return calls
}

func newTracker4() *tracker {
	return NewTracker((&builtin{p: &fakePlatform{}}).GVisorUpdateSteps()).inner()
}

func TestParseRunscVersion(t *testing.T) {
	if rel, err := parseRunscVersion("warning: x\nrunsc version release-20261130.0\nspec: 1.2.1\n"); err != nil || rel != "20261130.0" {
		t.Fatalf("%q %v", rel, err)
	}
	for _, bad := range []string{"", "runsc version release-1;rm -rf /\n", "runsc version 0.0.0\n"} {
		if rel, err := parseRunscVersion(bad); err == nil {
			t.Fatalf("%q: got %q", bad, rel)
		}
	}
}

func TestVersionsStateAndCompare(t *testing.T) {
	if got := parseVersions(versionsString()); got[componentGVisor] != gvisorRelease || got[componentDocker] != dockerVersion || got[componentLima] != limaVersion {
		t.Fatalf("round trip: %v", got)
	}
	dir := t.TempDir()
	if err := saveState(dir, engineState{Installed: true, Versions: "docker 29.9.2, gvisor 20261019.0, lima 2.2.1", Port: 7}); err != nil {
		t.Fatal(err)
	}
	if err := recordGVisor(dir, "20261130.0"); err != nil {
		t.Fatal(err)
	}
	st, _ := loadState(dir)
	if st.Versions != "docker 29.9.2, gvisor 20261130.0, lima 2.2.1" || st.Port != 7 || !st.Installed {
		t.Fatalf("state after the update: %+v", st)
	}

	vs := engineVersions(map[string]string{componentDocker: "29.0.0", componentGVisor: oldRelease}, "linux")
	if len(vs) != 2 || vs[0].Component != componentGVisor || !vs[0].Outdated || vs[0].Action != model.EngineActionUpdateGVisor ||
		vs[0].Installed != oldRelease || vs[0].Pinned != gvisorRelease {
		t.Fatalf("linux gvisor: %+v", vs)
	}
	if !vs[1].Outdated || vs[1].Action != "" {
		t.Fatalf("docker is reported only: %+v", vs[1])
	}
	vs = engineVersions(pinnedVersions(), "darwin")
	if len(vs) != 3 || vs[2].Component != componentLima || gvisorOutdated(vs) || slices.ContainsFunc(vs, func(v model.EngineVersion) bool { return v.Outdated }) {
		t.Fatalf("darwin current: %+v", vs)
	}
	// An unknown gVisor counts as outdated (the update reads the real one); an unknown Docker does not.
	vs = engineVersions(map[string]string{}, "windows")
	if !gvisorOutdated(vs) || vs[1].Outdated {
		t.Fatalf("unknown: %+v", vs)
	}
}

func TestUpdateGVisorSwapsAndPrunes(t *testing.T) {
	for _, stdin := range []bool{false, true} {
		s := newSHGVisor(t)
		s.stdin = stdin
		fakeRelease(t, gvisorRelease)
		tested := false
		res, err := updateGVisor(context.Background(), s, s, newTracker4(), func(context.Context) error {
			tested = true
			// The test runs on the new runsc, and the old release waits next to it.
			if s.release() != gvisorRelease || s.link() != s.cfg.gvisorDir()+"/"+gvisorRelease+"/runsc" {
				t.Errorf("runsc during the test: %s -> %s", s.release(), s.link())
			}
			if b, _ := os.ReadFile(s.cfg.gvisorDir() + "/" + oldRelease + "/gvisor-bin/gvisor_sentry"); string(b) != "old sentry" {
				t.Errorf("old release not kept: %q", b)
			}
			return nil
		})
		if err != nil || !tested || res.From != oldRelease || res.To != gvisorRelease {
			t.Fatalf("stdin=%v: %+v %v tested=%v", stdin, res, err, tested)
		}
		if b, _ := os.ReadFile(s.cfg.gvisorDir() + "/" + gvisorRelease + "/gvisor-bin/gvisor_sentry"); string(b) != "new sentry" {
			t.Fatalf("new helpers: %q", b)
		}
		if exists(s.cfg.gvisorDir()+"/"+oldRelease) || exists(s.cfg.bin()+"/gvisor-bin") || exists(s.cfg.gvisorDir()+"/"+gvisorRelease+"/containerd-shim-runsc-v1") {
			t.Fatal("old release, old helpers or the shim left")
		}
		if s.stateGVisor() != gvisorRelease || exists(filepath.Join(s.dir, "images", "gvisor.tgz")) || exists(filepath.Join(s.dir, "gvisor.new")) {
			t.Fatalf("state %s, or the download stays", s.stateGVisor())
		}
		if s.writes != 0 || s.reloads != 0 || s.restarts != 0 {
			t.Fatalf("daemon.json writes %d reloads %d restarts %d: the swap needs none", s.writes, s.reloads, s.restarts)
		}
	}
}

func TestUpdateGVisorFromAnUpdatedRelease(t *testing.T) {
	s := newSHGVisor(t)
	// A previous update left bin/runsc as a link into its release folder.
	old := s.cfg.gvisorDir() + "/" + oldRelease
	write(t, old+"/runsc", runscBody(oldRelease), 0o755)
	os.RemoveAll(s.cfg.bin() + "/runsc")
	os.RemoveAll(s.cfg.bin() + "/gvisor-bin")
	if err := os.Symlink(old+"/runsc", s.cfg.bin()+"/runsc"); err != nil {
		t.Fatal(err)
	}
	fakeRelease(t, gvisorRelease)
	if _, err := updateGVisor(context.Background(), s, s, newTracker4(), func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if s.release() != gvisorRelease || exists(old) {
		t.Fatalf("runsc %s, old folder kept %v", s.release(), exists(old))
	}
}

func TestUpdateGVisorRollsBackAfterAFailedTest(t *testing.T) {
	s := newSHGVisor(t)
	fakeRelease(t, gvisorRelease)
	_, err := updateGVisor(context.Background(), s, s, newTracker4(), func(context.Context) error {
		return errors.New("the sandbox did not start")
	})
	if err == nil || !strings.Contains(err.Error(), "the sandbox did not start") || !strings.Contains(err.Error(), "put gVisor "+oldRelease+" back") {
		t.Fatalf("err = %v", err)
	}
	if s.release() != oldRelease || s.link() != s.cfg.gvisorDir()+"/"+oldRelease+"/runsc" {
		t.Fatalf("after the rollback: %s -> %s", s.release(), s.link())
	}
	if exists(s.cfg.gvisorDir()+"/"+gvisorRelease) || s.stateGVisor() != oldRelease {
		t.Fatalf("new release left, or state %s", s.stateGVisor())
	}
	// The next try starts from the link and works.
	if _, err := updateGVisor(context.Background(), s, s, newTracker4(), func(context.Context) error { return nil }); err != nil || s.release() != gvisorRelease {
		t.Fatalf("second try: %v %s", err, s.release())
	}
}

func TestUpdateGVisorRollsBackACanceledTest(t *testing.T) {
	s := newSHGVisor(t)
	fakeRelease(t, gvisorRelease)
	ctx, cancel := context.WithCancel(context.Background())
	_, err := updateGVisor(ctx, s, s, newTracker4(), func(ctx context.Context) error {
		cancel()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) || s.release() != oldRelease {
		t.Fatalf("err %v runsc %s", err, s.release())
	}
}

func TestUpdateGVisorKeepsTheInstallWhenTheReleaseIsBad(t *testing.T) {
	s := newSHGVisor(t)
	fakeRelease(t, "20250101.0") // the tarball holds another release than the pin
	_, err := updateGVisor(context.Background(), s, s, newTracker4(), func(context.Context) error {
		t.Fatal("no test without a switch")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "the new runsc answers") {
		t.Fatalf("err = %v", err)
	}
	if s.link() != "" || s.release() != oldRelease || exists(s.cfg.gvisorDir()) || !exists(s.cfg.bin()+"/gvisor-bin/gvisor_sentry") {
		t.Fatalf("the install changed: link %q release %s", s.link(), s.release())
	}
}

func TestUpdateGVisorRefusesAForeignRuntimePath(t *testing.T) {
	s := newSHGVisor(t)
	calls := fakeRelease(t, gvisorRelease)
	s.config = []byte(`{"runtimes":{"runsc":{"path":"/usr/local/bin/runsc"}}}`)
	if _, err := updateGVisor(context.Background(), s, s, newTracker4(), nil); err == nil || !strings.Contains(err.Error(), "/usr/local/bin/runsc") {
		t.Fatalf("err = %v", err)
	}
	if *calls != 0 || s.scripts != 0 || s.release() != oldRelease {
		t.Fatalf("downloads %d scripts %d", *calls, s.scripts)
	}
}

func TestUpdateGVisorWhenCurrentOnlyRecords(t *testing.T) {
	s := newSHGVisor(t)
	write(t, s.cfg.bin()+"/runsc", runscBody(gvisorRelease), 0o755)
	calls := fakeRelease(t, gvisorRelease)
	res, err := updateGVisor(context.Background(), s, s, newTracker4(), nil)
	if err != nil || res.From != gvisorRelease || *calls != 0 || s.scripts != 0 || s.stateGVisor() != gvisorRelease {
		t.Fatalf("%+v %v downloads %d scripts %d state %s", res, err, *calls, s.scripts, s.stateGVisor())
	}
}

func TestBuiltinGVisorUpdateRules(t *testing.T) {
	s := newSHGVisor(t)
	fakeRelease(t, gvisorRelease)
	b := newBuiltin(s)
	ctx := context.Background()
	e := b.Info(ctx)
	b.wait() // the configuration check of a running engine
	if !slices.Contains(e.Actions, model.EngineActionUpdateGVisor) || !gvisorOutdated(e.Versions) || e.Versions[0].Installed != oldRelease {
		t.Fatalf("outdated engine: actions %v versions %+v", e.Actions, e.Versions)
	}

	gate := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := b.UpdateGVisor(ctx, nil, func(context.Context) error { <-gate; return nil })
		done <- err
	}()
	waitInfo(t, b, func(e model.Engine) bool { return !slices.Contains(e.Actions, model.EngineActionStop) })
	if err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionStop}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stop during the update: %v", err)
	}
	if _, err := b.UpdateGVisor(ctx, nil, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second update: %v", err)
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	e = b.Info(ctx)
	if slices.Contains(e.Actions, model.EngineActionUpdateGVisor) || gvisorOutdated(e.Versions) || !slices.Contains(e.Actions, model.EngineActionStop) {
		t.Fatalf("after the update: actions %v versions %+v", e.Actions, e.Versions)
	}

	s.fakePlatform.mu.Lock()
	s.status = model.EngineStopped
	s.fakePlatform.mu.Unlock()
	if _, err := b.UpdateGVisor(ctx, nil, nil); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("update of a stopped engine: %v", err)
	}
}

func TestReinstallDropsGVisorReleases(t *testing.T) {
	c := linuxConfig{Name: "knoll-engine", Group: "knoll", Bridge: "knoll0", Subnet: "10.213.0.0/16", Init: initSystemd, Firewall: firewallNft}
	s, err := c.setupScript("/home/u/.knoll/engine/bin")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, "rm -rf /opt/knoll-engine/bin /opt/knoll-engine/gvisor\n") {
		t.Fatalf("setup script keeps old gVisor releases:\n%s", s)
	}
}

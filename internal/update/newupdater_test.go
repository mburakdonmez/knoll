package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// fakeUpdater builds testdata/fakeupdater as a release binary of version, with the LDFLAGS of scripts/lib.sh.
func fakeUpdater(t *testing.T, version string, ldflags ...string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake installation is a shell script")
	}
	out := filepath.Join(t.TempDir(), "knoll")
	const bi = "github.com/mburakdonmez/knoll/internal/buildinfo"
	ld := append([]string{"-s", "-w", "-X", bi + ".Version=" + version, "-X", bi + ".releaseMark=knoll-release-version:" + version + ";"}, ldflags...)
	cmd := exec.Command("go", "build", "-trimpath", "-o", out, "-ldflags", strings.Join(ld, " "), "./testdata/fakeupdater")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the fake updater: %v\n%s", err, b)
	}
	return out
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// tarGzOf is a CLI archive with bin as knoll, in the layout of scripts/dist-cli.sh.
func tarGzOf(t *testing.T, bin []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for name, body := range map[string][]byte{"knoll_x/knoll": bin, "knoll_x/LICENSE": []byte("license")} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write(body)
	}
	tw.Close()
	gz.Close()
	return b.Bytes()
}

func zipOf(t *testing.T, name string, body []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, err := zw.Create("knoll_x/" + name)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(body)
	zw.Close()
	return b.Bytes()
}

func writeTemp(t *testing.T, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The version comes from the build information of a stripped release binary, without a start.
func TestBinaryVersion(t *testing.T) {
	if got, err := BinaryVersion(fakeUpdater(t, "v0.2.91")); err != nil || got != "v0.2.91" {
		t.Fatalf("version %q, %v", got, err)
	}
	script := writeTemp(t, "knoll", []byte("#!/bin/sh\necho 'knoll version v0.2.91'\n"))
	if _, err := BinaryVersion(script); err == nil {
		t.Fatal("a script has a version")
	}
}

// PrepareUpdater extracts or copies the binary to updates/run/<id>/knoll and checks it before
// the start. A binary that fails a check leaves nothing.
func TestPrepareUpdater(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	good := fakeUpdater(t, "v0.2.91")
	for name, src := range map[string]UpdaterSource{
		"job_tar":    {Archive: writeTemp(t, "a.tar.gz", tarGzOf(t, readFile(t, good)))},
		"job_binary": {Binary: good},
	} {
		exe, err := PrepareUpdater(ctx, home, name, src, v0291, runtime.GOOS)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		fi, err := os.Stat(exe)
		if err != nil || exe != filepath.Join(RunDir(home), name, "knoll") || fi.Mode().Perm() != 0o755 {
			t.Fatalf("%s: %s %v %v", name, exe, fi, err)
		}
	}
	// The Windows CLI archive is a .zip with knoll.exe.
	exe, err := PrepareUpdater(ctx, home, "job_zip", UpdaterSource{Archive: writeTemp(t, "a.zip", zipOf(t, "knoll.exe", readFile(t, good)))}, v0291, "windows")
	if err != nil || filepath.Base(exe) != "knoll.exe" {
		t.Fatalf("zip: %s, %v", exe, err)
	}

	script := writeTemp(t, "knoll", []byte("#!/bin/sh\necho 1\n"))
	for _, c := range []struct {
		name string
		src  UpdaterSource
		want string
	}{
		{"wrong version", UpdaterSource{Binary: fakeUpdater(t, "v0.2.92")}, "the updater is version v0.2.92, want v0.2.91"},
		{"does not run", UpdaterSource{Binary: fakeUpdater(t, "v0.2.91", "-X", "main.broken=1")}, "the updater does not run"},
		{"older protocol", UpdaterSource{Binary: fakeUpdater(t, "v0.2.91", "-X", "main.protocol=0")}, "reads run file protocol 0"},
		{"no build information", UpdaterSource{Binary: script}, "read the version of knoll"},
		{"no knoll in the archive", UpdaterSource{Archive: writeTemp(t, "b.zip", zipOf(t, "other", []byte("x")))}, "has no knoll"},
		{"nothing", UpdaterSource{}, "no file of the new version"},
	} {
		id := "job_" + strings.ReplaceAll(c.name, " ", "_")
		_, err := PrepareUpdater(ctx, home, id, c.src, v0291, runtime.GOOS)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
		if _, err := os.Stat(filepath.Join(RunDir(home), id)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the run folder stayed: %v", c.name, err)
		}
	}
}

// updaterSetup is a staged-file installation (an AppImage plan, so that the update file has no knoll)
// of v0.2.90 and a repo with v0.2.91 and its CLI archive.
type updaterSetup struct {
	*cliSetup
	mu      sync.Mutex
	starts  []string // the binaries that StartUpdater started
	deadNew bool     // StartUpdater starts nothing for the updater of the new version
}

func newUpdaterSetup(t *testing.T, files map[string][]byte, tamper map[string][]byte) *updaterSetup {
	t.Helper()
	s := &updaterSetup{cliSetup: &cliSetup{home: t.TempDir(), repo: newFakeRepo(t)}}
	s.target = filepath.Join(t.TempDir(), "Knoll.AppImage")
	if err := os.WriteFile(s.target, []byte("#!/bin/sh\necho 'knoll version v0.2.90'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.plan = Plan{Method: model.UpdateMethodSelf, Kind: KindAppImage, Target: s.target, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	all := map[string][]byte{s.plan.Asset(v0291): []byte("#!/bin/sh\necho 'knoll version v0.2.91'\n")}
	for k, v := range files {
		all[k] = v
	}
	rel := &fakeRelease{tag: "v0.2.91", files: all}
	if tamper != nil {
		rel.sums = sumsOf(all) // signed for the files before the change
		for k, v := range tamper {
			all[k] = v
		}
	}
	s.repo.add(rel)
	return s
}

func sumsOf(files map[string][]byte) []byte {
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var b bytes.Buffer
	for _, n := range names {
		sum := sha256.Sum256(files[n])
		fmt.Fprintf(&b, "%s  %s\n", hex.EncodeToString(sum[:]), n)
	}
	return b.Bytes()
}

func (s *updaterSetup) config() Config {
	cfg := s.cliSetup.config()
	run := inProcess(s.home, func() UpdaterSys { return fakeSys(ExecRunner, s.health) })
	cfg.FirstCheck = time.Hour
	cfg.UpdaterExe = s.target
	cfg.StartUpdater = func(exe, id string) error {
		s.mu.Lock()
		s.starts = append(s.starts, exe)
		dead := s.deadNew && filepath.Base(filepath.Dir(exe)) != "installed"
		s.mu.Unlock()
		if dead {
			return nil // the new binary does not start
		}
		return run(exe, id)
	}
	return cfg
}

func (s *updaterSetup) started() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.starts)
}

// apply updates and returns the run file of the ended run.
func (s *updaterSetup) apply(t *testing.T, m *Manager) *RunFile {
	t.Helper()
	ctx := context.Background()
	if st, _ := m.Check(ctx); st.State != model.UpdateAvailable {
		t.Fatalf("check: %+v", st)
	}
	if _, err := m.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the end of the run", func() bool {
		st := m.Status()
		return st.Run != nil && st.Run.State != model.UpdateRunRunning
	})
	f, err := ReadRun(s.home, m.Status().Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if f.Run.State != model.UpdateRunSucceeded || f.Protocol != RunProtocol || f.UpdaterPID == 0 {
		t.Fatalf("run: %+v", f)
	}
	if v, _ := versionOf(s.target); v != "v0.2.91" {
		t.Fatalf("installed %s", v)
	}
	return f
}

// The manager downloads the CLI archive, checks it with the installed key, and starts its updater.
func TestManagerStartsTheNewUpdater(t *testing.T) {
	cli := CLIAsset(runtime.GOOS, runtime.GOARCH, v0291)
	s := newUpdaterSetup(t, map[string][]byte{cli: tarGzOf(t, readFile(t, fakeUpdater(t, "v0.2.91")))}, nil)
	m := New(s.config())
	defer m.Close()
	f := s.apply(t, m)
	want := filepath.Join(RunDir(s.home), f.Run.ID, "knoll")
	if got := s.started(); !slices.Equal(got, []string{want}) || f.Request.Updater != want || f.Request.Fallback != "" {
		t.Fatalf("started %v; request updater %q, fallback %q", got, f.Request.Updater, f.Request.Fallback)
	}
	if _, err := os.Stat(filepath.Join(s.home, "updates", "0.2.91", cli)); err != nil {
		t.Fatalf("the verified archive: %v", err)
	}
}

// Without an updater of the new version that passes every check and starts, the updater
// of the installed version runs, and the run file says why.
func TestManagerFallsBackToTheInstalledUpdater(t *testing.T) {
	cli := CLIAsset(runtime.GOOS, runtime.GOARCH, v0291)
	good := tarGzOf(t, readFile(t, fakeUpdater(t, "v0.2.91")))
	defer func(d time.Duration) { newUpdaterWait = d }(newUpdaterWait)
	newUpdaterWait = 300 * time.Millisecond
	for _, c := range []struct {
		name          string
		files, tamper map[string][]byte
		dead          bool
		why           string
	}{
		{"tampered archive", map[string][]byte{cli: good}, map[string][]byte{cli: append(slices.Clone(good), 0)}, false, "checksum mismatch"},
		{"wrong version", map[string][]byte{cli: tarGzOf(t, readFile(t, fakeUpdater(t, "v0.2.92")))}, nil, false, "the updater is version v0.2.92"},
		{"no archive in the release", nil, nil, false, "v0.2.91 has no " + cli},
		{"does not start", map[string][]byte{cli: good}, nil, true, "it did not start: no pid in the run file after 300ms"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newUpdaterSetup(t, c.files, c.tamper)
			s.deadNew = c.dead
			m := New(s.config())
			defer m.Close()
			f := s.apply(t, m)
			installed := filepath.Join(RunDir(s.home), f.Run.ID, "installed", "knoll")
			if !strings.Contains(f.Request.Fallback, c.why) || f.Request.Updater != installed {
				t.Fatalf("request updater %q, fallback %q, want %q", f.Request.Updater, f.Request.Fallback, c.why)
			}
			got := s.started()
			if got[len(got)-1] != installed || (c.dead && len(got) != 2) || (!c.dead && len(got) != 1) {
				t.Fatalf("started %v", got)
			}
			if !slices.ContainsFunc(f.Run.Log, func(l string) bool { return strings.Contains(l, "does not run ("+f.Request.Fallback+")") }) {
				t.Fatalf("the run log does not tell the fallback: %v", f.Run.Log)
			}
		})
	}
}

// writeRunJSON writes a run file as an older or newer manager would.
func writeRunJSON(t *testing.T, home, id string, v map[string]any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(RunDir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(RunPath(home, id), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The updater runs the run file of an older manager (protocol 0, fields missing), and leaves a run
// file of a newer protocol or of another updater alone.
func TestUpdaterRunFileProtocol(t *testing.T) {
	s := newCLISetup(t)
	request := func(t *testing.T) (RunRequest, map[string]any) {
		r := cliRun(t, s, StartNone)
		r.PID = 0
		b, _ := json.Marshal(r)
		var m map[string]any
		json.Unmarshal(b, &m)
		delete(m, "goos")
		delete(m, "goarch")
		delete(m, "start")
		return r, m
	}
	run := func(t *testing.T, r RunRequest) error {
		f, err := ReadRun(s.home, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		u := &Updater{Home: s.home, Req: f.Request, Sys: fakeSys(ExecRunner, s.health), Exe: "/new/knoll", Version: "v0.2.91"}
		return u.Run(context.Background())
	}

	t.Run("older manager", func(t *testing.T) {
		r, req := request(t)
		writeRunJSON(t, s.home, r.ID, map[string]any{"request": req, "run": map[string]any{"id": r.ID, "state": model.UpdateRunRunning}})
		if err := run(t, r); err != nil {
			t.Fatal(err)
		}
		f, _ := ReadRun(s.home, r.ID)
		if f.Run.State != model.UpdateRunSucceeded || f.Protocol != RunProtocol || f.UpdaterVersion != "v0.2.91" ||
			f.Request.GOOS != runtime.GOOS || f.Request.Start != StartNone {
			t.Fatalf("run file %+v", f)
		}
	})
	for _, c := range []struct {
		name string
		file func(id string, req map[string]any) map[string]any
		want error
	}{
		{"newer protocol", func(id string, req map[string]any) map[string]any {
			return map[string]any{"protocol": RunProtocol + 1, "request": req, "run": map[string]any{"id": id, "state": model.UpdateRunRunning}}
		}, ErrProtocol},
		{"another updater", func(id string, req map[string]any) map[string]any {
			req["updater"] = "/installed/knoll"
			return map[string]any{"protocol": RunProtocol, "request": req, "run": map[string]any{"id": id, "state": model.UpdateRunRunning}}
		}, ErrNotOwner},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, req := request(t)
			writeRunJSON(t, s.home, r.ID, c.file(r.ID, req))
			before := readFile(t, RunPath(s.home, r.ID))
			if err := run(t, r); !errors.Is(err, c.want) {
				t.Fatalf("run: %v, want %v", err, c.want)
			}
			if !bytes.Equal(readFile(t, RunPath(s.home, r.ID)), before) {
				t.Fatal("the updater changed a run file that it refused")
			}
			if UpdaterRunning(s.home) {
				t.Fatal("the updater kept the lock")
			}
		})
	}
}

// The new process removes the updater copies of an ended run (both binaries, about 50 MB each).
func TestRemoveCopyRemovesBothUpdaters(t *testing.T) {
	s := newCLISetup(t)
	m := New(s.config())
	defer m.Close()
	dir := filepath.Join(RunDir(s.home), "job_x")
	for _, p := range []string{filepath.Join(dir, "knoll"), filepath.Join(dir, "installed", "knoll")} {
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte("x"), 0o755)
	}
	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	m.removeCopy(&RunFile{Run: model.UpdateRun{ID: "job_x"}, UpdaterPID: ended.Process.Pid})
	waitFor(t, "the removal", func() bool { _, err := os.Stat(dir); return errors.Is(err, os.ErrNotExist) })
}

// A node that upgrades with the hub's files also asks for the CLI archive when its update file has no knoll.
func TestHubFilesWithTheUpdater(t *testing.T) {
	head := []string{"SHA256SUMS", "SHA256SUMS.sig"}
	for _, c := range []struct {
		plan Plan
		want []string
	}{
		{Plan{Kind: KindCLI, GOOS: "linux", GOARCH: "arm64"}, []string{"knoll_0.2.91_linux_arm64.tar.gz"}},
		{Plan{Kind: KindMacApp, GOOS: "darwin", GOARCH: "arm64"}, []string{"Knoll-0.2.91-macos-universal.zip"}},
		{Plan{Kind: KindWindowsPortable, GOOS: "windows", GOARCH: "amd64"}, []string{"Knoll-0.2.91-windows-amd64.zip"}},
		{Plan{Kind: KindAppImage, GOOS: "linux", GOARCH: "amd64"}, []string{"Knoll-0.2.91-linux-x86_64.AppImage", "knoll_0.2.91_linux_amd64.tar.gz"}},
		{Plan{Kind: KindDeb, GOOS: "linux", GOARCH: "amd64"}, []string{"knoll_0.2.91_amd64.deb", "knoll_0.2.91_linux_amd64.tar.gz"}},
		{Plan{Kind: KindWindowsSetup, GOOS: "windows", GOARCH: "amd64"}, []string{"Knoll-0.2.91-windows-amd64-setup.exe", "knoll_0.2.91_windows_amd64.zip"}},
	} {
		if got := c.plan.HubFiles(v0291); !slices.Equal(got, append(slices.Clone(head), c.want...)) {
			t.Errorf("%s: %v", c.plan.Kind, got)
		}
	}
}

// The formula archive that the manager checked goes into the Homebrew cache without a second download.
func TestBrewPredownloadCopiesTheCheckedFile(t *testing.T) {
	c := newCaskTap(t)
	ev := &pkgEvents{}
	r := ev.run(&fakeRunner{answer: c.answer}, c.sum)
	r.File = writeTemp(t, "Knoll.dmg", c.data)
	if _, err := r.Brew(context.Background(), caskTestPlan, v0291); err != nil {
		t.Fatal(err)
	}
	size := int64(len(c.data))
	if got, err := os.ReadFile(c.cache); err != nil || !bytes.Equal(got, c.data) || c.requestCount() != 0 ||
		!slices.Equal(ev.bytes, [][2]int64{{size, size}}) || !strings.Contains(ev.log(), "Copied Knoll-0.2.91-macos-universal.dmg") {
		t.Fatalf("cache %v, %d requests, bytes %v, log:\n%s", err, c.requestCount(), ev.bytes, ev.log())
	}

	// A file that does not match the signed sums is not used.
	c = newCaskTap(t)
	ev = &pkgEvents{}
	r = ev.run(&fakeRunner{answer: c.answer}, c.sum)
	r.File = writeTemp(t, "Knoll.dmg", []byte("changed"))
	if _, err := r.Brew(context.Background(), caskTestPlan, v0291); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(c.cache); !bytes.Equal(got, c.data) || c.requestCount() == 0 {
		t.Fatalf("the changed file went into the cache (%d requests)", c.requestCount())
	}
}

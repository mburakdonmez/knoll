package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/roothelper"
)

const (
	fakeSudo      = "/fake/sudo"
	fakePkexec    = "/fake/pkexec"
	fakeSystemctl = "/fake/systemctl"
)

// rootHost is a machine with sudo for the tests: the root commands run as the test user on a target
// in a temporary folder, and systemctl only records what it restarts.
type rootHost struct {
	mu       sync.Mutex
	deny     map[string]bool // commands that `sudo -n -l` refuses
	root     []string        // the root commands that ran, in order
	active   map[string]bool // systemctl is-active
	restarts map[string]int
	// crashing services stop right after each start: each `systemctl show` sees one more NRestarts.
	crashing map[string]bool
	nrestart map[string]int
}

func newRootHost() *rootHost {
	return &rootHost{deny: map[string]bool{}, active: map[string]bool{}, restarts: map[string]int{},
		crashing: map[string]bool{}, nrestart: map[string]int{}}
}

func (h *rootHost) tools() RootTools {
	t := HostRootTools()
	t.Sudo, t.Pkexec, t.Systemctl = fakeSudo, fakePkexec, fakeSystemctl
	return t
}

func (h *rootHost) ran() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.root...)
}

func (h *rootHost) run(ctx context.Context, c Command, line func(string)) error {
	switch c.Path {
	case fakeSudo:
		args := c.Args
		if len(args) > 0 && args[0] == "-n" {
			args = args[1:]
		}
		if len(args) > 0 && args[0] == "-l" {
			if h.deny[strings.Join(args[1:], " ")] {
				return errors.New("sudo: a password is required")
			}
			return nil
		}
		h.mu.Lock()
		h.root = append(h.root, strings.Join(args, " "))
		h.mu.Unlock()
		return h.run(ctx, Command{Path: args[0], Args: args[1:]}, line)
	case fakeSystemctl:
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case len(c.Args) == 3 && c.Args[0] == "--user" && c.Args[1] == "restart":
			h.restarts["user:"+c.Args[2]]++
			return nil
		case len(c.Args) == 2 && c.Args[0] == "restart":
			h.restarts[c.Args[1]]++
			h.active[c.Args[1]] = true
			h.nrestart[c.Args[1]] = 0 // like systemd: a restart by hand sets NRestarts back to 0
			return nil
		case len(c.Args) == 7 && c.Args[0] == "show" && c.Args[5] == "--":
			unit, state := c.Args[6], "active"
			if h.crashing[unit] {
				h.nrestart[unit]++
				state = "activating"
			}
			line(fmt.Sprintf("NRestarts=%d", h.nrestart[unit]))
			line("ActiveState=" + state)
			return nil
		case len(c.Args) == 3 && c.Args[0] == "is-active":
			if h.active[c.Args[2]] {
				return nil
			}
			return errors.New("inactive")
		}
		return errors.New("fake systemctl: " + strings.Join(c.Args, " "))
	}
	return ExecRunner(ctx, c, line)
}

// systemSetup is a cliSetup whose target only root may replace: a relay service runs it too.
type systemSetup struct {
	*cliSetup
	host  *rootHost
	relay func() (string, error) // the version that the relay answers
	units []SystemUnit
}

func newSystemSetup(t *testing.T) *systemSetup {
	s := &systemSetup{cliSetup: newCLISetup(t), host: newRootHost()}
	s.plan.Method = model.UpdateMethodSystem
	s.units = []SystemUnit{{Name: "knoll-relay-test.service", Relay: "http://127.0.0.1:17780"}}
	s.relay = func() (string, error) {
		if s.host.restarts["knoll-relay-test.service"] == 0 {
			return "v0.2.90", nil
		}
		return versionOf(s.target)
	}
	return s
}

func (s *systemSetup) rootStep(t *testing.T, prompt bool) *RootStep {
	t.Helper()
	r, err := NewRootStep(context.Background(), s.host.run, s.plan, s.home, RootSystem{Tools: s.host.tools()},
		func(context.Context, string, int) ([]SystemUnit, error) { return s.units, nil }, 1, prompt)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (s *systemSetup) sys(health func(context.Context) (string, error)) UpdaterSys {
	sys := fakeSys(s.host.run, health)
	sys.RelayVersion = func(context.Context, string) (string, error) {
		s.host.mu.Lock()
		defer s.host.mu.Unlock()
		return s.relay()
	}
	return sys
}

// request stages v0.2.91 like the manager and returns the run request of the system install.
func (s *systemSetup) request(t *testing.T) RunRequest {
	t.Helper()
	v := Version{Minor: 2, Patch: 91}
	asset := s.plan.Asset(v)
	dst := filepath.Join(s.home, "updates", "0.2.91", asset)
	os.MkdirAll(filepath.Dir(dst), 0o700)
	if err := os.WriteFile(dst, s.repo.find("v0.2.91").files[asset], 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := s.plan.StageSystem(context.Background(), dst, v, SystemStagePath(s.home))
	if err != nil {
		t.Fatal(err)
	}
	root := s.rootStep(t, false)
	if root.Way != RootSudo {
		t.Fatalf("way %s", root.Way)
	}
	root.Sum, _ = FileSum(st.item)
	r := NewRequest(s.plan, s.home, NewRunID(), Version{Minor: 2, Patch: 90}, v)
	r.UseStaged(st)
	r.Root = root
	r.Start, r.PID, r.Args = StartServer, 4242, []string{"serve"}
	r.Service = []string{fakeSystemctl, "--user", "restart", "knoll.service"}
	r.HealthTimeout = 400 * time.Millisecond
	return r
}

// The way to root: the root helper; else its silent setup; else a sudo rule that allows each exact
// command; else the setup with one prompt (Update now, knoll update); else Set up root access.
func TestChooseRootAccess(t *testing.T) {
	s := newSystemSetup(t)
	step := s.rootStep(t, false)
	ctx := context.Background()
	choose := func(sys RootSystem, prompt bool) RootAccess {
		sys.Tools = s.host.tools()
		return ChooseRootAccess(ctx, s.host.run, sys, step, prompt)
	}
	if a := choose(RootSystem{RootHelper: true}, false); a.Way != RootHelper {
		t.Fatalf("helper: %+v", a)
	}
	if a := choose(RootSystem{SetupSilent: true}, false); a.Way != RootSetup || a.Prompt {
		t.Fatalf("silent setup: %+v", a)
	}
	if a := choose(RootSystem{SetupPrompt: true}, false); a.Way != RootSudo {
		t.Fatalf("sudo rule: %+v", a)
	}
	// A sudo rule that misses one exact command (the restart of the relay) does not count.
	s.host.deny[strings.Join(step.restartCmd("knoll-relay-test.service"), " ")] = true
	for _, c := range []struct {
		name   string
		sys    RootSystem
		prompt bool
		want   RootAccess
	}{
		{"remote upgrade", RootSystem{SetupPrompt: true}, false, RootAccess{Way: RootManual}},
		{"no way to prompt", RootSystem{}, true, RootAccess{Way: RootManual}},
		{"Update now or knoll update", RootSystem{SetupPrompt: true}, true, RootAccess{Way: RootSetup, Prompt: true}},
	} {
		if a := choose(c.sys, c.prompt); a.Way != c.want.Way || a.Prompt != c.want.Prompt {
			t.Errorf("%s: %+v, want %+v", c.name, a, c.want)
		}
	}
	step.Way = RootManual
	if d := systemDetail(step, RootManual); !strings.Contains(d, "root access is not set up yet") {
		t.Errorf("detail %s", d)
	}
}

// The root commands name exact paths, so that a sudo rule can allow them; pkexec runs a list in one shell.
func TestRootCommands(t *testing.T) {
	s := &RootStep{Target: "/usr/local/bin/knoll", Staged: "/home/u/.knoll/updates/system/knoll", Mode: 0o755,
		Tools: RootTools{Sudo: "/usr/bin/sudo", Pkexec: "/usr/bin/pkexec", Sh: "/bin/sh", Install: "/usr/bin/install",
			Mv: "/usr/bin/mv", Cp: "/usr/bin/cp", Rm: "/usr/bin/rm", Systemctl: "/usr/bin/systemctl"},
		Units: []SystemUnit{{Name: "knoll-relay.service"}}}
	var got []string
	for _, c := range s.Commands() {
		got = append(got, strings.Join(c, " "))
	}
	want := []string{
		"/usr/bin/cp -p /usr/local/bin/knoll /usr/local/bin/knoll.knoll-backup",
		"/usr/bin/install -m 0755 -o 0 -g 0 /home/u/.knoll/updates/system/knoll /usr/local/bin/knoll.new",
		"/usr/bin/mv -f /usr/local/bin/knoll.new /usr/local/bin/knoll",
		"/usr/bin/rm -f /usr/local/bin/knoll.new",
		"/usr/bin/mv -f /usr/local/bin/knoll.knoll-backup /usr/local/bin/knoll",
		"/usr/bin/rm -f /usr/local/bin/knoll.knoll-backup",
		"/usr/bin/systemctl restart knoll-relay.service",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("commands\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	s.Way = RootSudo
	if c := s.argv(s.swapCmd()); c.Path != "/usr/bin/sudo" || c.Args[0] != "-n" || c.Args[1] != "/usr/bin/mv" {
		t.Errorf("sudo argv %v", c)
	}
	s.Way = RootPkexec
	c := s.argv(s.backupCmd(), s.copyCmd())
	if c.Path != "/usr/bin/pkexec" || c.Args[1] != "/bin/sh" || c.Args[2] != "-c" ||
		c.Args[3] != "set -e\n"+want[0]+"\n"+want[1] {
		t.Errorf("pkexec argv %q", c.Args)
	}
}

// The services of a system install come from `systemctl show`: the units whose ExecStart is the
// target, a relay with the address of its relay listener, and never the unit of the asking process.
func TestParseUnits(t *testing.T) {
	show := strings.Join([]string{
		"Id=knoll-relay.service\nExecStart={ path=/usr/local/bin/knoll ; argv[]=/usr/local/bin/knoll serve --relay-host --no-runner --listen=127.0.0.1:7781 --relay-listen=127.0.0.1:7780 ; ignore_errors=no ; start_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }\nEnvironment=KNOLL_HOME=/var/lib/knoll-relay HOME=/var/lib/knoll-relay\nMainPID=812",
		"Id=knoll-stripe-listen.service\nExecStart={ path=/usr/local/bin/knoll ; argv[]=/usr/local/bin/knoll stripe listen ; ignore_errors=no }\nEnvironment=\nMainPID=900",
		"Id=relay-env.service\nExecStart={ path=/usr/local/bin/knoll ; argv[]=/usr/local/bin/knoll serve ; ignore_errors=no }\nEnvironment=KNOLL_RELAY_HOST=1 KNOLL_RELAY_LISTEN=:9780\nMainPID=901",
		"Id=other.service\nExecStart={ path=/usr/bin/other ; argv[]=/usr/bin/other ; ignore_errors=no }\nMainPID=13",
		"Id=self.service\nExecStart={ path=/usr/local/bin/knoll ; argv[]=/usr/local/bin/knoll serve ; ignore_errors=no }\nMainPID=4242",
		"Id=no-exec.service\nExecStart=\nMainPID=0",
	}, "\n\n")
	got := parseUnits(show, "/usr/local/bin/knoll", 4242)
	want := []SystemUnit{
		{Name: "knoll-relay.service", Relay: "http://127.0.0.1:7780"},
		{Name: "knoll-stripe-listen.service"},
		{Name: "relay-env.service", Relay: "http://127.0.0.1:9780"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("units %+v, want %+v", got, want)
	}
	if u := relayURL([]string{"knoll", "serve", "--relay-host"}, nil); u != "http://127.0.0.1:7780" {
		t.Errorf("default relay listener %q", u)
	}
	if u := relayURL([]string{"knoll", "serve", "--relay-host", "--relay-listen", "10.0.0.2:1"}, nil); u != "http://10.0.0.2:1" {
		t.Errorf("relay listener %q", u)
	}
}

// A system install: the copy of the old binary and the swap run as root, the relay service restarts
// and answers with the new version, then the server restarts; the copy is removed at the end.
func TestSystemUpdaterSuccess(t *testing.T) {
	s := newSystemSetup(t)
	r := s.request(t)
	health := func(context.Context) (string, error) {
		if f, err := ReadRun(s.home, r.ID); err == nil && f.RestartAt != nil {
			return versionOf(s.target)
		}
		return "v0.2.90", nil
	}
	u := &Updater{Home: s.home, Req: r, Sys: s.sys(health)}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f, _ := ReadRun(s.home, r.ID)
	if f.Run.State != model.UpdateRunSucceeded || f.Run.Result != "Updated to v0.2.91" {
		t.Fatalf("run %+v", f.Run)
	}
	var ids []string
	for _, st := range f.Run.Progress.Steps {
		ids = append(ids, st.ID)
	}
	if want := []string{StepBackup, StepInstall, StepVerify, StepServices, StepStart}; !slices.Equal(ids, want) {
		t.Fatalf("steps %v", ids)
	}
	if l := f.Run.Progress.Steps[1].Label; l != "Install v0.2.91 as root (sudo)" {
		t.Errorf("install label %q", l)
	}
	if l := f.Run.Progress.Steps[3].Label; l != "Restart knoll-relay-test.service" {
		t.Errorf("services label %q", l)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.91" {
		t.Fatalf("installed %s", v)
	}
	for _, p := range []string{s.target + ".knoll-backup", s.target + ".new", SystemStagePath(s.home)} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is left", p)
		}
	}
	var kinds []string
	for _, c := range s.host.ran() {
		kinds = append(kinds, filepath.Base(strings.Fields(c)[0]))
	}
	if want := []string{"cp", "install", "mv", "systemctl", "rm"}; !slices.Equal(kinds, want) {
		t.Fatalf("root commands %v:\n%s", kinds, strings.Join(s.host.ran(), "\n"))
	}
}

// The relay does not answer with the new version: the copy goes back, the relay restarts on the old
// version, and the server never restarts.
func TestSystemUpdaterRollsBackWhenTheRelayFails(t *testing.T) {
	s := newSystemSetup(t)
	s.relay = func() (string, error) { // the new version of the relay does not start; the old one does
		if v, err := versionOf(s.target); err == nil && v == "v0.2.90" {
			return v, nil
		}
		return "", errors.New("connection refused")
	}
	r := s.request(t)
	healthCalls := 0
	health := func(context.Context) (string, error) {
		healthCalls++
		return "v0.2.90", nil
	}
	u := &Updater{Home: s.home, Req: r, Sys: s.sys(health)}
	if err := u.Run(context.Background()); err == nil {
		t.Fatal("no error")
	}
	f, _ := ReadRun(s.home, r.ID)
	if f.Run.State != model.UpdateRunRolledBack || !strings.HasPrefix(f.Run.Result, "Update failed, back on v0.2.90: knoll-relay-test.service did not answer") {
		t.Fatalf("run %+v", f.Run)
	}
	if f.RestartAt != nil {
		t.Error("the server was asked to restart")
	}
	states := stepStates(*f)
	if _, started := states[StepStartOld]; states[StepServices] != model.StepFailed || states[StepRestore] != model.StepDone || started {
		t.Fatalf("steps %v", states)
	}
	if !strings.HasSuffix(f.Run.Result, ". Knoll still runs v0.2.90") {
		t.Fatalf("result %q", f.Run.Result)
	}
	if _, ok := states[StepServicesOld]; !ok {
		t.Fatalf("no restart of the relay on the old version: %v", states)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.90" {
		t.Fatalf("installed %s", v)
	}
	if n := s.host.restarts["knoll-relay-test.service"]; n != 2 {
		t.Errorf("relay restarts %d, want 2", n)
	}
	if _, err := os.Stat(s.target + ".knoll-backup"); err == nil {
		t.Error("the copy is left")
	}
}

// A relay that systemd starts again and again on the new version fails the check at once, not after
// the health timeout: the relay is down for seconds, not minutes.
func TestSystemUpdaterFailsFastWhenTheRelayCrashes(t *testing.T) {
	s := newSystemSetup(t)
	unit := s.units[0].Name
	s.relay = func() (string, error) {
		v, err := versionOf(s.target)
		s.host.crashing[unit] = err != nil || v != "v0.2.90" // the new version stops right after each start
		if s.host.crashing[unit] {
			return "", errors.New("connection refused")
		}
		return v, nil
	}
	r := s.request(t)
	r.HealthTimeout = time.Minute
	s.host.nrestart[unit] = 40 // automatic restarts before the update: the count starts after the restart
	u := &Updater{Home: s.home, Req: r, Sys: s.sys(func(context.Context) (string, error) { return "v0.2.90", nil })}
	start := time.Now()
	if err := u.Run(context.Background()); err == nil {
		t.Fatal("no error")
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Fatalf("the check waited %s", d)
	}
	f, _ := ReadRun(s.home, r.ID)
	if f.Run.State != model.UpdateRunRolledBack || !strings.Contains(f.Run.Result, unit+" stops right after each start on v0.2.91 (systemd started it again 2 times)") {
		t.Fatalf("run %+v", f.Run)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.90" {
		t.Fatalf("installed %s", v)
	}
	if states := stepStates(*f); states[StepServicesOld] != model.StepDone {
		t.Fatalf("steps %v", states)
	}
}

// The new server does not answer: both the relay and the server go back to the old version.
func TestSystemUpdaterRollsBackWhenTheServerFails(t *testing.T) {
	s := newSystemSetup(t)
	r := s.request(t)
	u := &Updater{Home: s.home, Req: r, Sys: s.sys(func(context.Context) (string, error) { return "v0.2.90", nil })}
	if err := u.Run(context.Background()); err == nil {
		t.Fatal("no error")
	}
	f, _ := ReadRun(s.home, r.ID)
	if f.Run.State != model.UpdateRunRolledBack {
		t.Fatalf("run %+v", f.Run)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.90" {
		t.Fatalf("installed %s", v)
	}
	if n := s.host.restarts["knoll-relay-test.service"]; n != 2 {
		t.Errorf("relay restarts %d, want 2", n)
	}
	if !slices.Contains(s.host.ran(), "/fake/systemctl restart knoll-relay-test.service") {
		t.Errorf("root commands %v", s.host.ran())
	}
}

// A staged binary that changed after its check is not installed, and nothing is left next to the target.
func TestSystemUpdaterRefusesAChangedFile(t *testing.T) {
	s := newSystemSetup(t)
	r := s.request(t)
	os.WriteFile(r.Root.Staged, []byte("#!/bin/sh\necho evil\n"), 0o755)
	u := &Updater{Home: s.home, Req: r, Sys: s.sys(func(context.Context) (string, error) { return "v0.2.90", nil })}
	if err := u.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "changed after its check") {
		t.Fatalf("err %v", err)
	}
	f, _ := ReadRun(s.home, r.ID)
	if f.Run.State != model.UpdateRunFailed {
		t.Fatalf("run %+v", f.Run)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.90" {
		t.Fatalf("installed %s", v)
	}
	if _, err := os.Stat(s.target + ".knoll-backup"); err == nil {
		t.Error("the copy is left")
	}
}

// The manager of a system install: Status names the way and the services, a remote upgrade runs as one
// job with every step (download and check first), and without sudo the refusal names the command.
func TestManagerSystemUpgrade(t *testing.T) {
	s := newSystemSetup(t)
	q := jobs.New("n1")
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs, cfg.Restart, cfg.Run, cfg.Root = time.Hour, q, s.restart, s.host.run, noRoot(t)
	cfg.RootSystem = func() RootSystem { return RootSystem{Tools: s.host.tools()} }
	cfg.Units = func(context.Context, string, int) ([]SystemUnit, error) { return s.units, nil }
	cfg.StartUpdater = inProcess(s.home, func() UpdaterSys { return s.sys(s.health) })
	cfg.Version = "v0.2.90"
	m := New(cfg)
	defer m.Close()
	ctx := context.Background()
	st, _ := m.Check(ctx)
	if st.Method != model.UpdateMethodSystem || st.MethodLabel != "System" ||
		!strings.Contains(st.Detail, "replaces it with sudo and restarts knoll-relay-test.service") ||
		!slices.Equal(st.Restarts, []string{"knoll-relay-test.service"}) || !st.RestartsRelay || st.RelayHost {
		t.Fatalf("status %+v", st)
	}
	res, err := m.Upgrade(ctx, Request{By: ByNode})
	if err != nil || res.Job == nil {
		t.Fatalf("upgrade %+v %v", res, err)
	}
	waitFor(t, "the end of the job", func() bool { j, _ := q.Get(res.Job.ID); return j.State == model.JobDone })
	j, _ := q.Get(res.Job.ID)
	var ids []string
	for _, st := range j.Progress.Steps {
		ids = append(ids, st.ID)
	}
	if want := []string{StepFetch, StepStage, StepBackup, StepInstall, StepVerify, StepServices, StepStart}; !slices.Equal(ids, want) {
		t.Fatalf("job steps %v", ids)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.91" {
		t.Fatalf("installed %s", v)
	}
}

// A node that runs the newest version it knows still names the services that an upgrade restarts:
// the hub can know a newer release, and the confirm says that the relay restarts too.
func TestManagerSystemStatusWhenCurrent(t *testing.T) {
	s := newSystemSetup(t)
	cfg := s.config()
	cfg.FirstCheck, cfg.Run, cfg.Version, cfg.Root = time.Hour, s.host.run, "v0.2.91", noRoot(t)
	cfg.RootSystem = func() RootSystem { return RootSystem{Tools: s.host.tools()} }
	cfg.Units = func(context.Context, string, int) ([]SystemUnit, error) { return s.units, nil }
	m := New(cfg)
	defer m.Close()
	st, _ := m.Check(context.Background())
	if st.Latest != "0.2.91" || !slices.Equal(st.Restarts, []string{"knoll-relay-test.service"}) || !st.RestartsRelay {
		t.Fatalf("status %+v", st)
	}
}

func TestManagerSystemRefusal(t *testing.T) {
	s := newSystemSetup(t)
	step := s.rootStep(t, false)
	copyCmd := strings.Join(step.copyCmd(), " ")
	s.host.deny[copyCmd] = true // the sudo rule misses the copy
	cfg := s.config()
	cfg.FirstCheck, cfg.Run = time.Hour, s.host.run
	cfg.RootSystem = func() RootSystem { return RootSystem{Tools: s.host.tools()} }
	cfg.Units = func(context.Context, string, int) ([]SystemUnit, error) { return s.units, nil }
	cfg.Root = noRoot(t)
	m := New(cfg)
	defer m.Close()
	ctx := context.Background()
	st, _ := m.Check(ctx)
	want := "cannot write to " + filepath.Dir(s.target) + ", and its root access is not set up yet"
	if st.Method != model.UpdateMethodNone || st.Command != ManualCommand || !st.RootSetup || !strings.Contains(st.Detail, want) {
		t.Fatalf("status %+v", st)
	}
	_, err := m.Upgrade(ctx, Request{By: ByNode})
	var me *ManualError
	if !errors.As(err, &me) || me.Command != ManualCommand || !me.RootSetup || !strings.Contains(me.Msg, want) {
		t.Fatalf("upgrade: %v", err)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.90" {
		t.Fatalf("installed %s", v)
	}
}

// rootHelperFor serves the update operations of the root helper for the system install of s: the real
// checks of binary.*, and a service.restart that only records (no systemd in the test).
func (s *systemSetup) rootHelperFor(t *testing.T, ops *[]string) *roothelper.Client {
	return s.rootHelperWith(t, ops, &roothelper.Config{Service: "knoll-root.service", Exe: "/x/knoll-root", Binaries: []string{s.target}})
}

// rootHelperWith is rootHelperFor with the helper config cfg.
func (s *systemSetup) rootHelperWith(t *testing.T, ops *[]string, cfg *roothelper.Config) *roothelper.Client {
	h := roothelper.Handlers{}
	RootOps{Keys: []ed25519.PublicKey{s.repo.pub}, WorkDir: t.TempDir(), GOOS: s.plan.GOOS, GOARCH: s.plan.GOARCH}.Add(h)
	var mu sync.Mutex
	record := func(op string, next roothelper.Handler) roothelper.Handler {
		return func(ctx context.Context, c *roothelper.Call) (any, error) {
			mu.Lock()
			*ops = append(*ops, op)
			mu.Unlock()
			return next(ctx, c)
		}
	}
	for op, next := range h {
		h[op] = record(op, next)
	}
	h[roothelper.OpServiceRestart] = record(roothelper.OpServiceRestart, func(_ context.Context, c *roothelper.Call) (any, error) {
		var a roothelper.ServiceArgs
		c.Decode(&a)
		return nil, s.host.run(context.Background(), Command{Path: fakeSystemctl, Args: []string{"restart", a.Name}}, nil)
	})
	return serveRoot(t, cfg, h)
}

// helperRequest is request with the root step of the root helper: the signed CLI archive next to its SHA256SUMS.
func (s *systemSetup) helperRequest(t *testing.T) RunRequest {
	r := s.request(t)
	script := []byte("#!/bin/sh\n# knoll-release-version:v0.2.91;\necho 'knoll version v0.2.91'\n")
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "knoll_0.2.91/knoll", Mode: 0o755, Size: int64(len(script)), Typeflag: tar.TypeReg})
	tw.Write(script)
	tw.Close()
	gz.Close()
	archive := filepath.Join(s.home, "updates", "0.2.91", s.plan.Asset(Version{Minor: 2, Patch: 91}))
	os.WriteFile(archive, b.Bytes(), 0o600)
	sum := sha256.Sum256(b.Bytes())
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + filepath.Base(archive) + "\n")
	WriteSums(filepath.Dir(archive), &SignedSums{Sums: sums, Sig: []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(s.repo.priv, sums)))})
	r.Root.Way, r.Root.Archive = RootHelper, archive
	return r
}

// With the root helper a system install runs no sudo: the helper checks the signature itself, keeps the
// copy, restarts the relay and drops the copy.
func TestSystemUpdaterWithTheRootHelper(t *testing.T) {
	s := newSystemSetup(t)
	var ops []string
	c := s.rootHelperFor(t, &ops)
	r := s.helperRequest(t)
	health := func(context.Context) (string, error) {
		if f, err := ReadRun(s.home, r.ID); err == nil && f.RestartAt != nil {
			return versionOf(s.target)
		}
		return "v0.2.90", nil
	}
	sys := s.sys(health)
	sys.Root = &Root{Client: c}
	u := &Updater{Home: s.home, Req: r, Sys: sys}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f, _ := ReadRun(s.home, r.ID)
	if f.Run.State != model.UpdateRunSucceeded || f.Run.Progress.Steps[1].Label != "Install v0.2.91 as root (root helper)" {
		t.Fatalf("run %+v", f.Run)
	}
	want := []string{roothelper.OpBinaryBackup, roothelper.OpBinaryInstall, roothelper.OpServiceRestart, roothelper.OpBinaryDropBackup}
	if !slices.Equal(ops, want) || len(s.host.ran()) != 0 {
		t.Fatalf("helper ops %q, sudo commands %q", ops, s.host.ran())
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.91" {
		t.Fatalf("installed %s", v)
	}
}

// The new server does not answer: the helper puts the copy back and restarts the relay on the old version.
func TestSystemUpdaterRollsBackWithTheRootHelper(t *testing.T) {
	s := newSystemSetup(t)
	var ops []string
	c := s.rootHelperFor(t, &ops)
	sys := s.sys(func(context.Context) (string, error) { return "v0.2.90", nil })
	sys.Root = &Root{Client: c}
	u := &Updater{Home: s.home, Req: s.helperRequest(t), Sys: sys}
	if err := u.Run(context.Background()); err == nil {
		t.Fatal("no error")
	}
	if !slices.Contains(ops, roothelper.OpBinaryRestore) || len(s.host.ran()) != 0 {
		t.Fatalf("helper ops %q, sudo commands %q", ops, s.host.ran())
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.90" {
		t.Fatalf("installed %s", v)
	}
}

// A helper that may not replace the target (set up without it) is not the way of a system install: its
// setup adds the target first. A helper that may replace it is.
func TestHostRootSystemNeedsSetupForTheTarget(t *testing.T) {
	s := newSystemSetup(t)
	var ops []string
	cfg := &roothelper.Config{Service: "knoll-root.service", Exe: "/x/knoll-root"}
	r := &Root{Client: s.rootHelperWith(t, &ops, cfg), System: func(context.Context) roothelper.SetupSystem {
		return roothelper.SetupSystem{UID: os.Getuid(), Sudo: "/usr/bin/sudo", SudoNoPassword: true}
	}}
	if sys := HostRootSystem(r, s.target, false); sys.RootHelper || !sys.SetupSilent {
		t.Fatalf("helper without the target: %+v", sys)
	}
	ok := s.rootHelperFor(t, &ops)
	if sys := HostRootSystem(&Root{Client: ok, System: r.System}, s.target, false); !sys.RootHelper {
		t.Fatalf("helper with the target: %+v", sys)
	}
}

// A helper of Knoll 0.2.27 or older does not tell its binaries: when it refuses the target, the updater
// sets it up for the target once and goes on. The refusal shows that the helper refuses a path it does not name.
func TestSystemUpdaterSetsUpTheHelperForItsTarget(t *testing.T) {
	s := newSystemSetup(t)
	var ops []string
	cfg := &roothelper.Config{Service: "knoll-root.service", Exe: "/x/knoll-root"}
	c := s.rootHelperWith(t, &ops, cfg)
	r := s.helperRequest(t)
	health := func(context.Context) (string, error) {
		if f, err := ReadRun(s.home, r.ID); err == nil && f.RestartAt != nil {
			return versionOf(s.target)
		}
		return "v0.2.90", nil
	}
	var setups [][]string
	sys := s.sys(health)
	sys.Root = &Root{Client: c, Setup: func(_ context.Context, o roothelper.SetupOptions) (string, error) {
		setups = append(setups, o.Binaries)
		cfg.Binaries = append(cfg.Binaries, o.Binaries...)
		return roothelper.SetupSudo, nil
	}}
	u := &Updater{Home: s.home, Req: r, Sys: sys}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{roothelper.OpBinaryBackup, roothelper.OpBinaryBackup, roothelper.OpBinaryInstall, roothelper.OpServiceRestart, roothelper.OpBinaryDropBackup}
	if !slices.Equal(ops, want) || len(setups) != 1 || !slices.Equal(setups[0], []string{s.target}) {
		t.Fatalf("helper ops %q, setups %q", ops, setups)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.91" {
		t.Fatalf("installed %s", v)
	}
}

// A run file of Knoll 0.2.24 (pkexec) sets up the root helper with the same root: no second prompt.
func TestLegacySystemRunSetsUpTheRootHelper(t *testing.T) {
	s := newSystemSetup(t)
	r := s.request(t)
	r.Root.Way = RootPkexec
	var shells []string
	run := func(ctx context.Context, c Command, line func(string)) error {
		if c.Path != fakePkexec {
			return s.host.run(ctx, c, line)
		}
		script := c.Args[len(c.Args)-1]
		shells = append(shells, script)
		for _, l := range strings.Split(script, "\n")[1:] { // after "set -e"; the paths of the test need no quotes
			f := strings.Fields(l)
			if f[0] == s.target {
				continue // the knoll of the test is a script without root-helper
			}
			if err := s.host.run(ctx, Command{Path: f[0], Args: f[1:]}, line); err != nil {
				return err
			}
		}
		return nil
	}
	health := func(context.Context) (string, error) {
		if f, err := ReadRun(s.home, r.ID); err == nil && f.RestartAt != nil {
			return versionOf(s.target)
		}
		return "v0.2.90", nil
	}
	sys := s.sys(health)
	sys.Run = run
	u := &Updater{Home: s.home, Req: r, Sys: sys}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	setup := slices.IndexFunc(shells, func(sh string) bool { return strings.Contains(sh, s.target+" root-helper install --user ") })
	if setup < 0 || !strings.Contains(shells[setup], "--binary "+s.target+" --unit knoll-relay-test.service") {
		t.Fatalf("pkexec shells %q", shells)
	}
}

// Auto mode downloads a system install update when the root helper does the root steps (no prompt),
// and not when only a password prompt could get root.
func TestAutoModeSystemInstallWithTheRootHelper(t *testing.T) {
	for _, c := range []struct {
		name string
		sys  RootSystem
		want string // Ready: downloaded; Available: never downloads
	}{
		{"root helper", RootSystem{RootHelper: true}, model.UpdateReady},
		{"setup needs a prompt", RootSystem{SetupPrompt: true}, model.UpdateAvailable},
	} {
		s := newSystemSetup(t)
		s.host.deny[strings.Join(s.rootStep(t, false).backupCmd(), " ")] = true // no sudo rule
		SaveSettings(s.home, model.UpdateModeAuto, "", nil)
		cfg := s.config()
		cfg.Desktop, cfg.Run, cfg.Root = true, s.host.run, noRoot(t)
		sys := c.sys
		cfg.RootSystem = func() RootSystem { sys.Tools = s.host.tools(); return sys }
		cfg.Units = func(context.Context, string, int) ([]SystemUnit, error) { return s.units, nil }
		m := New(cfg)
		ctx, cancel := context.WithCancel(context.Background())
		go m.Run(ctx)
		if c.want == model.UpdateReady {
			waitFor(t, c.name, func() bool { return m.Status().State == model.UpdateReady })
		} else {
			waitFor(t, c.name, func() bool { return m.Status().State == model.UpdateAvailable })
			for end := time.Now().Add(100 * time.Millisecond); time.Now().Before(end); time.Sleep(time.Millisecond) {
				if st := m.Status().State; st == model.UpdateDownloading || st == model.UpdateReady {
					t.Fatalf("%s: auto mode downloads (%s)", c.name, st)
				}
			}
		}
		cancel()
		m.Close()
	}
}

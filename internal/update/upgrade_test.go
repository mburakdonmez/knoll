package update

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// A node and a relay host refuse the same installations with the same answer: the steps do not depend on the caller.
func TestUpgradeManualInstallations(t *testing.T) {
	s := newCLISetup(t)
	tests := []struct {
		name     string
		plan     Plan
		command  string
		needRoot bool
	}{
		{"deb without root access", Plan{Method: model.UpdateMethodDeb, Kind: KindDeb}, ManualCommand, true},
		{"container", Plan{Method: model.UpdateMethodImage, Kind: KindContainer}, ContainerCommand, false},
		{"read-only folder", Plan{Method: model.UpdateMethodNone, Kind: KindCLI, Detail: "Knoll cannot write"}, "", false},
	}
	for _, tt := range tests {
		var answers []model.ErrorDetail
		for _, by := range []Caller{ByNode, ByRelay} {
			cfg := s.config()
			cfg.Plan = tt.plan
			cfg.DebSystem = func() DebSystem { return DebSystem{} }
			cfg.Root = noRoot(t)
			cfg.RelayHost = func() bool { return by == ByRelay }
			m := New(cfg)
			_, err := m.Upgrade(context.Background(), Request{By: by})
			var me *ManualError
			if !errors.As(err, &me) || me.Command != tt.command || me.RootSetup != tt.needRoot || me.ErrorDetail().Detail != model.DetailManualUpdate || me.HTTPStatus() != 409 {
				t.Errorf("%s by %d: %v (%+v)", tt.name, by, err, me)
			} else {
				answers = append(answers, me.ErrorDetail())
			}
			m.Close()
		}
		if len(answers) == 2 && answers[0] != answers[1] {
			t.Errorf("%s: the node answers %+v, the relay host %+v", tt.name, answers[0], answers[1])
		}
	}
	if n := s.repo.requests.Load(); n != 0 {
		t.Errorf("manual installations made %d requests", n)
	}
}

// A node and a relay host without a GitHub token for a private release answer the same needs_token
// refusal. Once they have their own token (the update_token setting of that machine), the same call
// upgrades them as one app_update job.
func TestUpgradeNeedsTokenThenUpgrades(t *testing.T) {
	for _, by := range []Caller{ByNode, ByRelay} {
		s := newCLISetup(t)
		s.repo.token = "ghp_private"
		q := jobs.New("n1")
		cfg := s.config()
		cfg.FirstCheck, cfg.Jobs = time.Hour, q
		cfg.Plan.Method = model.UpdateMethodService
		cfg.RelayHost = func() bool { return by == ByRelay }
		cfg.Restart = s.restart
		m := New(cfg)
		_, err := m.Upgrade(context.Background(), Request{By: by, Version: Version{Minor: 2, Patch: 91}})
		var me *ManualError
		if !errors.As(err, &me) || !me.NeedsToken || me.Command != "" || !strings.Contains(me.Msg, "without a GitHub token") {
			t.Fatalf("caller %d without a token: %v (%+v)", by, err, me)
		}
		token := "ghp_private"
		if err := SaveSettings(s.home, "", "", &token); err != nil {
			t.Fatal(err)
		}
		res, err := m.Upgrade(context.Background(), Request{By: by})
		if err != nil || res.Job == nil || res.Status.Latest != "0.2.91" {
			t.Fatalf("caller %d with the token: %+v, %v", by, res, err)
		}
		waitFor(t, "the end of the job", func() bool {
			j, _ := q.Get(res.Job.ID)
			return j.State == model.JobDone
		})
		if v := s.installedVersion(t); v != "knoll version v0.2.91" {
			t.Fatalf("caller %d: installed %s", by, v)
		}
		m.Close()
		q.Close()
	}
}

// A remote upgrade is one job that downloads and installs; then a service
// restarts through the Restart callback.
func TestUpgradeJobInstallsAndRestartsService(t *testing.T) {
	for _, relay := range []bool{false, true} {
		s := newCLISetup(t)
		q := jobs.New("n1")
		cfg := s.config()
		cfg.FirstCheck, cfg.Jobs = time.Hour, q
		cfg.Plan.Method = model.UpdateMethodService
		cfg.RelayHost = func() bool { return relay }
		cfg.Restart = s.restart
		m := New(cfg)
		res, err := m.Upgrade(context.Background(), Request{By: caller(relay)})
		if err != nil || res.Job == nil || res.Job.Kind != model.JobAppUpdate || res.Job.Title != "Update Knoll to 0.2.91" || res.Status.Latest != "0.2.91" {
			t.Fatalf("relay=%v: upgrade %+v, %v", relay, res, err)
		}
		waitFor(t, "the end of the job", func() bool {
			j, _ := q.Get(res.Job.ID)
			return j.State == model.JobDone
		})
		if l := s.launched(); l == nil || l.Path != s.target {
			t.Fatalf("launch %+v", l)
		}
		if v := s.installedVersion(t); v != "knoll version v0.2.91" {
			t.Fatalf("installed %s", v)
		}
		if j, _ := q.Get(res.Job.ID); j.Progress == nil || j.Progress.Step != "Updated to v0.2.91" {
			t.Fatalf("job %+v", j)
		}
		if st := m.Status(); st.Run == nil || st.Run.State != model.UpdateRunSucceeded || st.Run.ID != res.Job.ID {
			t.Fatalf("after the restart: %+v", st)
		}
		m.Close()
		q.Close()
	}
}

func TestUpgradeServiceWithoutRestartNamesTheCommand(t *testing.T) {
	s := newCLISetup(t)
	cfg := s.config()
	cfg.FirstCheck = time.Hour
	cfg.Plan.Method, cfg.Plan.restart = model.UpdateMethodService, "systemctl --user restart knoll.service"
	m := New(cfg)
	defer m.Close()
	if _, err := m.Upgrade(context.Background(), Request{By: ByNode}); err != nil {
		t.Fatal(err)
	}
	// Ready comes after the download too; the install sets the Detail.
	waitFor(t, "the install", func() bool {
		st := m.Status()
		return st.State == model.UpdateReady && strings.HasPrefix(st.Detail, "Installed ")
	})
	// The manager writes the run file one more time after that: the home must not go before.
	waitFor(t, "the reported run", func() bool { rs := ListRuns(s.home); return len(rs) == 1 && rs[0].Reported })
	st := m.Status()
	if !st.Installed || st.Command != "systemctl --user restart knoll.service" || st.Detail != "Installed v0.2.91: restart the service to use it" {
		t.Fatalf("status %+v", st)
	}
	_, err := m.Upgrade(context.Background(), Request{By: ByNode})
	var me *ManualError
	if !errors.As(err, &me) || me.Command != st.Command {
		t.Fatalf("second upgrade: %v", err)
	}
}

// The hub knows v0.2.92 while the node's last check found v0.2.91: the node checks again and upgrades to v0.2.92.
func TestUpgradeToNewerThanTheLastCheck(t *testing.T) {
	s := newCLISetup(t)
	q := jobs.New("n1")
	defer q.Close()
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs = time.Hour, q
	m := New(cfg)
	defer m.Close()
	if st, _ := m.Check(context.Background()); st.Latest != "0.2.91" {
		t.Fatalf("first check %+v", st)
	}
	v0292 := Version{Minor: 2, Patch: 92}
	s.repo.add(&fakeRelease{tag: "v0.2.92", files: map[string][]byte{s.plan.Asset(v0292): cliArchive(t, "0.2.92")}})
	res, err := m.Upgrade(context.Background(), Request{By: ByNode, Version: v0292})
	if err != nil || res.Job == nil || res.Status.Latest != "0.2.92" {
		t.Fatalf("upgrade to v0.2.92: %+v %v", res, err)
	}
	// The job downloads, then installs: it writes into the home until it ends.
	waitFor(t, "the end of the job", func() bool {
		j, _ := q.Get(res.Job.ID)
		return j.State == model.JobDone || j.State == model.JobFailed
	})
	if j, _ := q.Get(res.Job.ID); j.State != model.JobDone {
		t.Fatalf("job %+v", j)
	}
	if v := s.installedVersion(t); v != "knoll version v0.2.92" {
		t.Fatalf("installed %s", v)
	}
}

func TestDetectContainer(t *testing.T) {
	p := Detect(Env{GOOS: "linux", GOARCH: "amd64", Exe: "/usr/local/bin/knoll", Container: true})
	if p.Method != model.UpdateMethodImage || p.Kind != KindContainer || p.Command("") != ContainerCommand {
		t.Fatalf("container plan %+v", p)
	}
	if p := Detect(Env{GOOS: "linux", GOARCH: "amd64", Exe: "/usr/local/bin/knoll", Container: true, Desktop: true}); p.Kind == KindContainer {
		t.Fatalf("desktop app in a container: %+v", p)
	}
}

func TestRestartsOnExit(t *testing.T) {
	for policy, want := range map[string]bool{"always\n": true, "on-failure": true, "no": false, "on-abnormal": false, "": false} {
		if got := restartsOnExit(policy); got != want {
			t.Errorf("restartsOnExit(%q) = %v", policy, got)
		}
	}
	if u, user := systemdUnit("0::/user.slice/user-1000.slice/user@1000.service/app.slice/knoll-test.service\n"); u != "knoll-test.service" || !user {
		t.Errorf("user unit = %q %v", u, user)
	}
}

// The relay host reports its machine and its system service; a node reports its machine only. The UI
// matches them to upgrade the relay through the node on the same machine.
func TestStatusMachineAndUnit(t *testing.T) {
	s := newCLISetup(t)
	cfg := s.config()
	cfg.Machine = func() string { return "m1" }
	cfg.Unit = func() string { return "knoll-relay.service" }
	node := New(cfg)
	defer node.Close()
	if st := node.Status(); st.Machine != "m1" || st.Unit != "" {
		t.Fatalf("node status machine %q unit %q", st.Machine, st.Unit)
	}
	cfg.RelayHost = func() bool { return true }
	relay := New(cfg)
	defer relay.Close()
	if st := relay.Status(); st.Machine != "m1" || st.Unit != "knoll-relay.service" {
		t.Fatalf("relay status machine %q unit %q", st.Machine, st.Unit)
	}
}

func TestMachineHash(t *testing.T) {
	raw := "4f1c2a9e0b7d4c3e8a6f5b2d1c0e9f8a"
	id := machineHash(raw + "\n")
	if len(id) != 32 || id != machineHash(raw) || strings.Contains(id, raw[:8]) {
		t.Fatalf("machineHash = %q", id)
	}
	if machineHash("5f1c2a9e0b7d4c3e8a6f5b2d1c0e9f8a") == id {
		t.Fatal("two machines have the same id")
	}
	if machineHash(" \n") != "" {
		t.Fatal("an empty machine id gives an id")
	}
}

func TestSystemUnit(t *testing.T) {
	for cgroup, want := range map[string]string{
		"0::/system.slice/knoll-relay.service\n":                                     "knoll-relay.service",
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/knoll.service\n": "",
		"0::/user.slice/user-1000.slice/session-3.scope\n":                           "",
		"": "",
	} {
		if got := systemUnit(cgroup); got != want {
			t.Errorf("systemUnit(%q) = %q, want %q", cgroup, got, want)
		}
	}
}

// caller is ByRelay for the relay operator, else ByNode.
func caller(relay bool) Caller {
	if relay {
		return ByRelay
	}
	return ByNode
}

// A Node API caller of a relay host gets 403 that names the relay operator role (the relay runs its operator's
// node upgrade itself, ByRelay), not a 409 that sends the user to another page.
func TestRelayHostNodeUpgradeNeedsTheOperator(t *testing.T) {
	s := newCLISetup(t)
	cfg := s.config()
	cfg.FirstCheck = time.Hour
	cfg.RelayHost = func() bool { return true }
	m := New(cfg)
	defer m.Close()
	_, err := m.Upgrade(context.Background(), Request{By: ByNode})
	var fe *ForbiddenError
	if !errors.As(err, &fe) || fe.HTTPStatus() != http.StatusForbidden || fe.ErrorCode() != model.ErrForbidden || !strings.Contains(fe.Msg, "relay operator role") {
		t.Fatalf("node upgrade of a relay host: %v", err)
	}
}

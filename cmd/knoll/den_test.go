package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

func tempDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

type result struct {
	stdout, stderr string
	code           int
	err            error
}

// run executes a fresh den command tree against hub.
func run(t *testing.T, hub *apiclienttest.Hub, stdin string, args ...string) result {
	t.Helper()
	return runIn(t, context.Background(), hub, strings.NewReader(stdin), args...)
}

// runIn is run with a context and any input.
func runIn(t *testing.T, ctx context.Context, hub *apiclienttest.Hub, stdin io.Reader, args ...string) result {
	t.Helper()
	t.Setenv("KNOLL_HOME", tempDir(t))
	t.Setenv("KNOLL_TOKEN", "")
	cli = clientFlags{}
	var res result
	exit = func(code int) { res.code = code }
	t.Cleanup(func() { exit = os.Exit })

	root := &cobra.Command{Use: "knoll", SilenceUsage: true, SilenceErrors: true}
	b := &cobra.Command{Use: "den"}
	addClientFlags(b, true)
	b.AddCommand(denLsCmd(), denCreateCmd(), denCloneCmd(), denRmCmd(), denStartCmd(), denStopCmd(), denRestartCmd(), denSetCmd(), denExecCmd(), denCpCmd(),
		denScreenshotCmd(), denInputCmd(), denRecordCmd(), denLogsCmd(), denSecretCmd())
	root.AddCommand(b)
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	for _, sub := range b.Commands() {
		withRuntimeHint(sub)
	}
	root.SetErr(&errOut)
	root.SetIn(stdin)
	root.SetArgs(append([]string{"den", "--url", hub.URL(), "--token", hub.Token}, args...))
	res.err = root.ExecuteContext(ctx)
	res.stdout, res.stderr = out.String(), errOut.String()
	return res
}

func newHub(t *testing.T) *apiclienttest.Hub {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	hub.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Kind: model.KindShell, State: model.StateRunning})
	hub.AddDen("n1", model.Den{ID: "bbbbbbbbbbbb", Name: "desk", Kind: model.KindDesktop, State: model.StateRunning})
	return hub
}

func TestExecExitCodePassthrough(t *testing.T) {
	hub := newHub(t)
	hub.SetExec(func(req model.ExecRequest) model.ExecResult {
		if req.Shell == "slow" {
			return model.ExecResult{ExitCode: -1, TimedOut: true, DurationMS: 1000}
		}
		return model.ExecResult{ExitCode: 42, Stdout: "out:" + strings.Join(req.Cmd, ",") + req.Stdin, Stderr: "boom"}
	})

	r := run(t, hub, "", "exec", "dev", "--", "ls", "-la", "/tmp")
	if r.err != nil || r.code != 42 || r.stdout != "out:ls,-la,/tmp" || r.stderr != "boom" {
		t.Fatalf("got %+v", r)
	}

	r = run(t, hub, "piped", "exec", "-i", "aaaaaaaaaaaa", "--", "cat")
	if r.code != 42 || r.stdout != "out:catpiped" {
		t.Fatalf("stdin: got %+v", r)
	}

	r = run(t, hub, "", "exec", "dev", "--sh", "slow")
	if r.err != nil || r.code != 124 || !strings.Contains(r.stderr, "timed out") {
		t.Fatalf("timeout must exit 124: %+v", r)
	}

	hub.SetExec(func(model.ExecRequest) model.ExecResult { return model.ExecResult{Stdout: "ok\n"} })
	r = run(t, hub, "", "exec", "dev", "--sh", "true", "-e", "A=1", "-w", "/tmp", "--timeout", "7")
	if r.err != nil || r.code != 0 || r.stdout != "ok\n" {
		t.Fatalf("success: %+v", r)
	}
	last := hub.Execs()[len(hub.Execs())-1]
	if last.Shell != "true" || last.Env["A"] != "1" || last.Workdir != "/tmp" || last.TimeoutSec != 7 {
		t.Fatalf("request %+v", last)
	}

	if r = run(t, hub, "", "exec", "dev"); r.err == nil {
		t.Fatal("exec without command or --sh must fail")
	}
	if r = run(t, hub, "", "exec", "dev", "--sh", "x", "--", "ls"); r.err == nil {
		t.Fatal("exec with both command and --sh must fail")
	}
	if r = run(t, hub, "", "exec", "ghost", "--", "ls"); r.err == nil || !strings.Contains(r.err.Error(), `"ghost" not found`) {
		t.Fatalf("unknown den: %+v", r)
	}
}

func TestParseMemoryMB(t *testing.T) {
	good := map[string]int{"": 0, "512": 512, "512m": 512, "2g": 2048, "2GiB": 2048, "1.5g": 1536, "2048k": 2}
	for in, want := range good {
		if got, err := parseMemoryMB(in); err != nil || got != want {
			t.Errorf("parseMemoryMB(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"lots", "-1", "100k", "2x"} {
		if _, err := parseMemoryMB(in); err == nil {
			t.Errorf("parseMemoryMB(%q) must fail", in)
		}
	}
}

func TestCreateWaitsAndScreenshot(t *testing.T) {
	hub := newHub(t)
	r := run(t, hub, "", "--json", "create", "--kind", "shell", "--name", "fresh", "--memory", "1g", "--cpus", "1.5")
	if r.err != nil || !strings.Contains(r.stdout, `"state": "running"`) || !strings.Contains(r.stdout, `"memory_mb": 1024`) {
		t.Fatalf("create: %+v", r)
	}
	hub.SetMaxDens(3)
	if r = run(t, hub, "", "create", "--kind", "shell"); r.err == nil || !strings.Contains(r.err.Error(), "quota_exceeded") {
		t.Fatalf("quota: %+v", r)
	}
	if r = run(t, hub, "", "create", "--kind", "vm"); r.err == nil {
		t.Fatal("bad kind must fail")
	}

	out := filepath.Join(tempDir(t), "shot.png")
	if r = run(t, hub, "", "screenshot", "desk", "-o", out); r.err != nil || !strings.Contains(r.stdout, "64x40") {
		t.Fatalf("screenshot: %+v", r)
	}
	if data, err := os.ReadFile(out); err != nil || !bytes.HasPrefix(data, []byte("\x89PNG")) {
		t.Fatalf("screenshot file: %v", err)
	}
	if r = run(t, hub, "", "screenshot", "dev", "-o", out); r.err == nil || !strings.Contains(r.err.Error(), "no display") {
		t.Fatalf("shell screenshot: %+v", r)
	}
}

func TestScreenshotReportsLocalSave(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	hub.AddDen("n1", model.Den{ID: "bbbbbbbbbbbb", Name: "desk", Kind: model.KindDesktop, State: model.StateRunning})
	out := filepath.Join(tempDir(t), "shot.png")
	if r := run(t, hub, "", "screenshot", "desk", "-o", out); r.err != nil {
		t.Fatalf("screenshot: %+v", r)
	}
	ev := hub.ActivityEvents("bbbbbbbbbbbb")
	if len(ev) != 1 || ev[0].Action != "screenshot.local" || ev[0].Target != out || ev[0].Details["bytes"] == nil {
		t.Fatalf("screenshot report %+v", ev)
	}
}

func TestCreatePrintsResources(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true, DefaultEngine: model.EngineDocker,
		Engines: []model.NodeEngine{{ID: model.EngineDocker, Default: true, Ready: true,
			DefaultResources: &model.DefaultResources{
				Desktop: model.Resources{CPUs: 2, MemoryMB: 4096},
				Shell:   model.Resources{CPUs: 1, MemoryMB: 2048},
			}}}})
	r := run(t, hub, "", "create", "--kind", "desktop", "--name", "desk")
	if r.err != nil || !strings.Contains(r.stdout, "is running: 2 CPUs, 4 GB memory.") {
		t.Fatalf("desktop defaults: %+v", r)
	}
	r = run(t, hub, "", "create", "--kind", "shell", "--name", "box", "--cpus", "1.5", "--memory", "1536m")
	if r.err != nil || !strings.Contains(r.stdout, "is running: 1.5 CPUs, 1.5 GB memory.") {
		t.Fatalf("explicit: %+v", r)
	}
	r = run(t, hub, "", "create", "--kind", "shell", "--name", "tiny", "--memory", "512")
	if r.err != nil || !strings.Contains(r.stdout, "is running: 1 CPU, 512 MB memory.") {
		t.Fatalf("plain number is MB: %+v", r)
	}
	if got := formatResources(model.Resources{}); got != "no CPU limit, no memory limit" {
		t.Fatalf("old den: %q", got)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestSendEOFWaitsForQuietOutput(t *testing.T) {
	// The clock of the bubble moves only when each goroutine waits, so a slow computer makes no pause in the output.
	synctest.Test(t, func(t *testing.T) {
		out := &activityWriter{w: io.Discard}
		out.touch()
		var sent syncBuffer
		session, end := context.WithCancel(t.Context())
		defer end()
		finished := make(chan struct{})
		go func() {
			sendEOFWhenIdle(&sent, out, session.Done())
			close(finished)
		}()
		// after checks what the shell got when d is over, and one moment before that.
		after := func(d time.Duration, before, then, when string) {
			t.Helper()
			time.Sleep(d - time.Nanosecond)
			synctest.Wait()
			if got := sent.String(); got != before {
				t.Fatalf("before %s: got %q, want %q", when, got, before)
			}
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			if got := sent.String(); got != then {
				t.Fatalf("after %s: got %q, want %q", when, got, then)
			}
		}

		for range 20 {
			_, _ = out.Write([]byte("x"))
			after(50*time.Millisecond, "", "", "the next output")
		}
		_, _ = out.Write([]byte("x"))
		after(500*time.Millisecond, "", "\x04", "500 ms without output")
		after(2*time.Second, "\x04", "\x04\x04", "2 s without an answer")
		end()
		synctest.Wait()
		select {
		case <-finished:
		default:
			t.Fatal("sendEOFWhenIdle must stop when the session ends")
		}
	})
}

func TestNoRuntimeHint(t *testing.T) {
	hub := newHub(t)
	hub.SetNoRuntime(true)
	r := run(t, hub, "", "exec", "--node", "laptop", "dev", "--", "true")
	if r.err == nil || !strings.Contains(r.err.Error(), apiclienttest.NoRuntimeMessage) || !strings.Contains(r.err.Error(), "knoll node prepare --runtime builtin --node laptop") {
		t.Fatalf("got %+v", r)
	}
}

func runRuntime(t *testing.T, hub *apiclienttest.Hub, args ...string) result {
	t.Helper()
	return runRuntimeTo(t, context.Background(), hub, strings.NewReader(""), &bytes.Buffer{}, args...)
}

// textWriter keeps what a command writes.
type textWriter interface {
	io.Writer
	String() string
}

// runRuntimeTo is runRuntime with a context, any input and a writer for stderr.
func runRuntimeTo(t *testing.T, ctx context.Context, hub *apiclienttest.Hub, stdin io.Reader, errOut textWriter, args ...string) result {
	t.Helper()
	t.Setenv("KNOLL_HOME", tempDir(t))
	cli = clientFlags{}
	root := &cobra.Command{Use: "knoll", SilenceUsage: true, SilenceErrors: true}
	rt := &cobra.Command{Use: "runtime"}
	addClientFlags(rt, true)
	for _, a := range []string{model.EngineActionSetDefault, model.EngineActionInstall, model.EngineActionStart, model.EngineActionRemove, model.EngineActionRefresh, model.EngineActionCancel} {
		rt.AddCommand(runtimeActionCmd(a, a, true, true))
	}
	rt.AddCommand(runtimeLsCmd(), runtimeGVisorCmd(), runtimeIsolationCmd())
	root.AddCommand(rt)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(errOut)
	root.SetIn(stdin)
	root.SetArgs(append([]string{"runtime", "--url", hub.URL(), "--token", hub.Token}, args...))
	err := root.ExecuteContext(ctx)
	return result{stdout: out.String(), stderr: errOut.String(), err: err}
}

func TestRuntimeCommands(t *testing.T) {
	hub := newHub(t)
	hub.SetEngines("n1", []model.Engine{
		{ID: model.EngineDocker, Name: "Docker", Status: model.EngineNotFound, Detail: "No Docker engine found", Actions: []string{model.EngineActionRefresh},
			Help: []model.HelpItem{
				{Kind: model.HelpLink, Label: "OrbStack", URL: "https://orbstack.dev/download"},
				{Kind: model.HelpAction, Label: "Use Built-in", Engine: model.EngineBuiltin, Action: model.EngineActionSetDefault},
			}},
		{ID: model.EngineBuiltin, Name: "Built-in (gVisor)", Status: model.EngineNotInstalled, Actions: []string{model.EngineActionSetDefault, model.EngineActionRemove},
			Dens: model.DenCounts{Running: 1, Total: 3}},
	})

	r := runRuntime(t, hub, "ls")
	if r.err != nil || !strings.Contains(r.stdout, "not_installed") || !strings.Contains(r.stdout, "- OrbStack: https://orbstack.dev/download") ||
		!strings.Contains(r.stdout, "- Use Built-in: knoll runtime default builtin") || !strings.Contains(r.stdout, "DEFAULT") ||
		!strings.Contains(r.stdout, "1/3") || !strings.Contains(r.stdout, "default,remove") {
		t.Fatalf("ls: %+v", r)
	}
	r = runRuntime(t, hub, "default", "builtin", "--cpus", "2", "--memory", "2g", "--disk", "20")
	if r.err != nil || !strings.Contains(r.stdout, "Runtime builtin on node laptop: running, default") {
		t.Fatalf("default: %+v", r)
	}
	if !strings.Contains(r.stderr, "builtin: starting") {
		t.Fatalf("progress must show on stderr: %q", r.stderr)
	}
	reqs := hub.EngineActions()
	if len(reqs) != 1 || reqs[0].Action != model.EngineActionSetDefault || reqs[0].Resources == nil || *reqs[0].Resources != (model.EngineResources{CPUs: 2, MemoryMB: 2048, DiskGB: 20}) {
		t.Fatalf("request %+v", reqs)
	}
	if r = runRuntime(t, hub, "default", "docker", "--cpus", "2"); r.err == nil {
		t.Fatal("resources on docker must fail before any request")
	}
	if r = runRuntime(t, hub, "start", "builtin"); r.err == nil || !strings.Contains(r.err.Error(), "conflict") {
		t.Fatalf("action not allowed: %+v", r)
	}
	if r = runRuntime(t, hub, "remove", "builtin"); r.err == nil || !strings.Contains(r.err.Error(), "--yes") {
		t.Fatalf("remove without a terminal needs --yes: %+v", r)
	}
	if r = runRuntime(t, hub, "remove", "builtin", "--yes"); r.err != nil || !strings.Contains(r.stdout, "not_installed") {
		t.Fatalf("remove: %+v", r)
	}
	if r = runRuntime(t, hub, "refresh", "--endpoint", "unix:///tmp/d.sock"); r.err != nil || hub.EngineActions()[len(hub.EngineActions())-1].Endpoint != "unix:///tmp/d.sock" {
		t.Fatalf("refresh defaults to docker: %+v", r)
	}
	if r = runRuntime(t, hub, "default", "qemu"); r.err == nil {
		t.Fatal("unknown runtime must fail")
	}
}

func TestRuntimeLsShowsOtherEngines(t *testing.T) {
	hub := newHub(t)
	hub.SetEngines("n1", []model.Engine{{ID: model.EngineDocker, Name: "Docker", Status: model.EngineRunning, Endpoint: "unix:///var/run/docker.sock",
		OtherEngines: []model.OtherEngine{{Dens: 2, Endpoint: "unix:///run/first/docker.sock"}, {Dens: 1}}}})
	r := runRuntime(t, hub, "ls")
	for _, want := range []string{"2 dens in another engine than the one in use. Its last endpoint was unix:///run/first/docker.sock",
		"knoll runtime refresh docker --endpoint unix:///run/first/docker.sock", "1 den in another engine than the one in use. Its endpoint is not known",
		"knoll den rm --forget <den>..."} {
		if r.err != nil || !strings.Contains(r.stdout, want) {
			t.Fatalf("ls has no %q: %+v", want, r)
		}
	}
}

// The command that a user copies acts on the node that it is about, and has nothing that a shell runs.
func TestRuntimeLsCommandForAnotherEngine(t *testing.T) {
	hub := newHub(t)
	hub.AddNode(model.NodeSummary{ID: "n2", Name: "linux-box", Online: true})
	ls := func(o model.OtherEngine) string {
		t.Helper()
		hub.SetEngines("n2", []model.Engine{{ID: model.EngineDocker, Name: "Docker", Status: model.EngineRunning, Endpoint: "unix:///var/run/docker.sock",
			OtherEngines: []model.OtherEngine{o}}})
		r := runRuntime(t, hub, "ls", "--node", "linux-box")
		if r.err != nil {
			t.Fatal(r.err)
		}
		return r.stdout
	}
	if out := ls(model.OtherEngine{Dens: 1, Endpoint: "tcp://x:2375"}); !strings.Contains(out, "knoll runtime refresh docker --endpoint tcp://x:2375 --node n2\n") {
		t.Errorf("command: %s", out)
	}
	// On Windows this endpoint has no safe form, so there is no command.
	if out := ls(model.OtherEngine{Dens: 1, Endpoint: "tcp://x;echo$IFS$(id)"}); strings.Contains(out, "knoll runtime refresh") &&
		!strings.Contains(out, "knoll runtime refresh docker --endpoint 'tcp://x;echo$IFS$(id)' --node n2\n") {
		t.Errorf("command: %s", out)
	}
	for _, bad := range []string{"tcp://x\n\x1b[2Jrm", "tcp://x';id'"} {
		if out := ls(model.OtherEngine{Dens: 1, Endpoint: bad}); strings.Contains(out, "to use that engine") || strings.Contains(out, "\x1b") {
			t.Errorf("endpoint %q: %q", bad, out)
		}
	}
	if out := ls(model.OtherEngine{Dens: 2}); !strings.Contains(out, "2 dens in another engine than the one in use. Ask the operator of the node to select that engine") ||
		strings.Contains(out, "to use that engine") {
		t.Errorf("without an endpoint: %s", out)
	}
}

func TestRuntimeCtrlCCancels(t *testing.T) {
	hub := newHub(t)
	hub.SetEngines("n1", []model.Engine{
		{ID: model.EngineBuiltin, Name: "Built-in (gVisor)", Status: model.EngineNotInstalled, Actions: []string{model.EngineActionInstall, model.EngineActionCancel}},
	})
	hub.KeepEnginesBusy()
	oldAsk := askCancel
	t.Cleanup(func() { askCancel = oldAsk })
	install := func() result {
		interrupt := signalsAt(t, at{"builtin: installing", os.Interrupt})
		return runRuntimeTo(t, context.Background(), hub, strings.NewReader(""), interrupt, "install", "builtin", "--wait-timeout", "10s")
	}
	var asked string
	askCancel = func(_ context.Context, _ *cobra.Command, q string) (bool, error) { asked = q; return true, nil }

	r := install()
	if r.err != nil || !strings.Contains(asked, "Cancel the install of runtime builtin") || !strings.Contains(r.stderr, "Canceled.") ||
		!strings.Contains(r.stdout, "not_installed") {
		t.Fatalf("Ctrl-C: asked %q, %+v", asked, r)
	}
	reqs := hub.EngineActions()
	if len(reqs) != 2 || reqs[1].Action != model.EngineActionCancel {
		t.Fatalf("requests %+v", reqs)
	}

	// Answer no: the install goes on in the background.
	askCancel = func(context.Context, *cobra.Command, string) (bool, error) { return false, nil }
	r = install()
	if r.err != nil || !strings.Contains(r.stderr, "still installing in the background") {
		t.Fatalf("Ctrl-C, no cancel: %+v", r)
	}
	if r = runRuntime(t, hub, "cancel"); r.err != nil || !strings.Contains(r.stdout, "Runtime builtin on node laptop: not_installed") {
		t.Fatalf("cancel defaults to builtin: %+v", r)
	}
}

func multiNodeHub(t *testing.T) *apiclienttest.Hub {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Ref: "n1", Name: "laptop", Local: true, Online: true, Via: "local"})
	hub.AddNode(model.NodeSummary{ID: "g1", Ref: "p@relay:t1:g1", Name: "gpu", Online: true, Via: "relay", Profile: "p@relay",
		TeamID: "t1", TeamName: "Acme", Allowed: []string{"view", "create"}})
	hub.AddNode(model.NodeSummary{ID: "c2", Ref: "p@relay:t2:c2", Name: "ci", Online: true, Via: "relay", Profile: "p@relay",
		TeamID: "t2", TeamName: "Beta", Allowed: []string{"view"}})
	hub.AddNode(model.NodeSummary{ID: "o3", Ref: "p@relay:t2:o3", Name: "old", Online: false, Via: "relay", TeamID: "t2", TeamName: "Beta"})
	hub.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Kind: model.KindShell, State: model.StateRunning, Engine: "docker"})
	hub.AddDen("g1", model.Den{ID: "bbbbbbbbbbbb", Name: "dev", Kind: model.KindDesktop, State: model.StateRunning, Engine: "builtin"})
	hub.AddDen("c2", model.Den{ID: "cccccccccccc", Name: "runner", Kind: model.KindShell, State: model.StateStopped, Engine: "docker"})
	return hub
}

func TestLsAcrossNodesAndAmbiguousNames(t *testing.T) {
	hub := multiNodeHub(t)
	r := run(t, hub, "", "ls")
	for _, re := range []string{
		`aaaaaaaaaaaa\s+dev\s+laptop\s+local\s+running\s+shell\s+docker`,
		`bbbbbbbbbbbb\s+dev\s+gpu\s+Acme\s+running\s+desktop\s+builtin`,
		`cccccccccccc\s+runner\s+ci\s+Beta\s+stopped\s+shell\s+docker`,
	} {
		if r.err != nil || !regexp.MustCompile(re).MatchString(r.stdout) {
			t.Fatalf("ls want %s: %+v", re, r)
		}
	}
	if !strings.Contains(r.stderr, "node old (p@relay:t2:o3): node is offline") {
		t.Fatalf("ls errors: %q", r.stderr)
	}
	if r = run(t, hub, "", "ls", "--node", "gpu"); r.err != nil || strings.Contains(r.stdout, "laptop") || !strings.Contains(r.stdout, "bbbbbbbbbbbb") {
		t.Fatalf("ls --node: %+v", r)
	}
	r = run(t, hub, "", "rm", "dev")
	if r.err == nil || !strings.Contains(r.stderr, `several nodes have a den "dev"`) || !strings.Contains(r.stderr, `"dev" (aaaaaaaaaaaa) on node n1 ("laptop"), "dev" (bbbbbbbbbbbb) on node p@relay:t1:g1 ("gpu")`) {
		t.Fatalf("ambiguous rm: %+v", r)
	}
	if r = run(t, hub, "", "rm", "cccccccccccc"); r.err != nil || r.stderr != "" {
		t.Fatalf("id on a team node: %+v", r)
	}
	if r = run(t, hub, "", "rm", "dev", "--node", "p@relay:t1:g1"); r.err != nil {
		t.Fatalf("rm with --node: %+v", r)
	}
}

func TestCreateNeedsNodeWhenSeveralCan(t *testing.T) {
	hub := multiNodeHub(t)
	r := run(t, hub, "", "create", "--kind", "shell")
	if r.err == nil || !strings.Contains(r.err.Error(), `several nodes can create dens, choose one with --node: n1 ("laptop"), p@relay:t1:g1 ("gpu")`) {
		t.Fatalf("create without --node: %+v", r)
	}
	if r = run(t, hub, "", "create", "--kind", "shell", "--node", "gpu", "--name", "on-gpu"); r.err != nil || !strings.Contains(r.stdout, "on node gpu") {
		t.Fatalf("create --node: %+v", r)
	}

	onTerminal(t)
	r = run(t, hub, "2\n", "create", "--kind", "shell", "--name", "picked")
	if r.err != nil || !strings.Contains(r.stderr, `1) "laptop"  this machine`) || !strings.Contains(r.stderr, `2) "gpu"  team "Acme" (p@relay)`) ||
		!strings.Contains(r.stdout, "Den picked") || !strings.Contains(r.stdout, "on node gpu") {
		t.Fatalf("picker: %+v", r)
	}
	if r = run(t, hub, "9\n", "create", "--kind", "shell"); r.err == nil || !strings.Contains(r.err.Error(), "not a node number") {
		t.Fatalf("bad pick: %+v", r)
	}
}

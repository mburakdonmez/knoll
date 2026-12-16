package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// serveRootOps runs h as a root helper for this user on a new socket.
func serveRootOps(t *testing.T, h roothelper.Handlers) *roothelper.Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wrh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	cfg := &roothelper.Config{Socket: filepath.Join(dir, "s"), Service: "knoll-root.service", Exe: "/x/knoll-root", Users: []roothelper.User{{UID: os.Getuid()}}}
	l, err := roothelper.Listen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { (&roothelper.Server{Config: cfg, Handlers: h}).Serve(ctx, l); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return &roothelper.Client{Path: cfg.Socket}
}

// fakeRun records the root commands of RootOps.
type fakeRun struct {
	mu   sync.Mutex
	cmds []string
}

func (f *fakeRun) run(_ context.Context, stdin []byte, _ func(string), name string, args ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := name + " " + strings.Join(args, " ")
	if stdin != nil {
		c += " <<" + strings.SplitN(string(stdin), "\n", 3)[1]
	}
	f.cmds = append(f.cmds, c)
	return nil
}

func (f *fakeRun) ran() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.cmds)
}

func rootOpsHandlers(o RootOps) roothelper.Handlers {
	h := roothelper.Handlers{}
	o.Add(h)
	return h
}

// The Docker Engine operations accept only the daemon config and the unit of a running dockerd.
func TestRootOpsDockerEngine(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	proc := filepath.Join(tmp, "proc")
	cfg := filepath.Join(tmp, "etc", "daemon.json")
	os.MkdirAll(filepath.Dir(cfg), 0o755)
	os.WriteFile(cfg, []byte(`{"bridge":"dgv0"}`), 0o644)
	fakeProc(t, proc, "876", []string{"/opt/docker-gvisor/bin/dockerd", "--config-file", cfg}, "0::/system.slice/docker-gvisor.service\n")
	fakeProc(t, proc, "877", []string{"dockerd", "--config-file", filepath.Join(tmp, "user.json")}, "0::/user.slice/user-1000.slice/user@1000.service/app.slice/docker.service\n")
	fr := &fakeRun{}
	gdir := filepath.Join(tmp, "gvisor")
	c := serveRootOps(t, rootOpsHandlers(RootOps{Proc: proc, GVisorDir: gdir, Run: fr.run}))

	var res roothelper.DockerConfigResult
	if err := c.Call(ctx, roothelper.OpDockerConfigRead, roothelper.DockerConfigArgs{Path: cfg}, &res, nil); err != nil || !res.Exists || string(res.Data) != `{"bridge":"dgv0"}` {
		t.Fatalf("read %+v %v", res, err)
	}
	next := `{"bridge":"dgv0","runtimes":{"runsc":{"path":"` + gdir + `/20261019.0/runsc"}}}`
	if err := c.Call(ctx, roothelper.OpDockerConfigSet, roothelper.DockerConfigArgs{Path: cfg, Data: []byte(next), Backup: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(cfg); string(b) != next {
		t.Fatalf("config %s", b)
	}
	if b, _ := os.ReadFile(cfg + ".bak-knoll"); string(b) != `{"bridge":"dgv0"}` {
		t.Fatalf("backup %s", b)
	}
	for name, a := range map[string]roothelper.DockerConfigArgs{
		"another file":          {Path: "/etc/shadow", Data: []byte("{}")},
		"a user dockerd":        {Path: filepath.Join(tmp, "user.json"), Data: []byte("{}")},
		"a runtime of the user": {Path: cfg, Data: []byte(`{"bridge":"dgv0","runtimes":{"runsc":{"path":"/tmp/x"}}}`)},
	} {
		if err := c.Call(ctx, roothelper.OpDockerConfigSet, a, nil, nil); !roothelper.IsCode(err, roothelper.CodeRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := c.Call(ctx, roothelper.OpDockerRestart, roothelper.DockerRestartArgs{Unit: "sshd.service"}, nil, nil); !roothelper.IsCode(err, roothelper.CodeRefused) {
		t.Fatalf("restart of another unit: %v", err)
	}
	if err := c.Call(ctx, roothelper.OpDockerRestart, roothelper.DockerRestartArgs{Unit: "docker-gvisor.service"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := fr.ran(); !slices.Equal(got, []string{"systemctl --no-ask-password restart docker-gvisor.service"}) {
		t.Fatalf("commands %q", got)
	}

	// gVisor: only the pinned release file, checked against its built-in checksum.
	art, _ := gvisorArtifact("x86_64")
	fake := filepath.Join(t.TempDir(), art.Name)
	os.WriteFile(fake, []byte("not gVisor"), 0o644)
	if err := c.Call(ctx, roothelper.OpGVisorInstall, roothelper.GVisorArgs{Tarball: fake, Release: "20261019.0"}, nil, nil); !roothelper.IsCode(err, roothelper.CodeSignature) {
		t.Fatalf("a changed release file: %v", err)
	}
	if err := c.Call(ctx, roothelper.OpGVisorInstall, roothelper.GVisorArgs{Tarball: gvisorTarball(t), Release: "20261019.0"}, nil, nil); !roothelper.IsCode(err, roothelper.CodeRefused) {
		t.Fatalf("another file: %v", err)
	}
	if err := c.Call(ctx, roothelper.OpGVisorInstall, roothelper.GVisorArgs{Tarball: fake, Release: "../../etc"}, nil, nil); !roothelper.IsCode(err, roothelper.CodeRefused) {
		t.Fatalf("a bad release: %v", err)
	}
	for _, d := range []string{"20250101.0", "20261019.0"} {
		os.MkdirAll(filepath.Join(gdir, d), 0o755)
	}
	if err := c.Call(ctx, roothelper.OpGVisorPrune, roothelper.GVisorArgs{Keep: "20261019.0"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(gdir); len(ents) != 1 || ents[0].Name() != "20261019.0" {
		t.Fatalf("after prune %v", ents)
	}
}

// The built-in engine operations: a valid name of an engine that Knoll set up, fixed verbs, and a
// daemon.json that only gets the runsc arguments of this Knoll.
func TestRootOpsBuiltinEngine(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	units := filepath.Join(tmp, "units")
	os.MkdirAll(units, 0o755)
	daemon := filepath.Join(tmp, "daemon.json")
	os.WriteFile(daemon, []byte(`{"runtimes":{"runsc":{"path":"/opt/knoll-engine/bin/runsc","runtimeArgs":["--old"]}}}`), 0o644)
	fr := &fakeRun{}
	c := serveRootOps(t, rootOpsHandlers(RootOps{UnitDir: units, Run: fr.run, DaemonJSON: func(string) string { return daemon }}))
	if err := c.Call(ctx, roothelper.OpEngineSystemctl, roothelper.EngineArgs{Name: "knoll-engine", Verb: "start"}, nil, nil); !roothelper.IsCode(err, roothelper.CodeRefused) {
		t.Fatalf("an engine that is not set up: %v", err)
	}
	os.WriteFile(filepath.Join(units, "knoll-engine.service"), nil, 0o644)
	if err := c.Call(ctx, roothelper.OpEngineSystemctl, roothelper.EngineArgs{Name: "knoll-engine", Verb: "start"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(ctx, roothelper.OpEngineReload, roothelper.EngineArgs{Name: "knoll-engine"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for name, a := range map[string]roothelper.EngineArgs{
		"another verb":  {Name: "knoll-engine", Verb: "mask"},
		"another unit":  {Name: "ssh", Verb: "stop"},
		"a path":        {Name: "knoll-engine/../../ssh", Verb: "stop"},
		"an empty name": {Verb: "stop"},
	} {
		if err := c.Call(ctx, roothelper.OpEngineSystemctl, a, nil, nil); !roothelper.IsCode(err, roothelper.CodeRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	want := []string{"systemctl --no-ask-password start knoll-engine.service", "systemctl --no-ask-password kill -s HUP --kill-whom=main knoll-engine.service"}
	if got := fr.ran(); !slices.Equal(got, want) {
		t.Fatalf("commands %q", got)
	}
	cur, _ := os.ReadFile(daemon)
	fixed, _, _ := fixDaemonJSON(cur)
	if err := c.Call(ctx, roothelper.OpEngineConfig, roothelper.EngineArgs{Name: "knoll-engine", Config: []byte(`{"hosts":["tcp://0.0.0.0:2375"]}`)}, nil, nil); !roothelper.IsCode(err, roothelper.CodeRefused) {
		t.Fatalf("another daemon.json: %v", err)
	}
	if err := c.Call(ctx, roothelper.OpEngineConfig, roothelper.EngineArgs{Name: "knoll-engine", Config: fixed}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(daemon); string(b) != string(fixed) {
		t.Fatalf("daemon.json %s", b)
	}
	bad := map[string]roothelper.EngineArgs{
		"a bad subnet":         {Name: "knoll-engine", Group: "knoll", Bridge: "knoll0", Subnet: "0.0.0.0/0"},
		"a bad bridge":         {Name: "knoll-engine", Group: "knoll", Bridge: "x;reboot", Subnet: "10.213.0.0/16"},
		"files of another app": {Name: "knoll-engine", Group: "knoll", Bridge: "knoll0", Subnet: "10.213.0.0/16", Docker: "/etc/passwd", GVisor: "/etc/passwd"},
	}
	for name, a := range bad {
		if err := c.Call(ctx, roothelper.OpEngineSetup, a, nil, nil); !roothelper.IsCode(err, roothelper.CodeRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The gVisor swap of the built-in engine: only valid releases, only the pinned one, only its checked archive.
	for name, a := range map[string]roothelper.EngineArgs{
		"a bad release":        {Name: "knoll-engine", From: "20261019.0", To: "../../etc"},
		"another release":      {Name: "knoll-engine", From: "20261019.0", To: "20200101.0", GVisor: "/x/gvisor.tar.bz2"},
		"files of another app": {Name: "knoll-engine", From: "20261019.0", To: gvisorRelease, GVisor: "/etc/passwd"},
	} {
		if err := c.Call(ctx, roothelper.OpEngineGVisorSwap, a, nil, nil); !roothelper.IsCode(err, roothelper.CodeRefused) {
			t.Errorf("swap, %s: %v", name, err)
		}
	}
	if err := c.Call(ctx, roothelper.OpEngineGVisorPrune, roothelper.EngineArgs{Name: "knoll-engine", To: "x;rm -rf /"}, nil, nil); !roothelper.IsCode(err, roothelper.CodeRefused) {
		t.Fatalf("prune of a bad release: %v", err)
	}
	if err := c.Call(ctx, roothelper.OpEngineGVisorRollback, roothelper.EngineArgs{Name: "knoll-engine", From: "20261019.0", To: gvisorRelease}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := fr.ran(); got[len(got)-1] != "/bin/sh -s <<umask 022" {
		t.Fatalf("rollback %q", got[len(got)-1])
	}
	if err := c.Call(ctx, roothelper.OpEngineRemove, roothelper.EngineArgs{Name: "knoll-engine", Group: "knoll"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := fr.ran(); !strings.HasPrefix(got[len(got)-1], "/bin/sh -s <<# Removes knoll-engine") {
		t.Fatalf("remove %q", got[len(got)-1])
	}
}

// recordHelper is a root helper that only records the operations of the engine.
func recordHelper(t *testing.T, ops *[]string, mu *sync.Mutex) *roothelper.Client {
	h := roothelper.Handlers{}
	RootOps{}.Add(h)
	for op := range h {
		h[op] = func(_ context.Context, c *roothelper.Call) (any, error) {
			mu.Lock()
			*ops = append(*ops, op+" "+string(c.Args))
			mu.Unlock()
			if op == roothelper.OpGVisorInstall {
				return roothelper.GVisorResult{Runsc: "/usr/local/lib/knoll/gvisor/r/runsc"}, nil
			}
			return nil, nil
		}
	}
	return serveRootOps(t, h)
}

// Each root step of the built-in engine and of the gVisor driver of Docker Engine goes to the root helper.
func TestEngineCallSitesUseTheRootHelper(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root runs the operations in its own process")
	}
	var ops []string
	var mu sync.Mutex
	c := recordHelper(t, &ops, &mu)
	oldClient, oldSetup := rootClient, rootSetup
	t.Cleanup(func() { rootClient, rootSetup = oldClient, oldSetup })
	rootClient = func() *roothelper.Client { return c }
	rootSetup = func(context.Context, roothelper.SetupOptions) (string, error) {
		t.Error("a setup with a helper that answers")
		return "", nil
	}
	ctx := context.Background()
	p := &linuxPlatform{dir: t.TempDir(), cfg: linuxConfig{Name: "knoll-engine-roottest", Group: "knoll"}}
	if err := p.writeConfig(ctx, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := p.reload(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.systemctl(ctx, "start"); err != nil { // no polkit rule for this unit: the helper starts it
		t.Fatal(err)
	}
	p.gvisorSwap(ctx, "20261019.0", gvisorRelease, "/t/gvisor.tar.bz2")
	p.gvisorRollback(ctx, "20261019.0", gvisorRelease)
	p.gvisorPrune(ctx, gvisorRelease)
	g := helperGVisorRoot{}
	g.ReadConfig(ctx, "/etc/docker/daemon.json")
	g.WriteConfig(ctx, "/etc/docker/daemon.json", nil, true)
	if r, err := g.InstallRunsc(ctx, "/t/gvisor.tar.bz2", "r"); err != nil || r != "/usr/local/lib/knoll/gvisor/r/runsc" {
		t.Fatalf("install %s %v", r, err)
	}
	g.PruneRunsc(ctx, "r")
	g.RestartUnit(ctx, "docker.service")
	want := []string{
		roothelper.OpEngineConfig + ` {"name":"knoll-engine-roottest","config":"e30="}`,
		roothelper.OpEngineReload + ` {"name":"knoll-engine-roottest"}`,
		roothelper.OpEngineSystemctl + ` {"name":"knoll-engine-roottest","verb":"start"}`,
		roothelper.OpEngineGVisorSwap + ` {"name":"knoll-engine-roottest","gvisor":"/t/gvisor.tar.bz2","from":"20261019.0","to":"` + gvisorRelease + `"}`,
		roothelper.OpEngineGVisorRollback + ` {"name":"knoll-engine-roottest","from":"20261019.0","to":"` + gvisorRelease + `"}`,
		roothelper.OpEngineGVisorPrune + ` {"name":"knoll-engine-roottest","to":"` + gvisorRelease + `"}`,
		roothelper.OpDockerConfigRead + ` {"path":"/etc/docker/daemon.json"}`,
		roothelper.OpDockerConfigSet + ` {"path":"/etc/docker/daemon.json","remove":true,"backup":true}`,
		roothelper.OpGVisorInstall + ` {"tarball":"/t/gvisor.tar.bz2","release":"r"}`,
		roothelper.OpGVisorPrune + ` {"keep":"r"}`,
		roothelper.OpDockerRestart + ` {"unit":"docker.service"}`,
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(ops, want) {
		t.Fatalf("ops\n%s", strings.Join(ops, "\n"))
	}
}

// Without the helper, the first root step sets it up once, then runs through it.
func TestEngineRootCallSetsUpTheHelper(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root runs the operations in its own process")
	}
	var ops []string
	var mu sync.Mutex
	missing := &roothelper.Client{Path: filepath.Join(t.TempDir(), "none")}
	current := missing
	oldClient, oldSetup := rootClient, rootSetup
	t.Cleanup(func() { rootClient, rootSetup = oldClient, oldSetup })
	rootClient = func() *roothelper.Client { return current }
	setups := 0
	rootSetup = func(_ context.Context, o roothelper.SetupOptions) (string, error) {
		setups++
		*o.Client = *recordHelper(t, &ops, &mu)
		return roothelper.SetupPkexec, nil
	}
	if err := rootCall(context.Background(), roothelper.OpEngineReload, roothelper.EngineArgs{Name: "knoll-engine"}, nil); err != nil || setups != 1 || len(ops) != 1 {
		t.Fatalf("err %v, setups %d, ops %q", err, setups, ops)
	}
	rootSetup = func(context.Context, roothelper.SetupOptions) (string, error) {
		return "", errors.New("the password dialog was closed")
	}
	current = &roothelper.Client{Path: filepath.Join(t.TempDir(), "none")}
	var he *helpError
	if err := rootCall(context.Background(), roothelper.OpEngineReload, roothelper.EngineArgs{Name: "knoll-engine"}, nil); !errors.As(err, &he) || !strings.Contains(he.msg, "dialog was closed") {
		t.Fatalf("a canceled setup: %v", err)
	}
}

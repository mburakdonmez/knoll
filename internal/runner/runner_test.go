package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

func tempHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func newTestRunner(t *testing.T, home string, f *fakeBackend, cfg Config) *Runner {
	t.Helper()
	return newEngineTestRunner(t, home, fakeDeps(f, nil, nil), cfg)
}

// newEngineTestRunner starts a runner without the metrics loop: metrics
// tests run the cycles themselves (r.collect).
func newEngineTestRunner(t *testing.T, home string, d deps, cfg Config) *Runner {
	t.Helper()
	cfg.Home, cfg.MetricsOff = home, true
	r, err := newRunner(context.Background(), cfg, d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

// within returns the next value of c. It fails the test after 10 s, so that a fault does not stop the tests until the
// limit of the package.
func within[T any](t *testing.T, what string, c <-chan T) (v T) {
	t.Helper()
	select {
	case v = <-c:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s does not come", what)
	}
	return v
}

// seedImages marks the knoll images of every kind as ready on f.
func seedImages(f *fakeBackend) *fakeBackend {
	for _, k := range images.Kinds() {
		f.images[images.Tag(k)] = true
	}
	return f
}

func waitState(t *testing.T, r *Runner, id string, want model.DenState) model.Den {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, err := r.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if b.State == want {
			return b
		}
		if time.Now().After(deadline) {
			t.Fatalf("den %s: state %s (error %q), want %s", id, b.State, b.Error, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestValidName(t *testing.T) {
	for _, n := range []string{"a", "abc-123", "-x-", strings.Repeat("a", 40), "0"} {
		if !model.ValidDenName(n) {
			t.Errorf("%q should be valid", n)
		}
	}
	for _, n := range []string{"", strings.Repeat("a", 41), "Abc", "a_b", "a b", "a.b", "ü"} {
		if model.ValidDenName(n) {
			t.Errorf("%q should be invalid", n)
		}
	}
	for range 500 {
		if n := generateName(); !model.ValidDenName(n) {
			t.Fatalf("generated name %q is invalid", n)
		}
	}
	if hostname("--") != "den" || hostname("-a-b-") != "a-b" {
		t.Fatal("hostname must trim hyphens")
	}
	if id := newID(); !model.ValidDenID(id) {
		t.Fatalf("generated id %q is invalid", id)
	}
	if p := newVNCPassword(); len(p) != 8 {
		t.Fatalf("VNC password %q must be 8 characters", p)
	}
}

func TestSelectIsolation(t *testing.T) {
	both := backend.EngineInfo{Runtimes: []string{"io.containerd.runc.v2", "runc", "runsc"}}
	runcOnly := backend.EngineInfo{Runtimes: []string{"io.containerd.runc.v2", "nvidia", "runc"}}
	tests := []struct {
		req, def string
		info     backend.EngineInfo
		want     string
		wantErr  bool
	}{
		{"", "", both, "runsc", false},
		{"auto", "", both, "runsc", false},
		{"", "auto", runcOnly, "runc", false},
		{"", "runc", both, "runc", false},
		{"runsc", "runc", both, "runsc", false},
		{"runc", "", runcOnly, "runc", false},
		{"runsc", "", runcOnly, "", true},
		{"", "runsc", runcOnly, "", true},
		{"nvidia", "", runcOnly, "", true},
		{"kata", "", both, "", true},
		{"", "", backend.EngineInfo{Runtimes: []string{"crun"}}, "", true},
	}
	for _, tt := range tests {
		got, err := selectIsolation(tt.req, tt.def, tt.info)
		if tt.wantErr {
			if Code(err) != model.ErrBadRequest {
				t.Errorf("select(%q,%q,%v): want bad_request, got %v", tt.req, tt.def, tt.info.Runtimes, err)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("select(%q,%q,%v) = %q, %v; want %q", tt.req, tt.def, tt.info.Runtimes, got, err, tt.want)
		}
	}
}

func TestCode(t *testing.T) {
	tests := []struct {
		err  error
		want string
	}{
		{badRequest("x"), model.ErrBadRequest},
		{fmt.Errorf("wrapped: %w", conflict("x")), model.ErrConflict},
		{fmt.Errorf("x: %w", store.ErrNotFound), model.ErrNotFound},
		{fmt.Errorf("x: %w", store.ErrNameTaken), model.ErrConflict},
		{fmt.Errorf("x: %w", backend.ErrUnavailable), model.ErrUnavailable},
		{fmt.Errorf("x: %w", backend.ErrNotRunning), model.ErrConflict},
		{fmt.Errorf("x: %w", backend.ErrNotFound), model.ErrNotFound},
		{fmt.Errorf("x: %w", backend.ErrIsDirectory), model.ErrBadRequest},
		{context.DeadlineExceeded, model.ErrUnavailable},
		{errors.New("boom"), model.ErrInternal},
	}
	for _, tt := range tests {
		if got := Code(tt.err); got != tt.want {
			t.Errorf("Code(%v) = %s, want %s", tt.err, got, tt.want)
		}
	}
}

func TestHints(t *testing.T) {
	runc := backend.EngineInfo{OS: "linux", Runtimes: []string{"runc"}}
	if h := hints(runc); len(h) != 1 || !strings.Contains(h[0], "Built-in runtime") {
		t.Errorf("runc hint: %q", h)
	}
	gvisor := backend.EngineInfo{OS: "linux", Runtimes: []string{"runc", "runsc"}}
	if h := hints(gvisor); len(h) != 0 {
		t.Errorf("no hint expected with runsc: %q", h)
	}
	if h := hints(backend.EngineInfo{OS: "windows", Runtimes: []string{"runsc"}}); len(h) == 0 || !strings.Contains(h[0], "Linux containers") {
		t.Errorf("windows containers hint: %q", h)
	}
	for _, h := range append(hints(runc), hints(backend.EngineInfo{OS: "windows"})...) {
		if strings.Contains(h, "runtimeArgs") || strings.Contains(h, "daemon.json") {
			t.Errorf("a hint asks to edit engine config: %q", h)
		}
	}
}

func rec(id string, state model.DenState, msg string) store.Record {
	return store.Record{Den: model.Den{ID: id, Name: "n" + id, State: state, Error: msg}, ContainerID: "c" + id}
}

func cont(den string, running bool) backend.Container {
	return backend.Container{ID: "c" + den, Running: running, Labels: map[string]string{backend.LabelDen: den}}
}

func TestSyncPlan(t *testing.T) {
	recs := []store.Record{
		rec("a", model.StateRunning, ""),             // container stopped -> stopped
		rec("b", model.StateStopped, ""),             // container running -> running
		rec("c", model.StateRunning, ""),             // container gone -> error
		rec("d", model.StateCreating, ""),            // creating: untouched outside startup
		rec("e", model.StateError, "probe"),          // error with running container stays error
		rec("f", model.StateRunning, ""),             // busy: untouched
		rec("g", model.StateRunning, ""),             // consistent
		rec("h", model.StateError, msgContainerGone), // already marked
	}
	conts := []backend.Container{cont("a", false), cont("b", true), cont("d", true), cont("e", true), cont("g", true), cont("x", true)}
	busy := map[string]bool{"f": true}

	updates, adopt := syncPlan(recs, conts, busy, false)
	got := map[string]store.Record{}
	for _, u := range updates {
		got[u.ID] = u
	}
	want := map[string]model.DenState{"a": model.StateStopped, "b": model.StateRunning, "c": model.StateError}
	if len(got) != len(want) {
		t.Fatalf("updates %v, want ids %v", got, want)
	}
	for id, st := range want {
		if got[id].State != st {
			t.Errorf("%s: state %s, want %s", id, got[id].State, st)
		}
	}
	if got["c"].Error != msgContainerGone {
		t.Errorf("c: error %q", got["c"].Error)
	}
	if len(adopt) != 0 {
		t.Errorf("no adoption outside startup, got %v", adopt)
	}

	updates, adopt = syncPlan(recs, conts, busy, true)
	got = map[string]store.Record{}
	for _, u := range updates {
		got[u.ID] = u
	}
	if got["d"].State != model.StateRunning {
		t.Errorf("startup: creating den with running container should be running, got %+v", got["d"])
	}
	if len(adopt) != 1 || adopt[0].Labels[backend.LabelDen] != "x" {
		t.Errorf("startup: want adoption of x, got %v", adopt)
	}

	updates, _ = syncPlan([]store.Record{rec("i", model.StateCreating, "")}, nil, nil, true)
	if len(updates) != 1 || updates[0].State != model.StateError || updates[0].Error != msgInterrupted {
		t.Errorf("startup: interrupted creation should be error, got %+v", updates)
	}

	// A record without a container id learns it from the labels.
	r := rec("j", model.StateRunning, "")
	r.ContainerID = ""
	updates, _ = syncPlan([]store.Record{r}, []backend.Container{cont("j", true)}, nil, false)
	if len(updates) != 1 || updates[0].ContainerID != "cj" {
		t.Errorf("container id should be filled, got %+v", updates)
	}
}

func TestNodeIDIsStable(t *testing.T) {
	home := tempHome(t)
	f := newFake()
	r1 := newTestRunner(t, home, f, Config{})
	id := r1.NodeID()
	if len(id) != 16 {
		t.Fatalf("node id %q", id)
	}
	r1.Close()
	data, err := os.ReadFile(filepath.Join(home, "node-id"))
	if err != nil || strings.TrimSpace(string(data)) != id {
		t.Fatalf("node-id file %q, %v", data, err)
	}
	r2 := newTestRunner(t, home, f, Config{})
	if r2.NodeID() != id {
		t.Fatalf("node id changed: %s -> %s", id, r2.NodeID())
	}
	r3 := newTestRunner(t, tempHome(t), f, Config{NodeID: "fixed"})
	if r3.NodeID() != "fixed" {
		t.Fatalf("Config.NodeID ignored: %s", r3.NodeID())
	}
}

func TestCreateShellLifecycle(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()

	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Labels: map[string]string{"team": "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if b.State != model.StateCreating || !model.ValidDenID(b.ID) || !model.ValidDenName(b.Name) || b.Isolation != "runsc" || b.Engine != model.EngineDocker || b.VNCPassword != "" {
		t.Fatalf("unexpected den %+v", b)
	}
	if b.Image != images.Tag("shell") {
		t.Fatalf("image %s", b.Image)
	}
	waitState(t, r, b.ID, model.StateRunning)
	conts, _ := f.List(ctx, map[string]string{backend.LabelDen: b.ID})
	if len(conts) != 1 {
		t.Fatalf("containers %v", conts)
	}
	l := conts[0].Labels
	if l[backend.LabelManaged] != "true" || l[backend.LabelNode] != r.NodeID() || l[backend.LabelKind] != "shell" || l["team"] != "a" {
		t.Fatalf("labels %v", l)
	}

	b2, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "second", Isolation: "runc"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b2.ID, model.StateRunning)
	if f.builds != 0 {
		t.Fatalf("builds = %d: a create must never build", f.builds)
	}

	st, err := r.Stop(ctx, b.ID)
	if err != nil || st.State != model.StateStopped {
		t.Fatalf("stop: %+v %v", st, err)
	}
	if _, err := r.Exec(ctx, b.ID, model.ExecRequest{Shell: "true"}); Code(err) != model.ErrConflict {
		t.Fatalf("exec on stopped den: want conflict, got %v", err)
	}
	st, err = r.Start(ctx, b.ID)
	if err != nil || st.State != model.StateRunning {
		t.Fatalf("start: %+v %v", st, err)
	}
	if _, err := r.Screenshot(ctx, b.ID); Code(err) != model.ErrConflict {
		t.Fatalf("screenshot of shell: want conflict, got %v", err)
	}
	if _, err := r.Input(ctx, b.ID, model.InputRequest{Action: "click"}); Code(err) != model.ErrConflict {
		t.Fatalf("input to shell: want conflict, got %v", err)
	}

	info, err := r.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	def := info.Engine(model.EngineDocker)
	if info.Dens.Total != 2 || info.Dens.Running != 2 || info.DefaultEngine != model.EngineDocker || def == nil || !def.Default ||
		len(def.Isolations) != 2 || len(def.Kinds) != 2 || def.Dens.Running != 2 || !info.Ready || len(info.Images) != 2 {
		t.Fatalf("info %+v", info)
	}

	if err := r.Delete(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Get(ctx, b.ID); Code(err) != model.ErrNotFound {
		t.Fatalf("get after delete: %v", err)
	}
	if err := r.Delete(ctx, b.ID); Code(err) != model.ErrNotFound {
		t.Fatalf("second delete: %v", err)
	}
	if f.count() != 1 {
		t.Fatalf("containers left: %d, want 1", f.count())
	}
	if len(f.volumes) != 1 {
		t.Fatalf("the home volume of the deleted den must be gone, the other must stay: %v", f.volumes)
	}
	for name, l := range f.volumes {
		if name != "knoll-"+b2.ID+"-home" || l[backend.LabelDen] != b2.ID || l[backend.LabelNode] != r.NodeID() {
			t.Fatalf("volume %s labels %v", name, l)
		}
	}
}

func TestCreateDesktop(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{DefaultRuntime: "runc"})
	b, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindDesktop, Display: &model.Display{Width: 1920, Height: 1080}})
	if err != nil {
		t.Fatal(err)
	}
	if b.Isolation != "runc" || len(b.VNCPassword) != 8 || b.Display == nil || b.Display.Width != 1920 {
		t.Fatalf("den %+v", b)
	}
	waitState(t, r, b.ID, model.StateRunning)
	conts, _ := f.List(context.Background(), map[string]string{backend.LabelDen: b.ID})
	c := f.conts[conts[0].ID]
	if c.spec.Env[envVNCPassword] != b.VNCPassword || c.spec.Env[envDisplay] != "1920x1080" ||
		c.spec.ShmSizeBytes != 1<<30 || len(c.spec.LoopbackPorts) != 1 || c.spec.LoopbackPorts[0] != 5900 {
		t.Fatalf("spec %+v", c.spec)
	}
	if _, err := r.Input(context.Background(), b.ID, model.InputRequest{Action: "click", X: 1920, Y: 5}); Code(err) != model.ErrBadRequest {
		t.Fatalf("click outside the display: want bad_request, got %v", err)
	}
}

func TestCreateCustomShellImage(t *testing.T) {
	f := newFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	b, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindShell, Image: "python:3.12"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	conts, _ := f.List(context.Background(), map[string]string{backend.LabelDen: b.ID})
	spec := f.conts[conts[0].ID].spec
	if !spec.Init || len(spec.Entrypoint) == 0 || f.builds != 0 {
		t.Fatalf("custom image should idle under an init without builds: %+v builds=%d", spec, f.builds)
	}

	bad, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindShell, Image: "example.com/missing:1"})
	if err != nil {
		t.Fatal(err)
	}
	got := waitState(t, r, bad.ID, model.StateError)
	if !strings.Contains(got.Error, "pull access denied") {
		t.Fatalf("error %q", got.Error)
	}
}

func TestCreateValidation(t *testing.T) {
	f := seedImages(newFake())
	f.info.Runtimes = []string{"runc"}
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	if _, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "taken"}); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		req  model.CreateDenRequest
		code string
	}{
		{"bad kind", model.CreateDenRequest{Kind: "vm"}, model.ErrBadRequest},
		{"bad name", model.CreateDenRequest{Kind: model.KindShell, Name: "Bad_Name"}, model.ErrBadRequest},
		{"long name", model.CreateDenRequest{Kind: model.KindShell, Name: strings.Repeat("a", 41)}, model.ErrBadRequest},
		{"taken name", model.CreateDenRequest{Kind: model.KindShell, Name: "taken"}, model.ErrConflict},
		{"runsc missing", model.CreateDenRequest{Kind: model.KindShell, Isolation: "runsc"}, model.ErrBadRequest},
		{"unknown engine", model.CreateDenRequest{Kind: model.KindShell, Engine: "vm"}, model.ErrNotFound},
		{"engine not ready", model.CreateDenRequest{Kind: model.KindShell, Engine: model.EngineBuiltin}, model.ErrConflict},
		{"too many cpus", model.CreateDenRequest{Kind: model.KindShell, Resources: model.Resources{CPUs: 5}}, model.ErrBadRequest},
		{"negative memory", model.CreateDenRequest{Kind: model.KindShell, Resources: model.Resources{MemoryMB: -1}}, model.ErrBadRequest},
		{"tiny memory", model.CreateDenRequest{Kind: model.KindShell, Resources: model.Resources{MemoryMB: 10}}, model.ErrBadRequest},
		{"too much memory", model.CreateDenRequest{Kind: model.KindShell, Resources: model.Resources{MemoryMB: 9000}}, model.ErrBadRequest},
		{"reserved env", model.CreateDenRequest{Kind: model.KindShell, Env: map[string]string{"KNOLL_VNC_PASSWORD": "x"}}, model.ErrBadRequest},
		{"bad env key", model.CreateDenRequest{Kind: model.KindShell, Env: map[string]string{"A=B": "x"}}, model.ErrBadRequest},
		{"reserved label", model.CreateDenRequest{Kind: model.KindShell, Labels: map[string]string{"knoll.node": "x"}}, model.ErrBadRequest},
		{"small display", model.CreateDenRequest{Kind: model.KindDesktop, Display: &model.Display{Width: 100, Height: 100}}, model.ErrBadRequest},
		{"bad image", model.CreateDenRequest{Kind: model.KindShell, Image: "a b"}, model.ErrBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := r.Create(ctx, tt.req)
			if Code(err) != tt.code {
				t.Fatalf("want %s, got %v", tt.code, err)
			}
		})
	}
	ok, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Resources: model.Resources{CPUs: 1.5, MemoryMB: 512}})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, ok.ID, model.StateRunning)
	conts, _ := f.List(ctx, map[string]string{backend.LabelDen: ok.ID})
	spec := f.conts[conts[0].ID].spec
	if spec.CPUs != 1.5 || spec.MemoryBytes != 512<<20 {
		t.Fatalf("resources not applied: %+v", spec)
	}
}

func TestCreateDefaultResources(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	info, err := r.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e := info.Engine(model.EngineDocker)
	if e.Capacity == nil || e.Capacity.CPUs != 4 || e.Capacity.MemoryMB != 8192 || e.Capacity.DiskFreeMB <= 0 {
		t.Fatalf("capacity %+v", e.Capacity)
	}
	want := model.DefaultResources{Desktop: model.Resources{CPUs: 2, MemoryMB: 4096}, Shell: model.Resources{CPUs: 1, MemoryMB: 2048}}
	if e.DefaultResources == nil || *e.DefaultResources != want {
		t.Fatalf("default resources %+v", e.DefaultResources)
	}
	for kind, res := range map[model.DenKind]model.Resources{model.KindDesktop: want.Desktop, model.KindShell: want.Shell} {
		b, err := r.Create(ctx, model.CreateDenRequest{Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		if b.Resources != res {
			t.Fatalf("%s resources %+v, want %+v", kind, b.Resources, res)
		}
	}
	// One field set: the other one takes the default.
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Resources: model.Resources{CPUs: 3}})
	if err != nil || b.Resources != (model.Resources{CPUs: 3, MemoryMB: 2048}) {
		t.Fatalf("partial: %+v %v", b.Resources, err)
	}
}

func TestDefaultResourcesCappedAtCapacity(t *testing.T) {
	f := seedImages(newFake())
	f.info.NCPU, f.info.MemoryBytes = 1, 3<<30
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	info, err := r.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := model.DefaultResources{Desktop: model.Resources{CPUs: 1, MemoryMB: 3072}, Shell: model.Resources{CPUs: 1, MemoryMB: 2048}}
	if e := info.Engine(model.EngineDocker); e.DefaultResources == nil || *e.DefaultResources != want {
		t.Fatalf("default resources %+v", e.DefaultResources)
	}
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindDesktop})
	if err != nil || b.Resources != want.Desktop {
		t.Fatalf("desktop: %+v %v", b.Resources, err)
	}
	for _, res := range []model.Resources{{CPUs: 2}, {MemoryMB: 4096}} {
		if _, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Resources: res}); Code(err) != model.ErrBadRequest {
			t.Fatalf("%+v over capacity: want bad_request, got %v", res, err)
		}
	}
}

func TestDeleteCancelsCreation(t *testing.T) {
	f := seedImages(newFake())
	f.startBlock = make(chan struct{})
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	// Wait until the container exists and Start blocks.
	deadline := time.Now().Add(5 * time.Second)
	for f.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("container never created")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := r.Stop(ctx, b.ID); Code(err) != model.ErrConflict {
		t.Fatalf("stop while creating: want conflict, got %v", err)
	}
	if err := r.Delete(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if f.count() != 0 {
		t.Fatalf("containers left after delete: %d", f.count())
	}
	if _, err := r.Get(ctx, b.ID); Code(err) != model.ErrNotFound {
		t.Fatalf("get after delete: %v", err)
	}
}

func TestReconcileOnStartup(t *testing.T) {
	home := tempHome(t)
	f := seedImages(newFake())
	r1 := newTestRunner(t, home, f, Config{})
	ctx := context.Background()
	keep, _ := r1.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "keep"})
	gone, _ := r1.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "gone"})
	waitState(t, r1, keep.ID, model.StateRunning)
	waitState(t, r1, gone.ID, model.StateRunning)
	node := r1.NodeID()
	r1.Close()

	// While knoll is down: one container is removed, one stops, a container
	// of this node appears, and another node's container appears.
	for id, c := range f.conts {
		switch c.Labels[backend.LabelDen] {
		case gone.ID:
			delete(f.conts, id)
		case keep.ID:
			c.Running = false
		}
	}
	f.addContainer(backend.Container{ID: "adopt1", Running: true, Image: images.Tag("desktop"), Runtime: "runc",
		Env: map[string]string{envVNCPassword: "secret12", envDisplay: "1024x768"},
		Labels: map[string]string{backend.LabelManaged: "true", backend.LabelNode: node, backend.LabelDen: "0123456789ab",
			backend.LabelKind: "desktop", backend.LabelName: "found", "team": "b"}})
	f.addContainer(backend.Container{ID: "other", Running: true,
		Labels: map[string]string{backend.LabelManaged: "true", backend.LabelNode: "someone-else", backend.LabelDen: "ba9876543210", backend.LabelKind: "shell"}})
	f.addContainer(backend.Container{ID: "broken", Running: true,
		Labels: map[string]string{backend.LabelManaged: "true", backend.LabelNode: node, backend.LabelDen: "nothex", backend.LabelKind: "shell"}})

	r2 := newTestRunner(t, home, f, Config{})
	list, err := r2.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]model.Den{}
	for _, b := range list {
		byName[b.Name] = b
	}
	if len(list) != 3 {
		t.Fatalf("want keep, gone, found; got %+v", list)
	}
	if byName["keep"].State != model.StateStopped {
		t.Errorf("keep: %s", byName["keep"].State)
	}
	if byName["gone"].State != model.StateError || byName["gone"].Error != msgContainerGone {
		t.Errorf("gone: %s %q", byName["gone"].State, byName["gone"].Error)
	}
	found := byName["found"]
	if found.ID != "0123456789ab" || found.State != model.StateRunning || found.Kind != model.KindDesktop ||
		found.VNCPassword != "secret12" || found.Display == nil || found.Display.Width != 1024 || found.Labels["team"] != "b" {
		t.Errorf("adopted den %+v", found)
	}
	if err := r2.Delete(ctx, gone.ID); err != nil {
		t.Fatalf("delete of a den without container: %v", err)
	}
}

// The node reports the OS and architecture of its host, also when the default engine runs another
// (Docker Desktop and the built-in VM of a Mac run Linux). The engine keeps its own.
func TestInfoReportsTheHostPlatform(t *testing.T) {
	f := seedImages(newFake())
	f.info.OS, f.info.Arch = "otheros", "otherarch"
	r := newTestRunner(t, tempHome(t), f, Config{})
	info, err := r.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	d := info.Engine(model.EngineDocker)
	if info.OS != runtime.GOOS || info.Arch != runtime.GOARCH || d == nil || !d.Ready || d.OS != "otheros" || d.Arch != "otherarch" {
		t.Fatalf("info os %q arch %q, engine %+v", info.OS, info.Arch, d)
	}
}

func TestEngineDown(t *testing.T) {
	f := newFake()
	f.infoErr = fmt.Errorf("%w: dial unix /var/run/docker.sock: connect: no such file", backend.ErrUnavailable)
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	info, err := r.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := info.Engine(model.EngineDocker)
	if info.DefaultEngine != "" || info.Ready || len(info.Images) != 0 || info.OS != runtime.GOOS || info.Arch != runtime.GOARCH ||
		d == nil || d.Ready || d.Default || len(d.Kinds) != 0 || len(d.Isolations) != 0 || d.Capacity != nil || d.DefaultResources != nil {
		t.Fatalf("info %+v", info)
	}
	if _, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell}); Code(err) != model.ErrUnavailable || err.Error() != msgNoRuntime {
		t.Fatalf("create with engine down: want unavailable %q, got %v", msgNoRuntime, err)
	}
	if list, err := r.List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("list with engine down: %v %v", list, err)
	}
	f.mu.Lock()
	f.infoErr = nil
	f.mu.Unlock()
	seedImages(f)
	// The user starts Docker and presses Refresh.
	e, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh})
	if err != nil || e.Status != model.EngineRunning {
		t.Fatalf("refresh: %+v %v", e, err)
	}
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatalf("create after the engine came back: %v", err)
	}
	if got := waitState(t, r, b.ID, model.StateRunning); got.NodeID != r.NodeID() {
		t.Fatalf("node id %q", got.NodeID)
	}
}

func TestExecValidation(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b, _ := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell})
	waitState(t, r, b.ID, model.StateRunning)
	for _, req := range []model.ExecRequest{
		{},
		{Cmd: []string{"ls"}, Shell: "ls"},
		{Shell: "ls", TimeoutSec: -1},
		{Shell: "ls", TimeoutSec: 3601},
		{Shell: "ls", Workdir: "relative"},
		{Shell: "ls", Env: map[string]string{"KNOLL_X": "1"}},
	} {
		if _, err := r.Exec(ctx, b.ID, req); Code(err) != model.ErrBadRequest {
			t.Errorf("exec %+v: want bad_request, got %v", req, err)
		}
	}
	if _, err := r.Exec(ctx, "zzzzzzzzzzzz", model.ExecRequest{Shell: "ls"}); Code(err) != model.ErrNotFound {
		t.Errorf("exec on unknown den: %v", err)
	}
	if _, err := r.Open(ctx, b.ID, "relative/path", false); Code(err) != model.ErrBadRequest {
		t.Errorf("relative read path: %v", err)
	}
	if err := r.WriteFile(ctx, b.ID, "/", strings.NewReader(""), nil, false); Code(err) != model.ErrBadRequest {
		t.Errorf("write to /: %v", err)
	}
}

func TestCapped(t *testing.T) {
	c := &capped{max: 4}
	c.Write([]byte("ab"))
	c.Write([]byte("cdef"))
	c.Write([]byte("g"))
	if s := c.String(); !strings.HasPrefix(s, "abcd\n[knoll: output truncated") {
		t.Fatalf("got %q", s)
	}
	c = &capped{max: 10}
	c.Write([]byte("a\xffb"))
	if s := c.String(); s != "a\uFFFDb" {
		t.Fatalf("invalid UTF-8 must be replaced, got %q", s)
	}
}

func TestCreateWithoutImageNeverBuilds(t *testing.T) {
	f := newFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	_, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindDesktop})
	d := ErrorDetail(err)
	if d.Code != model.ErrConflict || d.Detail != model.DetailImageMissing || d.Kind != model.KindDesktop || d.Engine != model.EngineDocker ||
		!strings.Contains(d.Message, "knoll image prepare desktop") {
		t.Fatalf("want 409 image_missing for desktop on docker, got %+v", d)
	}
	time.Sleep(50 * time.Millisecond)
	if f.builds != 0 || f.count() != 0 {
		t.Fatalf("a refused create built %d images and made %d containers", f.builds, f.count())
	}
	if list, _ := r.List(ctx); len(list) != 0 {
		t.Fatalf("a refused create stored a den: %+v", list)
	}
	info, err := r.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Ready || len(info.Images) != 2 || info.Images[0].Status != model.ImageMissing {
		t.Fatalf("node with missing images: %+v", info)
	}
	// A custom image is the user's explicit request: it is pulled on create.
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Image: "python:3.12"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
}

// A den container never takes the knoll.* labels of its image (a custom or imported image can carry
// knoll.recorder, which the encoder sweep removes, or knoll.link, which adopt reads after a knoll.db loss):
// the spec sets each of them, empty when the den has no value.
func TestCreateClearsImageLabels(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev", Labels: map[string]string{"team": "a"}})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	rec, _ := r.store.Get(ctx, b.ID)
	f.mu.Lock()
	labels := f.conts[rec.ContainerID].spec.Labels
	f.mu.Unlock()
	for _, k := range []string{labelRecorder, labelRecording, backend.LabelLink, backend.LabelDeleteOnStop, labelGVisorCheck, labelClone} {
		if v, ok := labels[k]; !ok || v != "" {
			t.Errorf("label %s: %q %v, want an empty value that hides the label of the image", k, v, ok)
		}
	}
	if labels["team"] != "a" || labels[backend.LabelDen] != b.ID {
		t.Errorf("labels %v", labels)
	}
}

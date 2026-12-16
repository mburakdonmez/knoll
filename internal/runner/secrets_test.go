package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

const (
	testSecret  = "s3cr3t-'value-Zq9"
	testFileVal = "file-value-Xk7\nline two"
	testGrant   = "grant-1"
	testLink    = "link-1"
	testUser    = "user-1"
)

// fakeResolver answers with fixed values and keeps what it handed out.
type fakeResolver struct {
	mu     sync.Mutex
	err    error
	calls  []model.SecretResolveRequest
	links  []string
	issued [][]byte
	// The answers of UseSecret.
	useErr    error
	useValue  string
	useBinary bool
	useKind   string // otp or secret: a TOTP secret
	useExpiry int    // seconds left of a code
	useCalls  []model.SecretUseResolveRequest
}

func (f *fakeResolver) ResolveSecrets(_ context.Context, linkID string, req model.SecretResolveRequest) (model.SecretResolveResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	f.links = append(f.links, linkID)
	if f.err != nil {
		return model.SecretResolveResponse{}, f.err
	}
	env, file := []byte(testSecret), []byte(testFileVal)
	f.issued = append(f.issued, env, file)
	return model.SecretResolveResponse{Secrets: []model.ResolvedSecret{
		{Ref: model.SecretRef{Secret: "db", Env: "DB_PASSWORD"}, Version: 1, Value: env},
		{Ref: model.SecretRef{Secret: "tls", File: "tls.key"}, Version: 2, Value: file},
	}}, nil
}

func (f *fakeResolver) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// fakeFile is a file the injection scripts wrote.
type fakeFile struct {
	data  []byte
	owner string
}

// secretsFS runs the injection scripts against an in-memory file system
// and records every exec.
type secretsFS struct {
	mu       sync.Mutex
	execs    []backend.ExecOptions
	stdins   [][]byte
	files    map[string]fakeFile
	dirOwner string
	dirMode  string
	hooks    bool
	marker   bool
	failAll  bool
}

func newSecretsFS() *secretsFS { return &secretsFS{files: map[string]fakeFile{}} }

func (s *secretsFS) exec(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
	var in []byte
	if opts.Stdin != nil {
		in, _ = io.ReadAll(opts.Stdin)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.execs = append(s.execs, opts)
	s.stdins = append(s.stdins, in)
	if len(opts.Cmd) < 3 || opts.Cmd[0] != "/bin/sh" {
		return backend.ExecResult{}, nil // probes: true, id -u
	}
	if s.failAll {
		return backend.ExecResult{ExitCode: 1}, nil
	}
	args := opts.Cmd[4:]
	switch opts.Cmd[2] {
	case secretsInjected:
		if !s.marker {
			return backend.ExecResult{ExitCode: 1}, nil
		}
	case secretsSetup:
		s.files, s.dirOwner, s.dirMode, s.marker = map[string]fakeFile{}, "root", "0700", false
		io.WriteString(opts.Stdout, "/run/knoll/secrets\n/run/knoll/secrets.env\n/run/knoll/.secrets-injected\n")
	case secretsWrite:
		s.files[args[0]] = fakeFile{data: in, owner: args[1]}
	case secretsFinish:
		s.dirOwner, s.dirMode, s.hooks, s.marker = args[1], "0500", true, true
	}
	return backend.ExecResult{}, nil
}

// wipe is a container restart: the tmpfs is empty.
func (s *secretsFS) wipe() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files, s.marker = map[string]fakeFile{}, false
}

func (s *secretsFS) snapshot() (map[string]fakeFile, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]fakeFile{}
	for k, v := range s.files {
		out[k] = v
	}
	return out, s.marker
}

func secretRefs() []model.SecretRef {
	return []model.SecretRef{{Secret: "db", Env: "DB_PASSWORD"}, {Secret: "tls", File: "tls.key"}}
}

func linkedCtx() context.Context {
	return WithSecretsGrant(WithLink(context.Background(), testLink), testGrant, testUser)
}

// captureLog sends the default logger to a buffer for the test.
func captureLog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return buf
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

// assertNoValue fails when a test value is in data.
func assertNoValue(t *testing.T, what string, data []byte) {
	t.Helper()
	for _, v := range []string{testSecret, testFileVal, "s3cr3t", "file-value-Xk7"} {
		if bytes.Contains(data, []byte(v)) {
			t.Fatalf("%s contains a secret value", what)
		}
	}
}

func TestCreateLocalWithSecrets(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{Secrets: &fakeResolver{}})
	_, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindShell, Secrets: secretRefs()})
	if Code(err) != model.ErrBadRequest || err.Error() != msgSecretsLocal {
		t.Fatalf("local create: %v (%s)", err, Code(err))
	}
	// A grant without a link scope does not count.
	ctx := WithSecretsGrant(context.Background(), testGrant, testUser)
	if _, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Secrets: secretRefs()}); err == nil || err.Error() != msgSecretsLocal {
		t.Fatalf("grant without link: %v", err)
	}
	ctx = WithLink(context.Background(), testLink)
	if _, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Secrets: secretRefs()}); err == nil || err.Error() != msgSecretsNoGrant {
		t.Fatalf("link without grant: %v", err)
	}
	if f.count() != 0 {
		t.Fatalf("a refused create made %d containers", f.count())
	}
}

func TestValidateSecretRefs(t *testing.T) {
	bad := [][]model.SecretRef{
		{{Secret: "a", Env: "X", File: "f"}},
		{{Secret: "a"}},
		{{Secret: "a", Env: "KNOLL_X"}},
		{{Secret: "a", Env: "1X"}},
		{{Secret: "a/b", Env: "X"}},
		{{Secret: "a", File: ".."}},
		{{Secret: "a", File: "x/y"}},
		{{Secret: "a", Env: "X"}, {Secret: "b", Env: "X"}},
		{{Secret: "a", File: "f"}, {Secret: "b", File: "f"}},
		{{Secret: "a", Env: "X", Version: -1}},
	}
	for _, refs := range bad {
		if err := validateSecretRefs(refs); Code(err) != model.ErrBadRequest {
			t.Errorf("%+v: %v", refs, err)
		}
	}
	many := make([]model.SecretRef, model.SecretMaxRefs+1)
	for i := range many {
		many[i] = model.SecretRef{Secret: "a", File: "f" + strings.Repeat("x", i%60) + string(rune('a'+i%26))}
	}
	if err := validateSecretRefs(many); err == nil {
		t.Error("too many refs pass")
	}
	if err := validateSecretRefs(secretRefs()); err != nil {
		t.Error(err)
	}
}

func TestAppendEnvLine(t *testing.T) {
	got := appendEnvLine(nil, "A", []byte("x'y"))
	got = appendEnvLine(got, "B", []byte("plain"))
	if want := "export A='x'\\''y'\nexport B='plain'\n"; string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSecretsInjectedAtCreate(t *testing.T) {
	logs := captureLog(t)
	home := tempHome(t)
	f := seedImages(newFake())
	fs := newSecretsFS()
	f.execHook = fs.exec
	res := &fakeResolver{}
	r := newTestRunner(t, home, f, Config{Secrets: res})

	b, err := r.Create(linkedCtx(), model.CreateDenRequest{Kind: model.KindShell, Secrets: secretRefs()})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Secrets) != 2 || b.SecretsBy != testUser {
		t.Fatalf("create answer: secrets %+v by %q", b.Secrets, b.SecretsBy)
	}
	waitState(t, r, b.ID, model.StateRunning)

	if res.count() != 1 || res.calls[0].DenID != b.ID || res.calls[0].Grant != testGrant || res.links[0] != testLink {
		t.Fatalf("resolve calls %+v links %v", res.calls, res.links)
	}
	for _, v := range res.issued {
		if len(bytes.Trim(v, "\x00")) != 0 {
			t.Fatal("a resolved value was not zeroed after the injection")
		}
	}
	files, marker := fs.snapshot()
	if !marker || !fs.hooks || fs.dirOwner != knollUser || fs.dirMode != "0500" {
		t.Fatalf("marker %v hooks %v dir %s %s", marker, fs.hooks, fs.dirOwner, fs.dirMode)
	}
	key := files["/run/knoll/secrets/tls.key"]
	if string(key.data) != testFileVal || key.owner != knollUser {
		t.Fatalf("tls.key: %q owner %q", key.data, key.owner)
	}
	env := files["/run/knoll/secrets.env"]
	if want := "export DB_PASSWORD='s3cr3t-'\\''value-Zq9'\n"; string(env.data) != want || env.owner != knollUser {
		t.Fatalf("env file %q owner %q", env.data, env.owner)
	}

	// Values travel only on stdin: never on argv, in the exec env or the user.
	fs.mu.Lock()
	for _, e := range fs.execs {
		assertNoValue(t, "exec argv", []byte(strings.Join(e.Cmd, "\x00")))
		for k, v := range e.Env {
			assertNoValue(t, "exec env", []byte(k+"="+v))
		}
		assertNoValue(t, "exec user", []byte(e.User+e.Workdir))
		if len(e.Cmd) > 2 && e.Cmd[0] == "/bin/sh" && e.User != "0" {
			t.Fatalf("injection exec as %q, want root", e.User)
		}
	}
	fs.mu.Unlock()
	for _, c := range f.conts {
		for k, v := range c.spec.Env {
			assertNoValue(t, "Spec.Env", []byte(k+"="+v))
		}
		if c.spec.Tmpfs[secretsTmpfs] != secretsTmpfsOpts {
			t.Fatalf("tmpfs %v", c.spec.Tmpfs)
		}
	}

	got, err := r.Get(context.Background(), b.ID)
	if err != nil || len(got.Secrets) != 2 || got.SecretsBy != testUser {
		t.Fatalf("get: %+v %v", got, err)
	}
	r.Close()
	for _, name := range []string{"knoll.db", "knoll.db-wal"} {
		data, err := os.ReadFile(filepath.Join(home, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		assertNoValue(t, name, data)
	}
	st, err := store.Open(filepath.Join(home, "knoll.db"))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.Get(context.Background(), b.ID)
	st.Close()
	if err != nil || rec.SecretsGrant != testGrant || len(rec.Secrets) != 2 {
		t.Fatalf("stored record: %+v %v", rec, err)
	}
	if !strings.Contains(logs.String(), "secrets injected") {
		t.Fatal("no injection log line")
	}
	assertNoValue(t, "log", []byte(logs.String()))
}

func TestStartResolvesBeforeStart(t *testing.T) {
	logs := captureLog(t)
	f := seedImages(newFake())
	fs := newSecretsFS()
	f.execHook = fs.exec
	res := &fakeResolver{}
	r := newTestRunner(t, tempHome(t), f, Config{Secrets: res})
	ctx := linkedCtx()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Secrets: secretRefs()})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	if _, err := r.Stop(ctx, b.ID); err != nil {
		t.Fatal(err)
	}

	res.mu.Lock()
	res.err = errors.New("secret db was deleted")
	res.mu.Unlock()
	_, err = r.Start(ctx, b.ID)
	if err == nil || !strings.Contains(err.Error(), "secret db was deleted") {
		t.Fatalf("start: %v", err)
	}
	for _, c := range f.conts {
		if c.Running {
			t.Fatal("the container started although the resolve failed")
		}
	}
	if got, _ := r.Get(ctx, b.ID); got.State != model.StateStopped {
		t.Fatalf("state %s, want stopped", got.State)
	}

	res.mu.Lock()
	res.err = nil
	res.mu.Unlock()
	fs.wipe()
	if _, err := r.Start(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if files, marker := fs.snapshot(); !marker || len(files) != 2 {
		t.Fatalf("after start: marker %v files %d", marker, len(files))
	}

	// An injection failure stops the container again.
	if _, err := r.Stop(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	fs.mu.Lock()
	fs.failAll = true
	fs.mu.Unlock()
	_, err = r.Start(ctx, b.ID)
	if err == nil || !strings.Contains(err.Error(), msgNotInjected) {
		t.Fatalf("start with a failing injection: %v", err)
	}
	for _, c := range f.conts {
		if c.Running {
			t.Fatal("the container runs without its secrets")
		}
	}
	assertNoValue(t, "error", []byte(err.Error()))
	assertNoValue(t, "log", []byte(logs.String()))
}

func TestProvisionResolveFailure(t *testing.T) {
	f := seedImages(newFake())
	res := &fakeResolver{err: errors.New("secret db: ann@example.com, who attached it, may no longer use it")}
	r := newTestRunner(t, tempHome(t), f, Config{Secrets: res})
	b, err := r.Create(linkedCtx(), model.CreateDenRequest{Kind: model.KindShell, Secrets: secretRefs()})
	if err != nil {
		t.Fatal(err)
	}
	got := waitState(t, r, b.ID, model.StateError)
	if !strings.Contains(got.Error, "may no longer use it") {
		t.Fatalf("error %q", got.Error)
	}
	for _, c := range f.conts {
		if c.Running {
			t.Fatal("the container started although the resolve failed")
		}
	}
}

func TestNoResolverRefusesStart(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	b, err := r.Create(linkedCtx(), model.CreateDenRequest{Kind: model.KindShell, Secrets: secretRefs()})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateError)
}

func TestSetSecrets(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{Secrets: &fakeResolver{}})
	ctx := linkedCtx()
	b, err := r.Create(WithLink(context.Background(), testLink), model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)

	got, err := r.SetSecrets(ctx, b.ID, model.DenSecretsRequest{Secrets: secretRefs()})
	if err != nil || len(got.Secrets) != 2 || got.SecretsBy != testUser {
		t.Fatalf("put: %+v %v", got, err)
	}
	rec, _ := r.store.Get(ctx, b.ID)
	if rec.SecretsGrant != testGrant {
		t.Fatalf("grant %q", rec.SecretsGrant)
	}
	if _, err := r.SetSecrets(context.Background(), b.ID, model.DenSecretsRequest{Secrets: secretRefs()}); err == nil || err.Error() != msgSecretsLocal {
		t.Fatalf("local put: %v", err)
	}
	if _, err := r.SetSecrets(ctx, b.ID, model.DenSecretsRequest{Secrets: []model.SecretRef{{Secret: "x", Env: "KNOLL_X"}}}); Code(err) != model.ErrBadRequest {
		t.Fatalf("invalid put: %v", err)
	}
	// Another link does not see the den.
	other := WithSecretsGrant(WithLink(context.Background(), "link-2"), "g2", "u2")
	if _, err := r.SetSecrets(other, b.ID, model.DenSecretsRequest{Secrets: secretRefs()}); Code(err) != model.ErrNotFound {
		t.Fatalf("other link: %v", err)
	}
	got, err = r.SetSecrets(WithLink(context.Background(), testLink), b.ID, model.DenSecretsRequest{})
	if err != nil || len(got.Secrets) != 0 || got.SecretsBy != "" {
		t.Fatalf("detach: %+v %v", got, err)
	}
	rec, _ = r.store.Get(ctx, b.ID)
	if rec.SecretsGrant != "" || rec.Secrets != nil {
		t.Fatalf("after detach: %+v", rec)
	}
}

func TestReinjectAfterRestart(t *testing.T) {
	logs := captureLog(t)
	old := reinjectFor
	reinjectFor = 300 * time.Millisecond
	t.Cleanup(func() { reinjectFor = old })

	f := seedImages(newFake())
	fs := newSecretsFS()
	f.execHook = fs.exec
	res := &fakeResolver{}
	r := newTestRunner(t, tempHome(t), f, Config{Secrets: res})
	b, err := r.Create(linkedCtx(), model.CreateDenRequest{Kind: model.KindShell, Secrets: secretRefs()})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	recs, _ := r.store.List(context.Background())

	// The secrets are in place: nothing to do, no resolve.
	r.reinject(f, b.ID)
	if res.count() != 1 {
		t.Fatalf("resolves %d, want 1", res.count())
	}

	fs.wipe() // the engine restarted the container
	r.scheduleReinject(f, recs)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, marker := fs.snapshot(); marker {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no re-injection")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The relay refuses: the den keeps running with an error.
	fs.wipe()
	res.mu.Lock()
	res.err = errors.New("the link is down")
	res.mu.Unlock()
	r.reinject(f, b.ID)
	got, _ := r.Get(context.Background(), b.ID)
	if got.State != model.StateRunning || !strings.HasPrefix(got.Error, msgNotInjected) || !strings.Contains(got.Error, "the link is down") {
		t.Fatalf("after failed re-injection: %s %q", got.State, got.Error)
	}

	// A later success clears the error.
	res.mu.Lock()
	res.err = nil
	res.mu.Unlock()
	r.reinject(f, b.ID)
	if got, _ := r.Get(context.Background(), b.ID); got.Error != "" {
		t.Fatalf("error stays: %q", got.Error)
	}
	assertNoValue(t, "log", []byte(logs.String()))
}

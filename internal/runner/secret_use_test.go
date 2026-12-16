package runner

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

const testUseGrant = "use-grant-1"

func (f *fakeResolver) UseSecret(_ context.Context, linkID string, req model.SecretUseResolveRequest) (model.SecretUseResolveResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.useCalls = append(f.useCalls, req)
	f.links = append(f.links, linkID)
	if f.useErr != nil {
		return model.SecretUseResolveResponse{}, f.useErr
	}
	v := []byte(f.useValue)
	f.issued = append(f.issued, v)
	return model.SecretUseResolveResponse{Secret: req.Secret, Version: 3, Binary: f.useBinary, Value: v, Kind: f.useKind, ExpiresIn: f.useExpiry}, nil
}

// useExecs records the execs of a secret use.
type useExecs struct {
	mu     sync.Mutex
	execs  []backend.ExecOptions
	stdins [][]byte
	exit   int
	tmpfs  bool // the answer of the tmpfs probe, which is not recorded
}

func (u *useExecs) exec(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
	var in []byte
	if opts.Stdin != nil {
		in, _ = io.ReadAll(opts.Stdin)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(opts.Cmd) > 2 && opts.Cmd[2] == secretTmpfsProbe {
		if u.tmpfs {
			return backend.ExecResult{}, nil
		}
		return backend.ExecResult{ExitCode: 1}, nil
	}
	u.execs = append(u.execs, opts)
	u.stdins = append(u.stdins, in)
	if len(opts.Cmd) > 2 && (opts.Cmd[2] == secretUseWrite || opts.Cmd[2] == secretUseClipboard) {
		if opts.Cmd[2] == secretUseWrite && u.exit == 0 && opts.Stdout != nil {
			io.WriteString(opts.Stdout, "4242\n")
		}
		return backend.ExecResult{ExitCode: u.exit}, nil
	}
	return backend.ExecResult{}, nil
}

// sweeps returns the args of the sweep execs: path, inode, wait.
func (u *useExecs) sweeps() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []string
	for _, e := range u.execs {
		if len(e.Cmd) > 2 && e.Cmd[2] == secretUseSweep {
			out = append(out, strings.Join(e.Cmd[4:], " "))
		}
	}
	return out
}

// last returns the last exec of script, and its stdin.
func (u *useExecs) last(script string) (backend.ExecOptions, []byte, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for i := len(u.execs) - 1; i >= 0; i-- {
		e := u.execs[i]
		if len(e.Cmd) > 2 && e.Cmd[2] == script || len(e.Cmd) > 0 && e.Cmd[0] == script {
			return e, u.stdins[i], true
		}
	}
	return backend.ExecOptions{}, nil, false
}

func (u *useExecs) noValue(t *testing.T) {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, e := range u.execs {
		assertNoValue(t, "exec argv", []byte(strings.Join(e.Cmd, "\x00")))
		for k, v := range e.Env {
			assertNoValue(t, "exec env", []byte(k+"="+v))
		}
	}
}

func useRunner(t *testing.T, kind model.DenKind) (*Runner, *fakeResolver, *useExecs, string) {
	t.Helper()
	f := seedImages(newFake())
	u := &useExecs{}
	f.execHook = u.exec
	res := &fakeResolver{useValue: testSecret + "\n"}
	r := newTestRunner(t, tempHome(t), f, Config{Secrets: res})
	b, err := r.Create(WithLink(context.Background(), testLink), model.CreateDenRequest{Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	return r, res, u, b.ID
}

func useCtx() context.Context {
	return WithSecretUse(WithLink(context.Background(), testLink), testUseGrant)
}

func TestSecretUseFile(t *testing.T) {
	logs := captureLog(t)
	r, res, u, id := useRunner(t, model.KindShell)
	out, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, DeleteAfterSec: 600})
	if err != nil {
		t.Fatal(err)
	}
	if out.Path != "/tmp/knoll-secret-db" || out.Mode != "0600" || out.Owner != knollUser || out.Version != 3 || out.DeleteAt == nil {
		t.Fatalf("result %+v", out)
	}
	call := res.useCalls[0]
	if call.Grant != testUseGrant || call.DenID != id || call.Path != out.Path || call.Action != model.SecretUseFile || res.links[0] != testLink {
		t.Fatalf("resolve %+v", call)
	}
	e, in, ok := u.last(secretUseWrite)
	if !ok || e.User != "0" || strings.Join(e.Cmd[4:], " ") != "/tmp/knoll-secret-db knoll  600" {
		t.Fatalf("write exec %+v", e)
	}
	if string(in) != testSecret+"\n" {
		t.Fatalf("stdin %q: a file keeps the value as it is", in)
	}
	for _, v := range res.issued {
		if len(bytes.Trim(v, "\x00")) != 0 {
			t.Fatal("the value was not zeroed")
		}
	}
	u.noValue(t)
	if !strings.Contains(logs.String(), "secret used in a den") {
		t.Fatal("no log line")
	}
	assertNoValue(t, "log", []byte(logs.String()))

	// The memory file system and a typed path.
	if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, Path: "/run/knoll/secrets/db"}); err != nil {
		t.Fatal(err)
	}
	if e, _, _ := u.last(secretUseWrite); strings.Join(e.Cmd[4:], " ") != "/run/knoll/secrets/db knoll run 0" {
		t.Fatalf("run exec %v", e.Cmd[4:])
	}
	u.exit = 4
	if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, Path: "/run/knoll/secrets/db"}); Code(err) != model.ErrConflict ||
		!strings.Contains(err.Error(), "no memory file system") {
		t.Fatalf("no tmpfs: %v", err)
	}
}

func TestSecretUsePath(t *testing.T) {
	ok := map[string]string{
		"":                       "/tmp/knoll-secret-db",
		"/tmp/x":                 "/tmp/x",
		"/tmp/a/../b":            "/tmp/b",
		"/home/knoll/.pgpass":    "/home/knoll/.pgpass",
		"/run/knoll/secrets/key": "/run/knoll/secrets/key",
	}
	for in, want := range ok {
		got, err := secretUsePath(model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, Path: in}, true)
		if err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"tmp/x", "/etc/passwd", "/tmp/../etc/x", "/tmp", "/tmp/", "/home/knoll", "/root/x", "/run/knoll/secrets/a/b",
		"/run/knoll/x", "/tmp/x\ny", "/tmp/.knoll-secret-abc", "/" + strings.Repeat("a", 300)} {
		if _, err := secretUsePath(model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, Path: in}, true); Code(err) != model.ErrBadRequest {
			t.Errorf("%q passes: %v", in, err)
		}
	}
	if _, err := secretUsePath(model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, Path: "/home/knoll/x"}, false); err == nil {
		t.Error("home of an image that is not a Knoll image passes")
	}
}

func TestSecretUseRefused(t *testing.T) {
	r, res, u, id := useRunner(t, model.KindShell)
	before := len(u.execs)
	cases := []struct {
		name string
		ctx  context.Context
		req  model.SecretUseRequest
		code string
		msg  string
	}{
		{"local", context.Background(), model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}, model.ErrConflict, msgSecretsLocal},
		{"grant in a local call", WithSecretUse(context.Background(), testUseGrant), model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}, model.ErrConflict, msgSecretsLocal},
		{"no grant", WithLink(context.Background(), testLink), model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}, model.ErrConflict, msgSecretUseNoGrant},
		{"clipboard on a shell", useCtx(), model.SecretUseRequest{Secret: "db", Action: model.SecretUseClipboard}, model.ErrConflict, "without a display"},
		{"type on a shell", useCtx(), model.SecretUseRequest{Secret: "db", Action: model.SecretUseType}, model.ErrConflict, "without a display"},
		{"bad action", useCtx(), model.SecretUseRequest{Secret: "db", Action: "env"}, model.ErrBadRequest, "action"},
		{"bad delay", useCtx(), model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, DeleteAfterSec: 2}, model.ErrBadRequest, "delete_after_sec"},
		{"clear on a file", useCtx(), model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, ClearAfterSec: 30}, model.ErrBadRequest, "clear_after_sec"},
		{"bad path", useCtx(), model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, Path: "/etc/shadow"}, model.ErrBadRequest, "path"},
		{"other link", WithSecretUse(WithLink(context.Background(), "link-2"), testUseGrant), model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}, model.ErrNotFound, "no den"},
	}
	for _, c := range cases {
		_, err := r.UseSecret(c.ctx, id, c.req)
		if Code(err) != c.code || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: %v (%s)", c.name, err, Code(err))
		}
	}
	if len(res.useCalls) != 0 || len(u.execs) != before {
		t.Fatalf("a refused use asked the relay (%d) or ran an exec", len(res.useCalls))
	}
	// A refusal of the relay keeps its code; nothing runs.
	res.useErr = &Error{Code: model.ErrForbidden, Message: "you may not use secret db"}
	if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}); Code(err) != model.ErrForbidden {
		t.Fatalf("relay refusal: %v", err)
	}
	if len(u.execs) != before {
		t.Fatal("a refused use ran an exec")
	}
	// A stopped den.
	if _, err := r.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	res.useErr = nil
	if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}); Code(err) != model.ErrConflict {
		t.Fatalf("stopped: %v", err)
	}
}

// A code of a TOTP secret: the clipboard clears and the file goes when the
// code expires, unless the request asks for less time or keeps it.
func TestSecretUseOTPExpiry(t *testing.T) {
	r, res, u, id := useRunner(t, model.KindDesktop)
	res.useValue, res.useKind, res.useExpiry = "123456", model.SecretValueOTP, 12
	out, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "gh", Action: model.SecretUseClipboard, ClearAfterSec: 30})
	if err != nil || out.Value != model.SecretValueOTP || out.ExpiresAt == nil || out.ClearAt == nil {
		t.Fatalf("clipboard: %+v %v", out, err)
	}
	if e, in, _ := u.last(secretUseClipboard); strings.Join(e.Cmd[4:], " ") != "12" || string(in) != "123456" {
		t.Fatalf("clipboard exec %v stdin %q", e.Cmd, in)
	}
	if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "gh", Action: model.SecretUseFile, DeleteAfterSec: 600}); err != nil {
		t.Fatal(err)
	}
	if e, in, _ := u.last(secretUseWrite); strings.Join(e.Cmd[4:], " ") != "/tmp/knoll-secret-gh knoll  12" || string(in) != "123456" {
		t.Fatalf("write exec %v stdin %q", e.Cmd, in)
	}
	if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "gh", Action: model.SecretUseClipboard, ClearAfterSec: 5}); err != nil {
		t.Fatal(err)
	}
	if e, _, _ := u.last(secretUseClipboard); strings.Join(e.Cmd[4:], " ") != "5" {
		t.Fatalf("a shorter delay stays: %v", e.Cmd)
	}
	if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "gh", Action: model.SecretUseClipboard}); err != nil {
		t.Fatal(err)
	}
	if e, _, _ := u.last(secretUseClipboard); strings.Join(e.Cmd[4:], " ") != "0" {
		t.Fatalf("0 keeps the code: %v", e.Cmd)
	}
	// The secret itself (value secret) keeps the delays of the request.
	res.useValue, res.useKind, res.useExpiry = testSecret, model.SecretValueSecret, 0
	out, err = r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "gh", Action: model.SecretUseClipboard, ClearAfterSec: 30, Value: model.SecretValueSecret})
	if e, _, _ := u.last(secretUseClipboard); err != nil || out.Value != model.SecretValueSecret || out.ExpiresAt != nil || strings.Join(e.Cmd[4:], " ") != "30" {
		t.Fatalf("secret: %+v %v %v", out, err, e.Cmd)
	}
	if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "gh", Action: model.SecretUseType, Value: "seed"}); Code(err) != model.ErrBadRequest {
		t.Fatalf("bad value: %v", err)
	}
}

func TestSecretUseClipboardAndType(t *testing.T) {
	logs := captureLog(t)
	r, res, u, id := useRunner(t, model.KindDesktop)
	out, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseClipboard, ClearAfterSec: 30})
	if err != nil || out.ClearAt == nil || out.Path != "" {
		t.Fatalf("clipboard: %+v %v", out, err)
	}
	e, in, ok := u.last(secretUseClipboard)
	if !ok || e.User != knollUser || e.Env["DISPLAY"] != ":1" || strings.Join(e.Cmd[4:], " ") != "30" {
		t.Fatalf("clipboard exec %+v", e)
	}
	if string(in) != testSecret {
		t.Fatalf("clipboard stdin %q: the final new line must go", in)
	}

	out, err = r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseType})
	if err != nil || out.Keys != len([]rune(testSecret)) {
		t.Fatalf("type: %+v %v", out, err)
	}
	e, in, ok = u.last("xdotool")
	if !ok || strings.Join(e.Cmd, " ") != "xdotool -" || !strings.Contains(string(in), "key --clearmodifiers --delay 0 apostrophe") {
		t.Fatalf("type exec %v stdin %q", e.Cmd, in)
	}
	u.noValue(t)
	assertNoValue(t, "log", []byte(logs.String()))

	// A binary value goes only to a file.
	res.useBinary = true
	if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseClipboard}); Code(err) != model.ErrConflict {
		t.Fatalf("binary clipboard: %v", err)
	}
	res.useBinary, res.useValue = false, "bad\x01char"
	if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseType}); Code(err) != model.ErrConflict ||
		strings.Contains(err.Error(), "U+") {
		t.Fatalf("type a control character: %v", err)
	}
}

// fakeTools writes small stand-ins for xclip, vncconfig, sha256sum and stat.
func fakeTools(t *testing.T) (bin, state string) {
	t.Helper()
	dir := t.TempDir()
	bin, state = filepath.Join(dir, "bin"), filepath.Join(dir, "state")
	for _, d := range []string{bin, state} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tools := map[string]string{
		"xclip":     `for a; do case $a in -i) cat > "$S/clip"; echo set >> "$S/log"; exit 0;; -o) cat "$S/clip" 2>/dev/null; exit 0;; esac; done`,
		"vncconfig": `case $3 in -get) cat "$S/sendcut";; -set) printf '%s\n' "${4#SendCutText=}" > "$S/sendcut"; echo "cut ${4#SendCutText=}" >> "$S/log";; esac`,
		"sha256sum": `cksum`,
		"stat":      `[ "$1" = -c ] && ls -di "$3" 2>/dev/null | awk '{print $1}'`,
	}
	for name, body := range tools {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(state, "sendcut"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return bin, state
}

func runScript(t *testing.T, bin, state, script, stdin string, args ...string) {
	t.Helper()
	cmd := exec.Command("/bin/sh", append([]string{"-c", script, "knoll-secret"}, args...)...)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin:/usr/sbin:/sbin", "S=" + state}
	cmd.Stdin = strings.NewReader(stdin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script: %v %s", err, out)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

func readFile(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// TestClipboardScript runs the clipboard script with stand-in tools: the VNC
// server does not send the change, and the clear happens only when the
// clipboard still holds the value.
func TestClipboardScript(t *testing.T) {
	t.Parallel()
	bin, state := fakeTools(t)
	runScript(t, bin, state, secretUseClipboard, "pw-1", "5")
	if got := readFile(filepath.Join(state, "clip")); got != "pw-1" {
		t.Fatalf("clipboard %q", got)
	}
	if log := readFile(filepath.Join(state, "log")); log != "cut 0\nset\ncut 1\n" {
		t.Fatalf("order of the set: %q", log)
	}
	waitFor(t, "clear", func() bool { return strings.Count(readFile(filepath.Join(state, "log")), "cut 1") == 2 })
	if got := readFile(filepath.Join(state, "clip")); got != "" {
		t.Fatalf("clipboard after the clear: %q", got)
	}
	if log := readFile(filepath.Join(state, "log")); log != "cut 0\nset\ncut 1\ncut 0\nset\ncut 1\n" {
		t.Fatalf("clear without a quiet VNC server: %q", log)
	}

	// The user copied something else: the clear leaves it.
	runScript(t, bin, state, secretUseClipboard, "pw-2", "5")
	if err := os.WriteFile(filepath.Join(state, "clip"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(6500 * time.Millisecond)
	if got := readFile(filepath.Join(state, "clip")); got != "mine" {
		t.Fatalf("clear removed a new clipboard: %q", got)
	}
}

// TestWriteScript runs the file script: mode 0600, the owner, and the
// delete only of the same file.
func TestWriteScript(t *testing.T) {
	t.Parallel()
	bin, state := fakeTools(t)
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "knoll-secret-db")
	runScript(t, bin, state, secretUseWrite, "value-1\n", p, me.Username, "", "5")
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 || readFile(p) != "value-1\n" {
		t.Fatalf("file %v %v %q", fi, err, readFile(p))
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".knoll-secret-*")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
	waitFor(t, "delete", func() bool { _, err := os.Stat(p); return os.IsNotExist(err) })

	// A new file at the path stays.
	runScript(t, bin, state, secretUseWrite, "value-2", p, me.Username, "", "5")
	if err := os.Rename(p, p+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(6 * time.Second)
	if readFile(p) != "mine" {
		t.Fatal("the delete removed a new file")
	}
	// A missing folder and a folder at the path.
	for _, target := range []string{filepath.Join(dir, "nope", "x"), dir} {
		cmd := exec.Command("/bin/sh", "-c", secretUseWrite, "knoll-secret", target, me.Username, "", "0")
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin:/usr/sbin:/sbin"}
		cmd.Stdin = strings.NewReader("v")
		if err := cmd.Run(); err == nil {
			t.Fatalf("%s: no error", target)
		}
	}
}

func TestSecretUseFilePrefersTmpfs(t *testing.T) {
	r, res, u, id := useRunner(t, model.KindShell)
	u.tmpfs = true
	out, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile})
	if err != nil || out.Path != "/run/knoll/secrets/db" || res.useCalls[0].Path != out.Path {
		t.Fatalf("default with a tmpfs: %+v %v", out, err)
	}
	if e, _, _ := u.last(secretUseWrite); strings.Join(e.Cmd[4:], " ") != "/run/knoll/secrets/db knoll run 0" {
		t.Fatalf("write exec %v", e.Cmd[4:])
	}
	// A typed /tmp path stays.
	if out, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, Path: "/tmp/x"}); err != nil || out.Path != "/tmp/x" {
		t.Fatalf("typed path: %+v %v", out, err)
	}
}

// pendingFiles lists the recorded deletes of a den as "path inode".
func pendingFiles(t *testing.T, r *Runner, id string) []string {
	t.Helper()
	files, err := r.store.SecretFiles(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range files {
		out = append(out, f.Path+" "+f.Inode)
	}
	return out
}

func TestSecretFileDeleteAtStop(t *testing.T) {
	r, _, u, id := useRunner(t, model.KindShell)
	if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, DeleteAfterSec: 600}); err != nil {
		t.Fatal(err)
	}
	if got := pendingFiles(t, r, id); len(got) != 1 || got[0] != "/tmp/knoll-secret-db 4242" {
		t.Fatalf("pending %v", got)
	}
	if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "keep", Action: model.SecretUseFile}); err != nil {
		t.Fatal(err)
	}
	// The stop comes before the deadline: the node deletes the file first.
	if _, err := r.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got := u.sweeps(); len(got) != 1 || got[0] != "/tmp/knoll-secret-db 4242 0" {
		t.Fatalf("sweeps at stop %v", got)
	}
	if got := pendingFiles(t, r, id); len(got) != 0 {
		t.Fatalf("pending after stop %v", got)
	}
}

func TestSecretFileDeleteAtStartAndNodeStart(t *testing.T) {
	r, _, u, id := useRunner(t, model.KindShell)
	ctx := context.Background()
	past, future := time.Now().Add(-time.Minute), time.Now().Add(90*time.Second)
	put := func(p, inode string, at time.Time) {
		if err := r.store.PutSecretFile(ctx, store.SecretFile{DenID: id, Path: p, Inode: inode, DeleteAt: at}); err != nil {
			t.Fatal(err)
		}
	}

	// The node starts again with the den running: due files go, others get a new timer.
	put("/tmp/knoll-secret-due", "11", past)
	put("/tmp/knoll-secret-later", "12", future)
	rec, err := r.store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	be, err := r.denBackend(ctx, rec.Den)
	if err != nil {
		t.Fatal(err)
	}
	r.scheduleSecretSweep(be, []store.Record{rec})
	waitFor(t, "node start sweep", func() bool { return len(u.sweeps()) == 2 })
	got := u.sweeps()
	if got[0] != "/tmp/knoll-secret-due 11 0" || !strings.HasPrefix(got[1], "/tmp/knoll-secret-later 12 ") || strings.HasSuffix(got[1], " 0") {
		t.Fatalf("node start sweeps %v", got)
	}
	if p := pendingFiles(t, r, id); len(p) != 1 || p[0] != "/tmp/knoll-secret-later 12" {
		t.Fatalf("pending after node start %v", p)
	}

	// The den stopped outside Knoll and starts after the deadline.
	if err := r.store.DeleteSecretFile(ctx, id, "/tmp/knoll-secret-later"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	put("/tmp/knoll-secret-old", "13", past)
	if _, err := r.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := u.sweeps(); got[len(got)-1] != "/tmp/knoll-secret-old 13 0" {
		t.Fatalf("start sweeps %v", got)
	}
	if p := pendingFiles(t, r, id); len(p) != 0 {
		t.Fatalf("pending after start %v", p)
	}
}

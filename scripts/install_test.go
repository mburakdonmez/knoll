package scripts

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func runInstallSh(t *testing.T, home string, args ...string) (string, error) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("install.sh runs on macOS and Linux")
	}
	fake := fakeSudo(t)
	cmd := exec.Command("sh", append([]string{"install.sh"}, args...)...)
	// The fake sudo comes first on PATH and in KNOLL_SUDO: a test never runs the real sudo (a password prompt).
	cmd.Env = []string{"HOME=" + home, "PATH=" + filepath.Dir(fake.path) + ":/usr/bin:/bin:/usr/sbin:/sbin", "TMPDIR=" + t.TempDir(), "KNOLL_SUDO=" + fake.path}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	lastSudo = fake
	return out.String(), err
}

// sudoFake is a sudo that records its arguments and refuses: like a sudo whose password nobody types.
type sudoFake struct{ path, log string }

func (f sudoFake) calls() string {
	b, _ := os.ReadFile(f.log)
	return string(b)
}

// lastSudo is the fake sudo of the last runInstallSh.
var lastSudo sudoFake

func fakeSudo(t *testing.T) sudoFake {
	t.Helper()
	dir := t.TempDir()
	f := sudoFake{path: filepath.Join(dir, "sudo"), log: filepath.Join(dir, "sudo.log")}
	script := "#!/bin/sh\necho \"$*\" >> \"" + f.log + "\"\nexit 1\n"
	if err := os.WriteFile(f.path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// An update leaves the version that it replaced next to the binary: --uninstall removes both.
func TestInstallShUninstall(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"knoll", ".knoll.previous", "other"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := runInstallSh(t, t.TempDir(), "--uninstall", "--bin-dir", dir); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 1 || left[0].Name() != "other" {
		t.Errorf("left: %v", left)
	}
}

func TestInstallShShellcheck(t *testing.T) {
	sc, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("no shellcheck")
	}
	if out, err := exec.Command(sc, "-s", "sh", "install.sh").CombinedOutput(); err != nil {
		t.Fatalf("shellcheck: %v\n%s", err, out)
	}
}

func TestInstallShDryRun(t *testing.T) {
	home := t.TempDir()
	out, err := runInstallSh(t, home, "--dry-run", "--base", "https://relay.example/releases", "--relay", "https://relay.example/", "--pair", "SECR-ETCD", "--service")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	bin := filepath.Join(home, ".local/bin/knoll")
	want := []string{
		"would download knoll_<version>_" + runtime.GOOS + "_",
		"from https://relay.example/releases, check it with SHA256SUMS and install it to " + bin,
		"would run: " + bin + " link add --relay https://relay.example --code <code>",
		"Dry run: nothing changed.",
	}
	if runtime.GOOS == "darwin" {
		want = append(want,
			"would write "+home+"/Library/LaunchAgents/com.mburakdonmez.knoll.serve.plist:",
			"<array><string>"+bin+"</string><string>serve</string></array>",
			"would run: launchctl bootstrap gui/")
	} else if os.Getuid() == 0 {
		want = append(want, "would write /etc/systemd/system/knoll.service:", `ExecStart="`+bin+`" serve`, "WantedBy=multi-user.target", "would run: systemctl restart knoll.service")
	} else {
		want = append(want, "would write "+home+"/.config/systemd/user/knoll.service:", `ExecStart="`+bin+`" serve`, "Restart=always",
			"would run: loginctl enable-linger", "would run: systemctl --user enable knoll.service")
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in:\n%s", w, out)
		}
	}
	if strings.Contains(out, "SECR-ETCD") {
		t.Errorf("the dry run shows the pairing code:\n%s", out)
	}
	// The CLI install never uses admin rights by default: the root helper only with --root-helper or --system.
	if os.Getuid() != 0 && (strings.Contains(out, "root-helper install") || !strings.Contains(out, "Root helper: not set up")) {
		t.Errorf("the dry run sets up the root helper, or does not say that it leaves it:\n%s", out)
	}
	if out, err := runInstallSh(t, home, "--dry-run", "--root-helper"); err != nil || (os.Getuid() != 0 && !strings.Contains(out, "would run: "+lastSudo.path+" "+bin+" root-helper install --user ")) {
		t.Errorf("--root-helper: %v, the dry run does not show the root helper setup:\n%s", err, out)
	}
	if c := lastSudo.calls(); c != "" {
		t.Errorf("the dry run ran sudo: %q", c)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("the dry run wrote %v", entries)
	}
}

func TestInstallShFlagErrors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--pair", "ABCD-EFGH"}, "--pair needs --relay"},
		{[]string{"--relay", "https://relay.example"}, "--relay needs --pair"},
		{[]string{"--relay", "relay.example", "--pair", "X"}, "--relay must be a full URL"},
		{[]string{"--nope"}, "unknown option --nope"},
	} {
		out, err := runInstallSh(t, t.TempDir(), append([]string{"--dry-run"}, tc.args...)...)
		if err == nil || !strings.Contains(out, tc.want) {
			t.Errorf("%v = %v %q, want %q", tc.args, err, out, tc.want)
		}
	}
}

// fakeKnoll is a knoll that logs its arguments; link add fails with linkFails.
func fakeKnoll(t *testing.T, log string, linkFails bool, linkLs string) string {
	t.Helper()
	fail := ""
	if linkFails {
		fail = `echo "pairing code is not valid" >&2; exit 1`
	}
	script := "#!/bin/sh\n" +
		`echo "$*" >> "` + log + "\"\n" +
		`case "$1 $2" in` + "\n" +
		`"--version ") echo "knoll 0.2.5" ;;` + "\n" +
		`"link add") ` + fail + ` echo "Linked to team Lab." ;;` + "\n" +
		`"link ls") echo '` + linkLs + `' ;;` + "\n" +
		"esac\n"
	p := filepath.Join(t.TempDir(), "knoll")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInstallShPairs(t *testing.T) {
	home := t.TempDir()
	log := filepath.Join(t.TempDir(), "log")
	src := fakeKnoll(t, log, false, "[]")
	binDir := filepath.Join(home, "bin")
	out, err := runInstallSh(t, home, "--from-file", src, "--bin-dir", binDir, "--relay", "https://relay.example", "--pair", "ABCD-EFGH", "--root-helper")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "link add --relay https://relay.example --code ABCD-EFGH") ||
		!strings.Contains(out, "Installed knoll 0.2.5 to "+binDir+"/knoll") || !strings.Contains(out, "Next: run knoll serve to connect this machine to https://relay.example.") {
		t.Fatalf("log:\n%s\nout:\n%s", b, out)
	}

	// The root helper setup went to the fake sudo, never to the real one.
	if c := lastSudo.calls(); !strings.Contains(c, binDir+"/knoll root-helper install --user ") ||
		!strings.Contains(out, "Note: the root helper is not set up. Run knoll root-helper setup later.") {
		t.Fatalf("sudo calls %q\n%s", c, out)
	}
	if out, err := runInstallSh(t, home, "--from-file", src, "--bin-dir", binDir); err != nil || lastSudo.calls() != "" {
		t.Fatalf("default: %v, sudo calls %q\n%s", err, lastSudo.calls(), out)
	}

	// A second run with the used code keeps the existing link.
	used := fakeKnoll(t, log, true, `[{"id": "l1", "relay_url": "https://relay.example"}]`)
	if out, err := runInstallSh(t, home, "--from-file", used, "--bin-dir", binDir, "--relay", "https://relay.example", "--pair", "ABCD-EFGH"); err != nil ||
		!strings.Contains(out, "This machine already has a link to https://relay.example. Kept it.") {
		t.Fatalf("rerun = %v\n%s", err, out)
	}
	// A bad code without a link fails with the reason.
	bad := fakeKnoll(t, log, true, "[]")
	if out, err := runInstallSh(t, home, "--from-file", bad, "--bin-dir", binDir, "--relay", "https://other.example", "--pair", "ZZZZ-ZZZZ"); err == nil ||
		!strings.Contains(out, "pairing code is not valid") || !strings.Contains(out, "make a new code") {
		t.Fatalf("bad code = %v\n%s", err, out)
	}
}

func TestInstallPs1Parses(t *testing.T) {
	ps, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("no pwsh: TestInstallPs1Params checks the parameters only")
	}
	script := `$e = $null; [System.Management.Automation.Language.Parser]::ParseFile((Resolve-Path install.ps1), [ref]$null, [ref]$e) | Out-Null; if ($e) { $e | ForEach-Object { $_.ToString() }; exit 1 }`
	if out, err := exec.Command(ps, "-NoProfile", "-Command", script).CombinedOutput(); err != nil {
		t.Fatalf("install.ps1 does not parse: %v\n%s", err, out)
	}
}

// TestInstallShPiped: curl <url>/install.sh | sh -s -- ... installs the archive of SHA256SUMS from
// <base>/latest/download/, and an archive that does not match SHA256SUMS installs nothing.
func TestInstallShPiped(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("install.sh runs on macOS and Linux")
	}
	arch := runtime.GOARCH
	var tgz bytes.Buffer
	gz := gzip.NewWriter(&tgz)
	tw := tar.NewWriter(gz)
	body := "#!/bin/sh\necho 'knoll version v9.9.9'\n"
	name := "knoll_9.9.9_" + runtime.GOOS + "_" + arch
	if err := tw.WriteHeader(&tar.Header{Name: name + "/knoll", Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gz.Close()
	sum := sha256.Sum256(tgz.Bytes())
	sums := hex.EncodeToString(sum[:]) + "  " + name + ".tar.gz\n"
	files := map[string][]byte{
		"/latest/download/SHA256SUMS":          []byte(sums),
		"/latest/download/" + name + ".tar.gz": tgz.Bytes(),
		"/download/v9.9.9/SHA256SUMS":          []byte(sums),
		"/download/v9.9.9/" + name + ".tar.gz": append(append([]byte{}, tgz.Bytes()...), "tampered"...),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	defer srv.Close()

	pipe := func(home string, args ...string) (string, error) {
		fake := fakeSudo(t)
		cmd := exec.Command("sh", append([]string{"-s", "--"}, args...)...)
		cmd.Stdin = bytes.NewReader(InstallSh)
		cmd.Env = []string{"HOME=" + home, "PATH=" + filepath.Dir(fake.path) + ":/usr/bin:/bin:/usr/sbin:/sbin", "TMPDIR=" + t.TempDir(), "KNOLL_SUDO=" + fake.path}
		out, err := cmd.CombinedOutput()
		if c := fake.calls(); c != "" {
			t.Errorf("install.sh called sudo: %q", c)
		}
		return string(out), err
	}
	home := t.TempDir()
	out, err := pipe(home, "--base", srv.URL, "--bin-dir", filepath.Join(home, "bin"))
	if err != nil || !strings.Contains(out, "Installed knoll version v9.9.9 to "+filepath.Join(home, "bin", "knoll")) {
		t.Fatalf("piped install: %v\n%s", err, out)
	}
	home2 := t.TempDir()
	out, err = pipe(home2, "--base", srv.URL, "--version", "9.9.9", "--bin-dir", filepath.Join(home2, "bin"))
	if err == nil || !strings.Contains(out, "checksum mismatch for "+name+".tar.gz") {
		t.Fatalf("tampered archive: %v, want a checksum mismatch\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(home2, "bin", "knoll")); err == nil {
		t.Fatal("the tampered archive installed knoll")
	}
}

func TestInstallPs1Params(t *testing.T) {
	s := string(InstallPs1)
	// Windows PowerShell 5.1 reads a file without a BOM as ANSI: install.ps1 stays ASCII.
	for i, c := range s {
		if c > 0x7e || (c < 0x20 && c != '\n' && c != '\r' && c != '\t') {
			t.Fatalf("install.ps1 has the character %q at byte %d: keep it ASCII", c, i)
		}
	}
	for _, p := range []string{"[string]$Base", "[string]$Relay", "[string]$Pair", "[switch]$Service", "[switch]$SkipInstall", "[switch]$DryRun"} {
		if !strings.Contains(s, p) {
			t.Errorf("install.ps1 has no %s", p)
		}
	}
	if strings.Count(s, "{") != strings.Count(s, "}") || strings.Count(s, "(") != strings.Count(s, ")") {
		t.Error("install.ps1: unbalanced braces or parentheses")
	}
}

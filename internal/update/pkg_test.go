package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// fakeRunner records commands and answers them; it runs nothing.
type fakeRunner struct {
	mu     sync.Mutex
	calls  []Command
	answer func(c Command) ([]string, error) // nil: no output, success
}

func (f *fakeRunner) run(_ context.Context, c Command, line func(string)) error {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	answer := f.answer
	f.mu.Unlock()
	if answer == nil {
		return nil
	}
	out, err := answer(c)
	for _, l := range out {
		if line != nil {
			line(l)
		}
	}
	return err
}

func (f *fakeRunner) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		out = append(out, c.String())
	}
	return out
}

// exitErr is an exit status, like *exec.ExitError.
type exitErr int

func (e exitErr) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitErr) ExitCode() int { return int(e) }

func writeJSON(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBrewPlanFromInstall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Homebrew paths")
	}
	tmp := t.TempDir()
	getenv := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }

	// Formula: the prefix comes from the Cellar path, the tap from INSTALL_RECEIPT.json, brew from the prefix.
	prefix := filepath.Join(tmp, "brew")
	exe := touch(t, filepath.Join(prefix, "Cellar", "knoll", "0.2.90", "bin", "knoll"))
	brew := touch(t, filepath.Join(prefix, "bin", "brew"))
	writeJSON(t, filepath.Join(prefix, "Cellar", "knoll", "0.2.90", "INSTALL_RECEIPT.json"), `{"source":{"tap":"acme/tools","spec":"stable"}}`)
	p := Detect(Env{GOOS: "darwin", GOARCH: "arm64", Exe: exe, Service: "launchctl kickstart -k gui/501/homebrew.mxcl.knoll"})
	if p.Method != model.UpdateMethodHomebrew || p.Kind != KindBrewFormula || p.Brew != (BrewInstall{Prefix: prefix, Brew: brew, Tap: "acme/tools"}) {
		t.Fatalf("formula plan %+v", p)
	}
	if got := p.Command(""); got != "brew upgrade --formula acme/tools/knoll" {
		t.Fatalf("command %q", got)
	}
	if p.restart == "" || p.MethodLabel() != "Homebrew" {
		t.Fatalf("restart %q label %q", p.restart, p.MethodLabel())
	}

	// A receipt with a strange tap falls back to the default tap.
	writeJSON(t, filepath.Join(prefix, "Cellar", "knoll", "0.2.90", "INSTALL_RECEIPT.json"), `{"source":{"tap":"a b/../c"}}`)
	if p := Detect(Env{GOOS: "darwin", GOARCH: "arm64", Exe: exe}); p.Brew.Tap != DefaultTap {
		t.Fatalf("tap %q, want the default", p.Brew.Tap)
	}

	// Cask: HOMEBREW_PREFIX names a prefix whose Caskroom keeps the appdir of the app.
	cprefix := filepath.Join(tmp, "caskbrew")
	writeJSON(t, filepath.Join(cprefix, "Caskroom", "knoll", ".metadata", "INSTALL_RECEIPT.json"), `{"source":{"tap":"knoll-test/knoll"}}`)
	appdir := filepath.Join(tmp, "apps")
	writeJSON(t, filepath.Join(cprefix, "Caskroom", "knoll", ".metadata", "config.json"), `{"default":{"appdir":"`+appdir+`"}}`)
	app := touch(t, filepath.Join(appdir, "Knoll.app", "Contents", "MacOS", "Knoll"))
	env := Env{GOOS: "darwin", GOARCH: "arm64", Exe: app, Desktop: true, Getenv: getenv(map[string]string{"HOMEBREW_PREFIX": cprefix}), BrewPrefixes: []string{filepath.Join(tmp, "none")}}
	p = Detect(env)
	if p.Kind != KindBrewCask || p.Target != filepath.Join(appdir, "Knoll.app") || p.Brew.Prefix != cprefix || p.Brew.Tap != "knoll-test/knoll" {
		t.Fatalf("cask plan %+v", p)
	}
	if got := p.Command(""); got != "brew upgrade --cask knoll-test/knoll/knoll" {
		t.Fatalf("cask command %q", got)
	}

	// The same cask record does not claim a Knoll.app in another Applications folder.
	other := touch(t, filepath.Join(tmp, "Applications", "Knoll.app", "Contents", "MacOS", "Knoll"))
	env.Exe = other
	if p := Detect(env); p.Kind == KindBrewCask {
		t.Fatalf("an app outside the appdir of the cask is a cask: %+v", p)
	}
}

func TestBrewCommandsAndEnv(t *testing.T) {
	environ := []string{"PATH=/usr/bin", "HOMEBREW_NO_AUTO_UPDATE=1", "HOMEBREW_GITHUB_API_TOKEN=old", "NONINTERACTIVE=0", "HOME=/Users/u"}
	formula := Plan{Method: model.UpdateMethodHomebrew, Kind: KindBrewFormula, Brew: BrewInstall{Prefix: "/p", Brew: "/p/bin/brew", Tap: "knoll-test/knoll"}}
	cask := formula
	cask.Kind = KindBrewCask

	env := brewEnv(environ, "ghp_token")
	update, upgrade := brewCommands(formula, env)
	if update.String() != "/p/bin/brew update --quiet" || upgrade.String() != "/p/bin/brew upgrade --formula knoll-test/knoll/knoll" {
		t.Fatalf("formula commands %q, %q", update, upgrade)
	}
	if _, upgrade := brewCommands(cask, env); upgrade.String() != "/p/bin/brew upgrade --cask knoll-test/knoll/knoll" {
		t.Fatalf("cask command %q", upgrade)
	}
	if !slices.Equal(env, []string{"PATH=/usr/bin", "HOME=/Users/u", "NONINTERACTIVE=1", "HOMEBREW_NO_ENV_HINTS=1", "HOMEBREW_GITHUB_API_TOKEN=ghp_token"}) {
		t.Fatalf("env with a token: %q", env)
	}
	if strings.Contains(strings.Join(upgrade.Args, " "), "ghp_token") {
		t.Fatal("the token is in the arguments")
	}
	// Without a token of its own, the token of the environment stays.
	env = brewEnv(environ, "")
	if !slices.Contains(env, "HOMEBREW_GITHUB_API_TOKEN=old") || slices.ContainsFunc(env, func(s string) bool { return strings.HasPrefix(s, "HOMEBREW_NO_AUTO_UPDATE=") }) {
		t.Fatalf("env without a token: %q", env)
	}
}

func TestParseBrewOutput(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "brew-upgrade-formula.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var percents []float64
	installAt := -1
	for i, line := range strings.Split(string(b), "\n") {
		pct, inst := parseBrewLine(line)
		if inst && installAt < 0 {
			installAt = i
		}
		if pct >= 0 {
			percents = append(percents, pct)
		}
	}
	if !slices.Equal(percents, []float64{0, 4.6, 21.3, 59, 100}) {
		t.Fatalf("percents %v", percents)
	}
	if installAt != 10 {
		t.Fatalf("install starts at line %d, want 10 (==> Upgrading mburakdonmez/knoll/knoll)", installAt)
	}
	// Real output of brew 7 (an isolated Homebrew, a local tap): no progress bar, the install starts at "==> Upgrading <name>".
	b, err = os.ReadFile(filepath.Join("testdata", "brew7-upgrade-formula.txt"))
	if err != nil {
		t.Fatal(err)
	}
	installAt = -1
	for i, line := range strings.Split(string(b), "\n") {
		pct, inst := parseBrewLine(line)
		if pct >= 0 {
			t.Errorf("brew 7 line %q: percent %v", line, pct)
		}
		if inst && installAt < 0 {
			installAt = i
		}
	}
	if installAt != 13 {
		t.Fatalf("brew 7: install starts at line %d, want 13", installAt)
	}
	for _, line := range []string{"==> Upgrading 1 outdated package:", "100% sure", "Warning: 50% of something else"} {
		if pct, inst := parseBrewLine(line); inst || (line == "==> Upgrading 1 outdated package:" && pct >= 0) {
			t.Errorf("%q: percent %v installing %v", line, pct, inst)
		}
	}
	// The \r of a curl bar ends a line too.
	var lines []string
	for data := []byte("##   12.5%\r####  50.0%\r"); len(data) > 0; {
		n, tok, _ := splitLines(data, true)
		lines = append(lines, string(tok))
		data = data[n:]
	}
	if !slices.Equal(lines, []string{"##   12.5%", "####  50.0%"}) {
		t.Fatalf("split %q", lines)
	}
}

func brewFixture(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "brew-upgrade-formula.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func TestBrewUpgradeRun(t *testing.T) {
	p := Plan{Method: model.UpdateMethodHomebrew, Kind: KindBrewFormula, Brew: BrewInstall{Prefix: "/p", Brew: "/p/bin/brew", Tap: DefaultTap}}
	v := Version{Minor: 2, Patch: 91}
	version := "knoll version v0.2.91"
	fr := &fakeRunner{answer: func(c Command) ([]string, error) {
		switch {
		case slices.Contains(c.Args, "upgrade"):
			return brewFixture(t), nil
		case slices.Contains(c.Args, "--version"):
			return []string{version}, nil
		}
		return nil, nil
	}}
	type step struct {
		id  string
		pct float64
	}
	var steps []step
	r := PkgRun{Run: fr.run, Environ: []string{"PATH=/usr/bin"}, Step: func(id string, pct float64) { steps = append(steps, step{id, pct}) }}
	if _, err := r.Brew(context.Background(), p, v); err != nil {
		t.Fatal(err)
	}
	want := []string{"/p/bin/brew update --quiet", "/p/bin/brew upgrade --formula mburakdonmez/knoll/knoll", "/p/opt/knoll/bin/knoll --version"}
	if got := fr.commands(); !slices.Equal(got, want) {
		t.Fatalf("commands %q", got)
	}
	var ids []string
	for _, s := range steps {
		if len(ids) == 0 || ids[len(ids)-1] != s.id {
			ids = append(ids, s.id)
		}
	}
	if !slices.Equal(ids, []string{StepBrewUpdate, StepDownload, StepInstall, StepVerify}) {
		t.Fatalf("steps %+v", steps)
	}
	if !slices.Contains(steps, step{StepDownload, 59}) {
		t.Fatalf("no download percent in %+v", steps)
	}

	// The tap had no new version: brew succeeds, the version check fails.
	version = "knoll version v0.2.90"
	if _, err := r.Brew(context.Background(), p, v); err == nil || !strings.Contains(err.Error(), "may not have v0.2.91") {
		t.Fatalf("old version after upgrade: %v", err)
	}

	// A failed upgrade keeps the last 40 lines of the output in the error.
	fr.answer = func(c Command) ([]string, error) {
		if slices.Contains(c.Args, "upgrade") {
			var out []string
			for i := range 60 {
				out = append(out, fmt.Sprintf("line %d", i))
			}
			return append(out, "Error: Download failed: HTTP 404"), exitErr(1)
		}
		return nil, nil
	}
	_, err := r.Brew(context.Background(), p, v)
	if err == nil || !strings.Contains(err.Error(), "Error: Download failed: HTTP 404") || strings.Contains(err.Error(), "line 20\n") || !strings.Contains(err.Error(), "line 59") {
		t.Fatalf("error %v", err)
	}

	// No brew at all.
	p.Brew.Brew = ""
	if _, err := r.Brew(context.Background(), p, v); err == nil || !strings.Contains(err.Error(), "brew upgrade --formula") {
		t.Fatalf("without brew: %v", err)
	}
}

// A cask upgrade never starts anything inside the new app: it checks the download, the signature and
// Info.plist by reading files, then removes the quarantine of the path brew reports, in this order.
func TestBrewCaskUpgradeOrder(t *testing.T) {
	dmg := filepath.Join(t.TempDir(), "Knoll-0.2.91-macos-universal.dmg")
	os.WriteFile(dmg, []byte("dmg bytes"), 0o644)
	sum := sha256.Sum256([]byte("dmg bytes"))
	p := Plan{Method: model.UpdateMethodHomebrew, Kind: KindBrewCask, Target: "/A/Knoll.app", Brew: BrewInstall{Prefix: "/p", Brew: "/p/bin/brew", Tap: "knoll-test/knoll"}}
	v := Version{Minor: 2, Patch: 91}
	run := func(help string, plist map[string]string) *fakeRunner {
		return &fakeRunner{answer: func(c Command) ([]string, error) {
			switch {
			case slices.Equal(c.Args, []string{"upgrade", "--help"}):
				return []string{help}, nil
			case slices.Contains(c.Args, "upgrade"):
				return []string{"==> Upgrading knoll-test/knoll/knoll", "==> Moving App 'Knoll.app' to '/private/A/Knoll.app'"}, nil
			case slices.Contains(c.Args, "--cache"):
				return []string{dmg}, nil
			case c.Path == "/usr/bin/plutil":
				return []string{plist[c.Args[1]]}, nil
			}
			return nil, nil
		}}
	}
	good := map[string]string{"CFBundleShortVersionString": "0.2.91", "NSHumanReadableCopyright": "Knoll v0.2.91"}
	plist := "/private/A/Knoll.app/Contents/Info.plist"
	fr := run("Usage: brew upgrade [options]", good)
	if app, err := (PkgRun{Run: fr.run, Environ: []string{}, Sum: hex.EncodeToString(sum[:])}).Brew(context.Background(), p, v); err != nil || app != "/private/A/Knoll.app" {
		t.Fatal(err)
	}
	want := []string{
		"/p/bin/brew upgrade --help",
		"/p/bin/brew update --quiet",
		"/p/bin/brew info --json=v2 --cask knoll-test/knoll/knoll",
		"/p/bin/brew upgrade --cask knoll-test/knoll/knoll",
		"/p/bin/brew --cache --cask knoll-test/knoll/knoll",
		"/usr/bin/codesign --verify --strict /private/A/Knoll.app",
		"/usr/bin/plutil -extract CFBundleShortVersionString raw -o - " + plist,
		"/usr/bin/plutil -extract NSHumanReadableCopyright raw -o - " + plist,
		"/usr/bin/xattr -dr com.apple.quarantine /private/A/Knoll.app",
	}
	if got := fr.commands(); !slices.Equal(got, want) {
		t.Fatalf("commands\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// A brew with --no-quarantine gets the flag, and Knoll does not run xattr.
	fr = run("      --no-quarantine   Disable quarantining of downloads", good)
	if _, err := (PkgRun{Run: fr.run, Environ: []string{}, Sum: hex.EncodeToString(sum[:])}).Brew(context.Background(), p, v); err != nil {
		t.Fatal(err)
	}
	got := fr.commands()
	if !slices.Contains(got, "/p/bin/brew upgrade --cask --no-quarantine knoll-test/knoll/knoll") || slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, "/usr/bin/xattr") }) {
		t.Fatalf("with --no-quarantine: %q", got)
	}

	// A download that does not match the signed SHA256SUMS, or another version in Info.plist: no quarantine removal.
	for name, c := range map[string]struct {
		sum   string
		plist map[string]string
	}{
		"checksum": {strings.Repeat("ab", 32), good},
		"version":  {hex.EncodeToString(sum[:]), map[string]string{"CFBundleShortVersionString": "0.2.90", "NSHumanReadableCopyright": "Knoll v0.2.90"}},
	} {
		fr = run("", c.plist)
		_, err := (PkgRun{Run: fr.run, Environ: []string{}, Sum: c.sum}).Brew(context.Background(), p, v)
		if err == nil || slices.ContainsFunc(fr.commands(), func(s string) bool { return strings.HasPrefix(s, "/usr/bin/xattr") }) {
			t.Fatalf("%s: err %v, commands %q", name, err, fr.commands())
		}
	}
	for _, c := range fr.commands() {
		if strings.Contains(c, "/Contents/MacOS/") || strings.Contains(c, "/Contents/Resources/bin/") {
			t.Fatalf("ran a program of the new app: %s", c)
		}
	}
}

func TestChooseDebAccess(t *testing.T) {
	full := DebSystem{Helper: "/usr/lib/knoll/knoll-update-helper", Pkexec: "/usr/bin/pkexec", Pkcheck: "/usr/bin/pkcheck", Sudo: "/usr/bin/sudo", PID: 42}
	ready := DebSystem{RootHelper: true}
	silent := func() DebSystem { s := full; s.SetupSilent = true; return s }()
	prompt := func() DebSystem { s := full; s.SetupPrompt = true; return s }()
	cases := []struct {
		name      string
		sys       DebSystem
		pkcheckOK bool
		sudoOK    bool
		prompt    bool
		way       string
		cmd       string
		setup     bool // RootSetup: Status shows Set up root access
	}{
		{"root helper", ready, false, false, false, DebRootHelper, "", false},
		{"root helper before the polkit rule", func() DebSystem { s := full; s.RootHelper = true; return s }(), true, true, true, DebRootHelper, "", false},
		{"silent setup first", silent, true, true, false, DebSetup, "", false},
		{"polkit rule of an old package", full, true, true, true, DebPasswordless, "/usr/bin/pkexec --disable-internal-agent /usr/lib/knoll/knoll-update-helper /d/w.deb", false},
		{"polkit rule in auto mode", full, true, false, false, DebPasswordless, "/usr/bin/pkexec --disable-internal-agent /usr/lib/knoll/knoll-update-helper /d/w.deb", false},
		{"sudo rule of an old package", full, false, true, true, DebSudo, "/usr/bin/sudo -n /usr/lib/knoll/knoll-update-helper /d/w.deb", false},
		{"one-time setup with a prompt", prompt, false, false, true, DebSetup, "", true},
		{"auto mode never asks", prompt, false, false, false, DebManual, "", true},
		{"nothing works", full, false, false, true, DebManual, "", true},
		{"no helper: dpkg with sudo", DebSystem{Pkexec: "/usr/bin/pkexec", Pkcheck: "/usr/bin/pkcheck", Sudo: "/usr/bin/sudo"}, true, true, false, DebSudo, "/usr/bin/sudo -n /usr/bin/dpkg -i /d/w.deb", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fr := &fakeRunner{answer: func(cmd Command) ([]string, error) {
				switch {
				case strings.HasSuffix(cmd.Path, "pkcheck"):
					if !slices.Equal(cmd.Args, []string{"--action-id", "org.knoll.update", "--process", "42"}) && cmd.Args[3] != "0" {
						t.Errorf("pkcheck %q", cmd.Args)
					}
					if c.pkcheckOK {
						return nil, nil
					}
					return []string{"polkit\\.retains_authorization_after_challenge=1"}, exitErr(2)
				case strings.HasSuffix(cmd.Path, "sudo"):
					if c.sudoOK {
						return nil, nil
					}
					return []string{"sudo: a password is required"}, exitErr(1)
				}
				t.Errorf("unexpected command %s", cmd)
				return nil, nil
			}}
			a := ChooseDebAccess(context.Background(), fr.run, c.sys, c.prompt)
			if a.Way != c.way || a.Command("/d/w.deb").String() != c.cmd && c.cmd != "" || a.RootSetup() != c.setup {
				t.Fatalf("got %s %q setup=%v, want %s %q %v", a.Way, a.Command("/d/w.deb"), a.RootSetup(), c.way, c.cmd, c.setup)
			}
			for _, cmd := range fr.commands() {
				if strings.Contains(cmd, "dpkg -i /") || strings.Contains(cmd, "/d/w.deb") {
					t.Fatalf("choosing ran the install: %s", cmd)
				}
			}
		})
	}
}

// pkgSetup is a manager of a homebrew or deb install of v0.2.90 and a repo with v0.2.91.
// Its updater runs in this process with the fake runner.
type pkgSetup struct {
	home string
	repo *fakeRepo
	run  *fakeRunner
	plan Plan
	root *Root

	mu       sync.Mutex
	sys      DebSystem
	launches []Launch // server restarts and app starts
}

func newPkgSetup(t *testing.T, plan Plan) *pkgSetup {
	t.Helper()
	plan.GOOS, plan.GOARCH = "darwin", "arm64"
	if plan.Kind == KindDeb {
		plan.GOOS, plan.GOARCH = "linux", "amd64"
	}
	if plan.Kind == KindBrewFormula {
		plan.Brew.Prefix = t.TempDir() // the updater keeps a copy of the formula's knoll
		bin := plan.Brew.FormulaBin()
		os.MkdirAll(filepath.Dir(bin), 0o755)
		os.WriteFile(bin, []byte("the old knoll"), 0o755)
	}
	if plan.Kind == KindBrewCask {
		plan.Target = filepath.Join(t.TempDir(), "Knoll.app")
	}
	s := &pkgSetup{home: t.TempDir(), repo: newFakeRepo(t), plan: plan, root: noRoot(t)}
	s.run = &fakeRunner{answer: func(c Command) ([]string, error) {
		if slices.Contains(c.Args, "--version") {
			return []string{"knoll version v0.2.91"}, nil
		}
		return nil, nil
	}}
	s.repo.add(&fakeRelease{tag: "v0.2.91", files: map[string][]byte{plan.Asset(Version{Minor: 2, Patch: 91}): []byte("the release file")}})
	return s
}

func (s *pkgSetup) setSys(sys DebSystem) {
	s.mu.Lock()
	s.sys = sys
	s.mu.Unlock()
}

func (s *pkgSetup) debSys() DebSystem {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sys
}

func (s *pkgSetup) launch(l Launch) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.launches = append(s.launches, l)
}

func (s *pkgSetup) launched() []Launch {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.launches)
}

// health: the new version answers once something started it.
func (s *pkgSetup) health(context.Context) (string, error) {
	opened := slices.ContainsFunc(s.run.commands(), func(c string) bool { return strings.HasPrefix(c, "/usr/bin/open") })
	if len(s.launched()) > 0 || opened {
		return "v0.2.91", nil
	}
	return "v0.2.90", nil
}

func (s *pkgSetup) config() Config {
	return Config{
		Home: s.home, Version: "v0.2.90", Plan: s.plan, Args: []string{"serve"},
		FirstCheck: 5 * time.Millisecond, Interval: 5 * time.Millisecond,
		NewSource: func(Settings) *Source { return s.repo.source() },
		Run:       s.run.run, Environ: []string{"PATH=/usr/bin"},
		DebSystem: s.debSys,
		Root:      s.root,
		StartUpdater: inProcess(s.home, func() UpdaterSys {
			sys := fakeSys(s.run.run, s.health)
			sys.Start = func(l Launch) (int, error) { s.launch(l); return 0, nil }
			sys.DebSystem = s.debSys
			sys.Root = s.root
			return sys
		}),
	}
}

// waitRun waits until the newest run ends and returns it.
func (s *pkgSetup) waitRun(t *testing.T) *RunFile {
	t.Helper()
	var f *RunFile
	waitFor(t, "the end of the run", func() bool {
		runs := ListRuns(s.home)
		if len(runs) == 0 || runs[0].Run.State == model.UpdateRunRunning {
			return false
		}
		f = runs[0]
		return true
	})
	return f
}

var formulaPlan = Plan{Method: model.UpdateMethodHomebrew, Kind: KindBrewFormula, Target: "/p/Cellar/knoll/0.2.90/bin/knoll",
	Brew: BrewInstall{Prefix: "/p", Brew: "/p/bin/brew", Tap: "knoll-test/knoll"}}

func TestHomebrewApplyRestartsIntoTheFormula(t *testing.T) {
	s := newPkgSetup(t, formulaPlan)
	cfg := s.config()
	cfg.FirstCheck = time.Hour
	cfg.Restart = s.launch
	m := New(cfg)
	defer m.Close()
	st, err := m.Apply(context.Background())
	if err != nil {
		t.Fatalf("apply on Homebrew: %v", err)
	}
	if st.Method != model.UpdateMethodHomebrew || st.MethodLabel != "Homebrew" || st.Command != "brew upgrade --formula knoll-test/knoll/knoll" {
		t.Fatalf("status %+v", st)
	}
	f := s.waitRun(t)
	if f.Run.State != model.UpdateRunSucceeded {
		t.Fatalf("run %+v; commands %q", f.Run, s.run.commands())
	}
	bin := s.plan.Brew.FormulaBin()
	if l := s.launched(); len(l) != 1 || l[0].Path != bin || !slices.Equal(l[0].Args, []string{"serve"}) {
		t.Fatalf("launch %+v", l)
	}
	if f.Request.BrewSum == "" {
		t.Fatal("no SHA-256 of the formula archive in the request")
	}
	want := []string{"/p/bin/brew update --quiet", "/p/bin/brew info --json=v2 --formula knoll-test/knoll/knoll",
		"/p/bin/brew upgrade --formula knoll-test/knoll/knoll", bin + " --version"}
	if got := s.run.commands(); !slices.Equal(got, want) {
		t.Fatalf("commands %q", got)
	}
}

// A remote upgrade of a Homebrew formula is one job that runs brew; then the node restarts into the formula.
func TestHomebrewRemoteUpgradeIsOneJob(t *testing.T) {
	s := newPkgSetup(t, formulaPlan)
	q := jobs.New("n1")
	defer q.Close()
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs = time.Hour, q
	cfg.Restart = s.launch
	m := New(cfg)
	defer m.Close()
	res, err := m.Upgrade(context.Background(), Request{By: ByNode})
	if err != nil || res.Job == nil || res.Job.Title != "Update Knoll to 0.2.91" {
		t.Fatalf("upgrade: %v %+v", err, res)
	}
	waitFor(t, "the end of the job", func() bool { j, _ := q.Get(res.Job.ID); return j.State == model.JobDone })
	if l := s.launched(); len(l) != 1 || l[0].Path != s.plan.Brew.FormulaBin() {
		t.Fatalf("launch %+v", l)
	}
	if f, _ := ReadRun(s.home, res.Job.ID); f == nil || f.Run.State != model.UpdateRunSucceeded {
		t.Fatalf("the run file has the id of the job: %+v", f)
	}
}

// A formula server that does not answer after the upgrade: brew removed the old keg (the
// target), so the updater puts the old binary into the new keg and starts it from the opt link.
func TestHomebrewFormulaRollbackStartsTheOptLink(t *testing.T) {
	s := newPkgSetup(t, formulaPlan)
	bin := s.plan.Brew.FormulaBin()
	s.run.answer = func(c Command) ([]string, error) {
		if slices.Contains(c.Args, "upgrade") {
			return nil, os.WriteFile(bin, []byte("the new knoll"), 0o755)
		}
		if slices.Contains(c.Args, "--version") {
			return []string{"knoll version v0.2.91"}, nil
		}
		return nil, nil
	}
	r := NewRequest(s.plan, s.home, NewRunID(), Version{Minor: 2, Patch: 90}, Version{Minor: 2, Patch: 91})
	r.Start, r.PID, r.Args = StartServer, 4242, []string{"serve"}
	r.HealthTimeout = 300 * time.Millisecond
	sys := fakeSys(s.run.run, func(context.Context) (string, error) {
		if len(s.launched()) > 0 {
			return "v0.2.90", nil // the old version, started by the rollback
		}
		return "", errors.New("connection refused")
	})
	sys.Start = func(l Launch) (int, error) { s.launch(l); return 0, nil }
	u := &Updater{Home: s.home, Req: r, Sys: sys}
	u.Run(context.Background())
	f, _ := ReadRun(s.home, r.ID)
	if f == nil || f.Run.State != model.UpdateRunRolledBack {
		t.Fatalf("run %+v", f)
	}
	if l := s.launched(); len(l) != 1 || l[0].Path != bin || !slices.Equal(l[0].Args, []string{"serve"}) {
		t.Fatalf("launch %+v, want %s", l, bin)
	}
	if b, _ := os.ReadFile(bin); string(b) != "the old knoll" {
		t.Fatalf("after the rollback the formula has %q", b)
	}
}

func TestHomebrewNeedsSignedSums(t *testing.T) {
	s := newPkgSetup(t, formulaPlan)
	rel := s.repo.find("v0.2.91")
	rel.sig = []byte("bm90IGEgc2lnbmF0dXJl\n")
	cfg := s.config()
	cfg.FirstCheck = time.Hour
	m := New(cfg)
	defer m.Close()
	m.Apply(context.Background())
	waitFor(t, "the error", func() bool { return m.Status().State == model.UpdateError })
	if st := m.Status(); !strings.Contains(st.Error, "signature") {
		t.Fatalf("error %q", st.Error)
	}
	if got := s.run.commands(); len(got) != 0 || len(ListRuns(s.home)) != 0 {
		t.Fatalf("brew ran without a signed SHA256SUMS: %q", got)
	}

	// A signed SHA256SUMS that does not list the formula file does not run brew either.
	s2 := newPkgSetup(t, formulaPlan)
	s2.repo.releases = nil // replace v0.2.91 by one without the darwin archive
	s2.repo.add(&fakeRelease{tag: "v0.2.91", files: map[string][]byte{"knoll_0.2.91_linux_amd64.tar.gz": []byte("x")}})
	cfg = s2.config()
	cfg.FirstCheck = time.Hour
	m2 := New(cfg)
	defer m2.Close()
	m2.Apply(context.Background())
	waitFor(t, "the error", func() bool { return m2.Status().State == model.UpdateError })
	if st := m2.Status(); !strings.Contains(st.Error, "knoll_0.2.91_darwin_arm64.tar.gz") || len(s2.run.commands()) != 0 {
		t.Fatalf("error %q, commands %q", st.Error, s2.run.commands())
	}
}

// The desktop app of a cask stages the request, starts the updater and quits; the updater
// copies the app, runs brew, checks the files, removes the quarantine and opens the app.
func TestDesktopCaskRunsTheUpdaterAndQuits(t *testing.T) {
	cask := Plan{Method: model.UpdateMethodHomebrew, Kind: KindBrewCask, Brew: BrewInstall{Prefix: "/p", Brew: "/p/bin/brew", Tap: "knoll-test/knoll"}}
	dmg := filepath.Join(t.TempDir(), "Knoll-0.2.91-macos-universal.dmg")
	os.WriteFile(dmg, []byte("the release file"), 0o644)
	caskAnswer := func(c Command) ([]string, error) {
		switch {
		case slices.Contains(c.Args, "--cache"):
			return []string{dmg}, nil
		case c.Path == "/usr/bin/plutil" && c.Args[1] == "CFBundleShortVersionString":
			return []string{"0.2.91"}, nil
		case c.Path == "/usr/bin/plutil":
			return []string{"Knoll v0.2.91"}, nil
		}
		return nil, nil
	}
	s := newPkgSetup(t, cask)
	s.run.answer = caskAnswer
	cfg := s.config()
	cfg.FirstCheck = time.Hour
	cfg.Desktop = true
	quit := make(chan struct{})
	cfg.Quit = func() { close(quit) }
	cfg.StartUpdater = inProcess(s.home, func() UpdaterSys {
		sys := fakeSys(s.run.run, s.health)
		sys.WaitPID = func(int, time.Duration) bool { <-quit; return true } // the app quits first
		return sys
	})
	m := New(cfg)
	defer m.Close()
	if _, err := m.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-quit:
	case <-time.After(10 * time.Second):
		t.Fatalf("the app did not quit; status %+v", m.Status())
	}
	f := s.waitRun(t)
	r := f.Request
	if r.Start != StartApp || !r.Relaunch || r.PID != os.Getpid() || r.BrewSum != sha256Hex([]byte("the release file")) || !r.Window ||
		r.Launch == nil || r.Launch.Path != "/usr/bin/open" || !slices.Equal(r.Launch.Args, []string{s.plan.Target}) {
		t.Fatalf("request %+v", r)
	}
	if f.Run.State != model.UpdateRunSucceeded {
		t.Fatalf("run %+v; commands %q", f.Run, s.run.commands())
	}
	got := s.run.commands()
	if !strings.HasPrefix(got[0], "/usr/bin/ditto "+s.plan.Target+" ") || got[len(got)-1] != "/usr/bin/open "+s.plan.Target ||
		!slices.Contains(got, "/p/bin/brew upgrade --cask knoll-test/knoll/knoll") {
		t.Fatalf("commands %q", got)
	}

	// Auto mode: the download (signature check) runs at once, the updater starts at quit and does not open the app.
	s = newPkgSetup(t, cask)
	s.run.answer = caskAnswer
	SaveSettings(s.home, model.UpdateModeAuto, "", nil)
	cfg = s.config()
	cfg.Desktop = true
	cfg.Quit = func() { t.Error("auto mode quit the app") }
	m = New(cfg)
	defer m.Close()
	ctx, cancel := context.WithCancel(context.Background())
	go m.Run(ctx)
	waitFor(t, "ready", func() bool { return m.Status().State == model.UpdateReady })
	cancel()
	if len(ListRuns(s.home)) != 0 {
		t.Fatal("the updater started before quit")
	}
	m.AtQuit()()
	f = s.waitRun(t)
	if f.Request.Relaunch || f.Run.State != model.UpdateRunSucceeded || f.Run.Result != "Installed v0.2.91: it starts the next time you open Knoll" {
		t.Fatalf("at quit: %+v %+v", f.Request, f.Run)
	}
	if slices.ContainsFunc(s.run.commands(), func(c string) bool { return strings.HasPrefix(c, "/usr/bin/open") }) {
		t.Fatalf("the app opened after an install at quit: %q", s.run.commands())
	}
}

var debTestPlan = Plan{Method: model.UpdateMethodDeb, Kind: KindDeb, Target: "/usr/bin/knoll-desktop"}

// debHelper is a root helper for the .deb tests: it records deb.install, and fails it with fail.
type debHelper struct {
	sock string
	mu   sync.Mutex
	debs []string
	fail error
}

func (h *debHelper) serve(t *testing.T) {
	serveRoot(t, &roothelper.Config{Socket: h.sock, Service: "knoll-root.service", Exe: "/x/knoll-root"}, roothelper.Handlers{
		roothelper.OpDebInstall: func(_ context.Context, c *roothelper.Call) (any, error) {
			var a roothelper.DebArgs
			if err := c.Decode(&a); err != nil {
				return nil, err
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			h.debs = append(h.debs, a.Deb)
			return nil, h.fail
		},
	})
}

func (h *debHelper) installed() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.debs)
}

// With the root helper, the .deb installs without pkexec, sudo or a password.
func TestDebApplyInstallsWithTheRootHelper(t *testing.T) {
	s := newPkgSetup(t, debTestPlan)
	h := &debHelper{sock: rootSocket(t)}
	h.serve(t)
	s.root.Client = &roothelper.Client{Path: h.sock}
	s.setSys(DebSystem{Helper: "/usr/lib/knoll/knoll-update-helper", Pkexec: "/usr/bin/pkexec", Pkcheck: "/usr/bin/pkcheck", Sudo: "/usr/bin/sudo", RootHelper: true})
	cfg := s.config()
	cfg.FirstCheck = time.Hour
	cfg.Desktop = true
	cfg.Quit = func() {}
	m := New(cfg)
	defer m.Close()
	if st, _ := m.Check(context.Background()); st.RootSetup || st.MethodLabel != "Debian package" || st.RootHelper == nil || st.RootHelper.State != model.RootHelperReady {
		t.Fatalf("after check %+v", st)
	}
	if _, err := m.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f := s.waitRun(t); f.Run.State != model.UpdateRunSucceeded {
		t.Fatalf("run %+v; commands %q", f.Run, s.run.commands())
	}
	if l := s.launched(); len(l) != 1 || l[0].Path != "/usr/bin/knoll-desktop" {
		t.Fatalf("launch %+v", l)
	}
	deb := filepath.Join(s.home, "updates", "0.2.91", "knoll_0.2.91_amd64.deb")
	if got := h.installed(); !slices.Equal(got, []string{deb}) {
		t.Fatalf("deb.install %q", got)
	}
	if got := s.run.commands(); !slices.Equal(got, []string{"/usr/bin/knoll --version"}) {
		t.Fatalf("commands %q: no pkexec, sudo or pkcheck with the root helper", got)
	}
	// The helper finds the signed SHA256SUMS next to the .deb.
	sums, err1 := os.ReadFile(filepath.Join(filepath.Dir(deb), "SHA256SUMS"))
	sig, err2 := os.ReadFile(filepath.Join(filepath.Dir(deb), "SHA256SUMS.sig"))
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if _, err := VerifySums(sums, sig, s.repo.source().Keys); err != nil {
		t.Fatal(err)
	}
}

// Without the helper, Update now sets it up once (one prompt), then installs through it. Auto mode never
// asks: the update waits, and the status asks for the setup of root access.
func TestDebRootSetupOnceAndFallbacks(t *testing.T) {
	s := newPkgSetup(t, debTestPlan)
	h := &debHelper{sock: rootSocket(t)}
	s.root.Client = &roothelper.Client{Path: h.sock}
	setups := 0
	s.root.Setup = func(_ context.Context, o roothelper.SetupOptions) (string, error) {
		setups++
		if !o.Prompt {
			t.Errorf("Update now sets up with a prompt: %+v", o)
		}
		h.serve(t)
		s.setSys(DebSystem{RootHelper: true})
		return roothelper.SetupPkexec, nil
	}
	s.setSys(DebSystem{Pkexec: "/usr/bin/pkexec", Pkcheck: "/usr/bin/pkcheck", SetupPrompt: true})
	cfg := s.config()
	cfg.FirstCheck = time.Hour
	m := New(cfg)
	defer m.Close()
	if st, _ := m.Check(context.Background()); !st.RootSetup {
		t.Fatalf("no root_setup: %+v", st)
	}
	m.Apply(context.Background())
	waitFor(t, "the install", func() bool { return len(h.installed()) == 1 })
	if setups != 1 {
		t.Fatalf("%d setups", setups)
	}
	for _, c := range s.run.commands() {
		if strings.Contains(c, "pkexec") || strings.Contains(c, ".deb") {
			t.Fatalf("ran %s", c)
		}
	}

	// Auto mode never asks: with no passwordless way the .deb waits, and the status asks for the setup.
	s = newPkgSetup(t, debTestPlan)
	s.root.Setup = func(context.Context, roothelper.SetupOptions) (string, error) {
		t.Error("auto mode set up the root helper")
		return "", nil
	}
	s.setSys(DebSystem{Helper: "/h", Pkexec: "/usr/bin/pkexec", Pkcheck: "/usr/bin/pkcheck", Sudo: "/usr/bin/sudo", SetupPrompt: true})
	s.run.answer = func(c Command) ([]string, error) {
		if strings.HasSuffix(c.Path, "pkcheck") || strings.HasSuffix(c.Path, "sudo") {
			return nil, exitErr(1)
		}
		return nil, nil
	}
	SaveSettings(s.home, model.UpdateModeAuto, "", nil)
	cfg = s.config()
	m = New(cfg)
	defer m.Close()
	ctx, cancel := context.WithCancel(context.Background())
	go m.Run(ctx)
	waitFor(t, "the install attempt", func() bool {
		probes := 0
		for _, c := range s.run.commands() {
			if strings.HasPrefix(c, "/usr/bin/pkcheck") {
				probes++
			}
		}
		return probes >= 2 && m.Status().State == model.UpdateReady
	})
	cancel()
	time.Sleep(50 * time.Millisecond)
	st := m.Status()
	if !st.RootSetup || st.State != model.UpdateReady || len(ListRuns(s.home)) != 0 {
		t.Fatalf("auto mode without a way: %+v", st)
	}
	if err := m.manual(context.Background(), ByNode, false); err == nil || !err.(*ManualError).RootSetup {
		t.Fatalf("a remote upgrade: %v", err)
	}

	// A refusal of the helper is an error with its reason.
	s = newPkgSetup(t, debTestPlan)
	h = &debHelper{sock: rootSocket(t), fail: roothelper.Errorf(roothelper.CodeSignature, "the signature of SHA256SUMS does not verify")}
	h.serve(t)
	s.root.Client = &roothelper.Client{Path: h.sock}
	s.setSys(DebSystem{RootHelper: true})
	cfg = s.config()
	cfg.FirstCheck = time.Hour
	m = New(cfg)
	defer m.Close()
	m.Apply(context.Background())
	waitFor(t, "the error", func() bool { return m.Status().State == model.UpdateError })
	if st := m.Status(); !strings.Contains(st.Error, "signature of SHA256SUMS") || st.Run == nil || st.Run.State != model.UpdateRunFailed {
		t.Fatalf("error %q, run %+v", st.Error, st.Run)
	}
}

// Off mode with a Homebrew or .deb install makes no network call and runs no command.
func TestOffModeRunsNoCommand(t *testing.T) {
	for _, plan := range []Plan{formulaPlan, debTestPlan} {
		s := newPkgSetup(t, plan)
		s.setSys(DebSystem{Helper: "/h", Pkexec: "/usr/bin/pkexec", Pkcheck: "/usr/bin/pkcheck", Sudo: "/usr/bin/sudo"})
		SaveSettings(s.home, model.UpdateModeOff, "", nil)
		m := New(s.config())
		ctx, cancel := context.WithCancel(context.Background())
		go m.Run(ctx)
		time.Sleep(200 * time.Millisecond)
		st := m.Status()
		m.AtQuit()()
		cancel()
		m.Close()
		if n := s.repo.requests.Load(); n != 0 || len(s.run.commands()) != 0 {
			t.Fatalf("%s in off mode: %d requests, commands %q", plan.Method, n, s.run.commands())
		}
		if st.State != model.UpdateIdle {
			t.Fatalf("%s: %+v", plan.Method, st)
		}
	}
}

func TestRelaunchApp(t *testing.T) {
	env := []string{"PATH=/usr/bin", "KNOLL_HOME=/tmp/h", "HOMEBREW_PREFIX=/tmp/b", "SECRET=x"}
	if c := RelaunchApp("/A/Knoll.app", env); c.String() != "/usr/bin/open /A/Knoll.app" {
		t.Fatalf("normal relaunch %s", c)
	}
	c := RelaunchApp("/A/Knoll.app", append(env, "KNOLL_DESKTOP_TEST_HIDDEN=1"))
	want := "/usr/bin/open -n -g -j --env KNOLL_HOME=/tmp/h --env HOMEBREW_PREFIX=/tmp/b --env KNOLL_DESKTOP_TEST_HIDDEN=1 /A/Knoll.app"
	if c.String() != want {
		t.Fatalf("hidden relaunch %s", c)
	}
}

// The .deb ships a polkit action for the helper and a rule that lets local, active admins use it without a password.
// The package sets up the root helper at its first install (for the user of sudo or pkexec), refreshes
// it at each upgrade without a restart under the helper, removes it with the package, and ships no
// passwordless polkit rule any more.
func TestDebPackageRootHelper(t *testing.T) {
	dir := filepath.Join("..", "..", "desktop", "packaging", "linux")
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	nfpm := read("nfpm.yaml")
	for _, want := range []string{"postinstall: desktop/packaging/linux/postinst.sh", "preremove: desktop/packaging/linux/prerm.sh"} {
		if !strings.Contains(nfpm, want) {
			t.Errorf("nfpm.yaml has no %s", want)
		}
	}
	for _, gone := range []string{"knoll-update-helper", "polkit-1/rules.d", "org.knoll.update"} {
		if strings.Contains(nfpm, gone) {
			t.Errorf("nfpm.yaml still has %s", gone)
		}
	}
	post := read("postinst.sh")
	for _, want := range []string{"/usr/bin/knoll root-helper install --refresh", `uid="${SUDO_UID:-${PKEXEC_UID:-}}"`, `/usr/bin/knoll root-helper install --user "$uid"`} {
		if !strings.Contains(post, want) {
			t.Errorf("postinst has no %s", want)
		}
	}
	if !strings.Contains(read("prerm.sh"), `[ "$1" = remove ]`) {
		t.Error("prerm removes the helper on an upgrade too")
	}
}

// brewListed reads the installed version: a cask has one, a formula has its linked keg or its last install.
func TestBrewListed(t *testing.T) {
	cask := Plan{Kind: KindBrewCask, Brew: BrewInstall{Brew: "/p/bin/brew", Tap: "t/w"}}
	formula := Plan{Kind: KindBrewFormula, Brew: BrewInstall{Brew: "/p/bin/brew", Tap: "t/w"}}
	for _, c := range []struct {
		name string
		p    Plan
		out  string
		want string
	}{
		{"cask", cask, `{"casks":[{"version":"0.2.23","installed":"0.2.22"}]}`, "0.2.22"},
		{"cask not installed", cask, `{"casks":[{"version":"0.2.23","installed":null}]}`, ""},
		{"formula linked", formula, `{"formulae":[{"installed":[{"version":"0.2.22"},{"version":"0.2.23"}],"linked_keg":"0.2.22"}]}`, "0.2.22"},
		{"formula not linked", formula, `{"formulae":[{"installed":[{"version":"0.2.22"},{"version":"0.2.23"}],"linked_keg":null}]}`, "0.2.23"},
		{"no JSON", formula, `Error: no tap`, ""},
		{"cask JSON for a formula", formula, `{"casks":[{"installed":"0.2.22"}]}`, ""},
	} {
		fr := &fakeRunner{answer: func(Command) ([]string, error) { return []string{c.out}, nil }}
		got, err := brewListed(context.Background(), fr.run, c.p, nil)
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func TestBrewNote(t *testing.T) {
	for _, c := range []struct {
		listed string
		back   bool
		want   string
	}{
		{"0.2.23", true, "Homebrew lists v0.2.23, but Knoll is back on v0.2.22. When a newer version is out"},
		{"0.2.23", false, "Homebrew lists v0.2.23. When a newer version is out"},
		{"0.2.22", true, "Homebrew still lists v0.2.22. To try again"},
		{"", true, "Homebrew still lists v0.2.22. To try again"},
		{"0.2.0", true, "Homebrew lists v0.2.0. To try again"},
	} {
		if got := brewNote(c.listed, "0.2.22", "0.2.23", c.back); got != c.want {
			t.Errorf("%q %v: %q", c.listed, c.back, got)
		}
	}
}

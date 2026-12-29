package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

const testTap = "knoll-test/knoll"

// caskPrefix is a Homebrew prefix whose tap testTap has a Knoll cask; private: the cask downloads
// with the download strategy of a private repository.
func caskPrefix(t *testing.T, private bool) string {
	t.Helper()
	prefix := t.TempDir()
	dir := filepath.Join(prefix, "Library", "Taps", "knoll-test", "homebrew-knoll", "Casks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	url := `  url "https://example.test/Knoll.dmg"` + "\n"
	if private {
		url = `  url "https://api.github.com/repos/o/w/releases/assets/1",` + "\n      using: GitHubPrivateReleaseDownloadStrategy\n"
	}
	cask := "cask \"knoll\" do\n  version \"0.2.90\"\n" + url + "  app \"Knoll.app\"\nend\n"
	if err := os.WriteFile(filepath.Join(dir, "knoll.rb"), []byte(cask), 0o644); err != nil {
		t.Fatal(err)
	}
	return prefix
}

func casePlan(prefix, tap string) Plan {
	return Plan{Method: model.UpdateMethodHomebrew, Kind: KindBrewCask, Target: "/Applications/Knoll.app", GOOS: "darwin", GOARCH: "arm64",
		Detail: "Installed with Homebrew", Brew: BrewInstall{Prefix: prefix, Brew: "/p/bin/brew", Tap: tap}}
}

// A node or a relay host upgrades its cask like Update now in Settings. It refuses only when the app
// cannot start again or brew cannot download, and says why.
func TestUpgradeCaskManual(t *testing.T) {
	private, public := caskPrefix(t, true), caskPrefix(t, false)
	cmd := "brew upgrade --cask " + testTap + "/knoll"
	tests := []struct {
		name       string
		plan       Plan
		desktop    bool
		gui        bool
		token      string   // update_token
		environ    []string // nil: no token
		relay      bool
		want       string // a part of the refusal; "" when the upgrade runs
		needsToken bool
	}{
		{"token in the settings", casePlan(private, testTap), true, true, "ghp_node", nil, false, "", false},
		{"HOMEBREW_GITHUB_API_TOKEN", casePlan(private, testTap), true, true, "", []string{BrewTokenEnv + "=ghp_env"}, false, "", false},
		{"KNOLL_RELEASE_TOKEN", casePlan(private, testTap), true, true, "", []string{TokenEnv + "=ghp_env"}, false, "", false},
		{"public tap without a token", casePlan(public, testTap), true, true, "", nil, false, "", false},
		{"private tap without a token", casePlan(private, testTap), true, true, "", nil, false,
			"The Homebrew tap " + testTap + " downloads Knoll only with a GitHub token, and this Knoll has no GitHub token", true},
		{"default tap that Knoll does not find", casePlan(t.TempDir(), ""), true, true, "", nil, false, "downloads Knoll only with a GitHub token", true},
		{"no desktop login", casePlan(private, testTap), true, false, "ghp_node", nil, false, "Nobody is logged in to the desktop of that Mac", false},
		{"no brew", func() Plan { p := casePlan(private, testTap); p.Brew.Brew = ""; return p }(), true, true, "ghp_node", nil, false,
			"Knoll does not find the brew program", false},
		{"knoll serve in the app", casePlan(private, testTap), false, true, "ghp_node", nil, false, "part of the Knoll app", false},
		// The relay operator runs the same steps as a hub: the same refusals, the same upgrade.
		{"relay operator", casePlan(private, testTap), true, true, "ghp_node", nil, true, "", false},
		{"relay operator without a token", casePlan(private, testTap), true, true, "", nil, true, "downloads Knoll only with a GitHub token", true},
	}
	for _, tt := range tests {
		home := t.TempDir()
		if tt.token != "" {
			if err := SaveSettings(home, "", "", &tt.token); err != nil {
				t.Fatal(err)
			}
		}
		environ := append([]string{"PATH=/usr/bin"}, tt.environ...)
		m := New(Config{Home: home, Version: "v0.2.90", Plan: tt.plan, Desktop: tt.desktop, Environ: environ,
			GUILogin: func() bool { return tt.gui }})
		err := m.manual(context.Background(), caller(tt.relay), false)
		m.Close()
		if tt.want == "" {
			if err != nil {
				t.Errorf("%s: %v", tt.name, err)
			}
			continue
		}
		var me *ManualError
		if !errors.As(err, &me) || !strings.Contains(me.Msg, tt.want) || me.NeedsToken != tt.needsToken {
			t.Errorf("%s: %v (%+v)", tt.name, err, me)
			continue
		}
		wantCmd := cmd
		if tt.plan.Brew.Tap == "" {
			wantCmd = "brew upgrade --cask " + DefaultTap + "/knoll"
		}
		if d := me.ErrorDetail(); me.Command != wantCmd || d.Detail != model.DetailManualUpdate || d.NeedsToken != tt.needsToken {
			t.Errorf("%s: command %q, detail %+v", tt.name, me.Command, d)
		}
	}
}

// A remote upgrade of a cask is one app_update job with the steps of Update now: the app quits once
// the updater runs, brew upgrades the cask with the token of the node, the app starts again and answers.
func TestUpgradeCaskFromRemote(t *testing.T) {
	home := t.TempDir()
	token := "ghp_node"
	if err := SaveSettings(home, "", "", &token); err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(t.TempDir(), "Knoll.app")
	os.MkdirAll(filepath.Join(app, "Contents"), 0o755)
	plan := casePlan(caskPrefix(t, true), testTap)
	plan.Target = app
	v := Version{Minor: 2, Patch: 91}
	dmg := []byte("Knoll 0.2.91 dmg")
	cache := filepath.Join(t.TempDir(), "Knoll-0.2.91-macos-universal.dmg")
	os.WriteFile(cache, dmg, 0o644)
	repo := newFakeRepo(t)
	repo.add(&fakeRelease{tag: "v0.2.91", files: map[string][]byte{plan.Asset(v): dmg, plan.UpdaterAsset(v): cliArchive(t, "0.2.91")}})

	fr := &fakeRunner{answer: func(c Command) ([]string, error) {
		switch {
		case slices.Contains(c.Args, "--help"):
			return []string{"Usage: brew upgrade"}, nil
		case slices.Contains(c.Args, "upgrade"):
			return []string{"==> Upgrading " + testTap + "/knoll", "==> Moving App 'Knoll.app' to '" + app + "'"}, nil
		case slices.Contains(c.Args, "--cache"):
			return []string{cache}, nil
		case c.Path == "/usr/bin/plutil" && c.Args[1] == "CFBundleShortVersionString":
			return []string{"0.2.91"}, nil
		case c.Path == "/usr/bin/plutil":
			return []string{"Knoll v0.2.91"}, nil
		}
		return nil, nil
	}}
	var quits atomic.Int32
	q := jobs.New("n1")
	defer q.Close()
	m := New(Config{
		Home: home, Version: "v0.2.90", Plan: plan, Desktop: true, Jobs: q, FirstCheck: time.Hour,
		Quit:    func() { quits.Add(1) },
		Environ: []string{"PATH=/usr/bin"}, GUILogin: func() bool { return true },
		NewSource: func(Settings) *Source { return repo.source() },
		// The updater of `knoll update run`: it reads the token of the node from its settings.
		StartUpdater: func(exe, id string) error {
			f, err := ReadRun(home, id)
			if err != nil {
				return err
			}
			sys := fakeSys(fr.run, func(context.Context) (string, error) { return "v0.2.91", nil })
			// The app process ends after its Quit.
			sys.WaitPID = func(_ int, d time.Duration) bool {
				deadline := time.Now().Add(d)
				for quits.Load() == 0 && time.Now().Before(deadline) {
					time.Sleep(5 * time.Millisecond)
				}
				return quits.Load() > 0
			}
			s, _ := LoadSettings(home)
			u := &Updater{Home: home, Req: f.Request, Token: s.Token, Sys: sys, Exe: exe}
			go u.Run(context.Background())
			return nil
		},
	})
	defer m.Close()

	res, err := m.Upgrade(context.Background(), Request{By: ByNode})
	if err != nil || res.Job == nil || res.Job.Kind != model.JobAppUpdate || res.Job.Title != "Update Knoll to 0.2.91" {
		t.Fatalf("upgrade %+v, %v", res, err)
	}
	waitFor(t, "the end of the job", func() bool {
		j, _ := q.Get(res.Job.ID)
		return j.State == model.JobDone || j.State == model.JobFailed
	})
	if j, _ := q.Get(res.Job.ID); j.State != model.JobDone || j.Progress == nil || j.Progress.Step != "Updated to v0.2.91" {
		t.Fatalf("job %+v (progress %+v)", j, j.Progress)
	}
	if quits.Load() != 1 {
		t.Fatalf("the app quit %d times", quits.Load())
	}
	cmds := fr.commands()
	// macOS starts the app again with open, after the checks of the new app.
	if len(cmds) == 0 || cmds[len(cmds)-1] != "/usr/bin/open "+app || !slices.Contains(cmds, "/usr/bin/codesign --verify --strict "+app) {
		t.Fatalf("commands\n%s", strings.Join(cmds, "\n"))
	}
	fr.mu.Lock()
	var upgrade *Command
	for i, c := range fr.calls {
		if slices.Equal(c.Args, []string{"upgrade", "--cask", testTap + "/knoll"}) {
			upgrade = &fr.calls[i]
		}
	}
	fr.mu.Unlock()
	if upgrade == nil || !slices.Contains(upgrade.Env, BrewTokenEnv+"="+token) {
		t.Fatalf("brew upgrade %+v\n%s", upgrade, strings.Join(cmds, "\n"))
	}
	st := m.Status()
	if st.Run == nil || st.Run.State != model.UpdateRunSucceeded || st.Run.ID != res.Job.ID {
		t.Fatalf("status %+v", st)
	}
	var ids []string
	for _, s := range st.Run.Progress.Steps {
		ids = append(ids, s.ID)
	}
	want := []string{StepFetch, StepWait, StepBackup, StepBrewUpdate, StepDownload, StepInstall, StepVerify, StepQuarantine, StepStart}
	if !slices.Equal(ids, want) {
		t.Fatalf("steps %v, want %v", ids, want)
	}
}

// The relay operator upgrades a relay that runs in the desktop app: the updater starts, and then the app quits. The
// updater starts the app again.
func TestRelayOperatorUpgradesTheApp(t *testing.T) {
	app := filepath.Join(t.TempDir(), "Knoll.app")
	cask := casePlan(caskPrefix(t, false), testTap)
	cask.Target = app
	macApp := Plan{Method: model.UpdateMethodSelf, Kind: KindMacApp, Target: app, GOOS: "darwin", GOARCH: "arm64"}
	knoll := filepath.Join(t.TempDir(), "knoll")
	if err := os.WriteFile(knoll, []byte("the bundled knoll"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, plan := range []Plan{macApp, cask} {
		t.Run(string(plan.Kind), func(t *testing.T) {
			home, repo, q := t.TempDir(), newFakeRepo(t), jobs.New("n1")
			defer q.Close()
			repo.add(&fakeRelease{tag: "v0.2.91", files: map[string][]byte{plan.Asset(Version{Minor: 2, Patch: 91}): []byte("the app")}})
			quit, started := make(chan struct{}, 2), make(chan string, 2)
			m := New(Config{
				Home: home, Version: "v0.2.90", Plan: plan, Desktop: true, Jobs: q, FirstCheck: time.Hour, UpdaterExe: knoll,
				RelayHost: func() bool { return true }, Quit: func() { quit <- struct{}{} },
				Environ: []string{"PATH=/usr/bin"}, GUILogin: func() bool { return true },
				NewSource: func(Settings) *Source { return repo.source() },
				StartUpdater: func(_, id string) error {
					f, err := ReadRun(home, id)
					if err != nil {
						return err
					}
					f.UpdaterPID = os.Getpid()
					started <- id
					return WriteRun(home, f)
				},
			})
			defer m.Close()
			// The download is there already: the tests of Stage and of brew cover it.
			v := Version{Minor: 2, Patch: 91}
			m.mu.Lock()
			m.rel, m.state = &Release{Version: v}, model.UpdateReady
			if plan.Kind == KindBrewCask {
				m.verified = true
			} else {
				m.staged = &Staged{Plan: plan, Version: v, item: filepath.Join(home, "staged", "Knoll.app")}
			}
			m.mu.Unlock()

			if _, err := m.Upgrade(context.Background(), Request{By: ByLocal}); err == nil {
				t.Fatal("Update now upgrades a relay host")
			}
			res, err := m.Upgrade(context.Background(), Request{By: ByRelay})
			if err != nil || res.Job == nil {
				t.Fatalf("upgrade = %+v, %v", res, err)
			}
			select {
			case <-quit:
			case <-time.After(30 * time.Second):
				t.Fatalf("the app does not quit: %+v", m.Status())
			}
			f, err := ReadRun(home, <-started)
			if err != nil || f.Request.Start != StartApp || !f.Request.Relaunch || f.Request.Launch == nil ||
				f.Request.Launch.Path != "/usr/bin/open" || !slices.Equal(f.Request.Launch.Args, []string{app}) {
				t.Fatalf("request %+v, %v", f, err)
			}
			if len(quit) != 0 || len(started) != 0 {
				t.Fatal("the app quits or the updater starts a second time")
			}
		})
	}
}

// Update now refuses on a relay host, so the status names the relay operator for each method that installs.
func TestRelayHostDetail(t *testing.T) {
	for method, want := range map[string]bool{
		model.UpdateMethodSelf: true, model.UpdateMethodService: true, model.UpdateMethodHomebrew: true, model.UpdateMethodDeb: true,
		model.UpdateMethodImage: false, model.UpdateMethodNone: false,
	} {
		m := New(Config{Home: t.TempDir(), Version: "v0.2.90", Plan: Plan{Method: method, Detail: "how it installs"},
			RelayHost: func() bool { return true }})
		if got := m.Status().Detail; (got == RelayHostDetail) != want {
			t.Errorf("%s: detail %q", method, got)
		}
		m.Close()
	}
}

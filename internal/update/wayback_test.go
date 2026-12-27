package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// knollScript is a knoll that prints its version and has the release mark.
func knollScript(version string) []byte {
	return []byte("#!/bin/sh\n# knoll-release-version:v" + version + ";\necho 'knoll version v" + version + "'\n")
}

// node is a home with one `knoll serve` in a terminal and the knoll file on the disk.
type node struct {
	t            *testing.T
	home, target string
	plan         Plan
	runs         string   // the version that answers, "" for none
	broken       string   // the version that does not start
	once         bool     // broken starts the second time
	stays        bool     // the server does not restart
	unpacked     string   // the version of the unpacked new file: "" for the right one, "none" for no file
	did          []string // the stops and the starts of the updater
	onRun        func(Command)
}

// newNode runs v0.2.90 from the disk.
func newNode(t *testing.T) *node {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake knoll is a shell script")
	}
	n := &node{t: t, home: t.TempDir(), target: filepath.Join(t.TempDir(), "knoll"), runs: "0.2.90"}
	n.plan = Plan{Method: model.UpdateMethodSelf, Kind: KindCLI, Target: n.target, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	n.put(n.target, "0.2.90")
	return n
}

func (n *node) put(path, version string) {
	n.t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, knollScript(version), 0o755)); err != nil {
		n.t.Fatal(err)
	}
}

func (n *node) disk() string {
	v, _ := versionOf(n.target)
	return strings.TrimPrefix(v, "v")
}

// previousFile is where an update leaves the version that it replaced.
func (n *node) previousFile() string {
	if n.plan.Kind == KindBrewFormula {
		return filepath.Join(n.home, "updates", ".knoll.previous")
	}
	return filepath.Join(filepath.Dir(n.target), ".knoll.previous")
}

// previous is the version of that file, "" for none.
func (n *node) previous() string {
	v, _ := versionOf(n.previousFile())
	return strings.TrimPrefix(v, "v")
}

// start starts the knoll on the disk.
func (n *node) start() {
	if n.runs = n.disk(); n.runs == n.broken {
		n.runs = ""
		if n.once {
			n.broken = ""
		}
	}
}

func parsed(t *testing.T, s string) Version {
	t.Helper()
	v, ok := ParseVersion(s)
	if !ok {
		t.Fatalf("bad version %q", s)
	}
	return v
}

// knollUpdate is `knoll update` to version to, by the knoll on the disk.
func (n *node) knollUpdate(to string) *RunFile { return n.update(n.disk(), to, StartNone, 0) }

// updateNow is Update now of the server that runs.
func (n *node) updateNow(to string) *RunFile { return n.update(n.runs, to, StartServer, serverPID) }

// auto is an update of the server that runs in mode Auto.
func (n *node) auto(to string) *RunFile { return n.update(n.runs, to, StartNone, serverPID) }

func (n *node) update(from, to, start string, pid int) *RunFile {
	n.t.Helper()
	staged := filepath.Join(filepath.Dir(n.target), ".knoll.new")
	switch n.unpacked {
	case "":
		n.put(staged, to)
	case "none":
	default:
		n.put(staged, n.unpacked)
	}
	r := NewRequest(n.plan, n.home, NewRunID(), parsed(n.t, from), parsed(n.t, to))
	r.StagedItem, r.Start, r.PID, r.Args, r.HealthTimeout = staged, start, pid, []string{"serve"}, 100*time.Millisecond
	sys := fakeSys(func(ctx context.Context, c Command, line func(string)) error {
		if n.onRun != nil {
			n.onRun(c)
		}
		return ExecRunner(ctx, c, line)
	}, nil)
	restarted := false
	sys.Health = func(context.Context) (model.Me, error) {
		if f, err := ReadRun(n.home, r.ID); err == nil && f.RestartAt != nil && !restarted && !n.stays {
			restarted = true
			n.start()
		}
		if n.runs == "" {
			return model.Me{}, nobody
		}
		return model.Me{Version: "v" + n.runs}, nil
	}
	sys.Alive = func(p int) bool { return p == serverPID && n.runs != "" }
	sys.WaitPID = func(p int, _ time.Duration) bool { return p == serverPID && n.runs == "" }
	sys.Stop = func(int) error { n.did = append(n.did, "stop"); n.runs = ""; return nil }
	sys.Start = func(Launch) (int, error) { n.did = append(n.did, "start"); n.start(); return oldPID, nil }
	u := &Updater{Home: n.home, Req: r, Sys: sys}
	u.Run(context.Background())
	f, err := ReadRun(n.home, r.ID)
	if err != nil {
		n.t.Fatal(err)
	}
	if exists(staged) {
		n.t.Error("the unpacked new version stayed")
	}
	return f
}

// want checks the state of the run, the version that answers, the one on the disk, and the one that the update replaced.
func (n *node) want(f *RunFile, state, runs, disk, previous string) {
	n.t.Helper()
	if f.Run.State != state {
		n.t.Errorf("%s: %q, want %s", f.Run.State, f.Run.Result, state)
	}
	if n.runs != runs || n.disk() != disk || n.previous() != previous {
		n.t.Errorf("runs %q, disk %q, previous %q\nwant %q, %q, %q", n.runs, n.disk(), n.previous(), runs, disk, previous)
	}
	if exists(BackupDir(n.home)) {
		n.t.Error("a copy stayed in the home")
	}
}

// back checks that the result, the run and the version that answers name the same version.
func (n *node) back(f *RunFile, version, disk, previous string) {
	n.t.Helper()
	n.want(f, model.UpdateRunRolledBack, version, disk, previous)
	if f.Run.From != version || !strings.HasPrefix(f.Run.Result, "Update failed, back on v"+version+": ") {
		n.t.Errorf("from %q, result %q, want v%s", f.Run.From, f.Run.Result, version)
	}
}

// The steps of issue #118: v0.2.90 runs, `knoll update` puts v0.2.91 on the disk, then Update now.
func TestUpdateNowAfterKnollUpdate(t *testing.T) {
	for _, broken := range []string{"", "0.2.91"} {
		t.Run("broken "+broken, func(t *testing.T) {
			n := newNode(t)
			n.broken = broken
			n.want(n.knollUpdate("0.2.91"), model.UpdateRunSucceeded, "0.2.90", "0.2.91", "0.2.90")
			if f := n.updateNow("0.2.91"); broken == "" {
				n.want(f, model.UpdateRunSucceeded, "0.2.91", "0.2.91", "0.2.90")
			} else {
				n.back(f, "0.2.90", "0.2.90", "0.2.90")
			}
		})
	}
}

// Updates in a row that restart nothing: the version that runs stays kept, and Update now goes back to it. After an
// update that restarts Knoll, the version that it replaced takes its place.
func TestUpdateNowAfterSeveralUpdatesWithoutARestart(t *testing.T) {
	for name, update := range map[string]func(*node, string) *RunFile{"knoll update": (*node).knollUpdate, "mode Auto": (*node).auto} {
		for _, broken := range []string{"", "0.2.92", "0.2.93"} {
			t.Run(name+", broken "+broken, func(t *testing.T) {
				n := newNode(t)
				n.broken = broken
				n.want(update(n, "0.2.91"), model.UpdateRunSucceeded, "0.2.90", "0.2.91", "0.2.90")
				n.want(update(n, "0.2.92"), model.UpdateRunSucceeded, "0.2.90", "0.2.92", "0.2.90")
				switch broken {
				case "":
					n.want(n.updateNow("0.2.93"), model.UpdateRunSucceeded, "0.2.93", "0.2.93", "0.2.92")
				default:
					n.back(n.updateNow(broken), "0.2.90", "0.2.90", "0.2.90")
				}
			})
		}
	}
}

// The user replaced the file: v0.2.90 runs, v0.2.91 is on the disk, and nobody kept v0.2.90. An update to v0.2.92 works,
// and its way back is v0.2.91.
func TestUpdateWithAnotherVersionOnTheDisk(t *testing.T) {
	for name, update := range map[string]func(*node, string) *RunFile{"knoll update": (*node).knollUpdate, "mode Auto": (*node).auto} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t)
			n.put(n.target, "0.2.91")
			n.want(update(n, "0.2.92"), model.UpdateRunSucceeded, "0.2.90", "0.2.92", "0.2.91")
		})
	}
	t.Run("Update now", func(t *testing.T) {
		n := newNode(t)
		n.put(n.target, "0.2.91")
		n.want(n.updateNow("0.2.92"), model.UpdateRunSucceeded, "0.2.92", "0.2.92", "0.2.91")
	})
	t.Run("Update now, broken", func(t *testing.T) {
		n := newNode(t)
		n.broken = "0.2.92"
		n.put(n.target, "0.2.91")
		n.back(n.updateNow("0.2.92"), "0.2.91", "0.2.91", "")
	})
}

// A failure before the restart puts back what was on the disk, never another version, and the server goes on.
func TestFailedInstallKeepsTheVersionOnTheDisk(t *testing.T) {
	for name, update := range map[string]func(*node, string) *RunFile{"Update now": (*node).updateNow, "mode Auto": (*node).auto} {
		for _, unpacked := range []string{"none", "0.2.80"} {
			for _, previous := range []string{"0.2.90", ""} {
				t.Run(name+", unpacked "+unpacked+", previous "+previous, func(t *testing.T) {
					n := newNode(t)
					if previous == "" {
						n.put(n.target, "0.2.91")
					} else {
						n.knollUpdate("0.2.91")
					}
					n.unpacked = unpacked
					f := update(n, "0.2.92")
					n.want(f, model.UpdateRunRolledBack, "0.2.90", "0.2.91", previous)
					if r := f.Run; r.From != "0.2.91" || !strings.HasPrefix(r.Result, "Update failed, back on v0.2.91: ") || !strings.HasSuffix(r.Result, ". Knoll still runs v0.2.90") {
						t.Errorf("from %q, result %q", r.From, r.Result)
					}
					if len(n.did) != 0 || f.RestartAt != nil {
						t.Errorf("the updater did %q, restart %v", n.did, f.RestartAt)
					}
				})
			}
		}
	}
}

// A kept version that is older than the one that runs is the last choice: a relay does not start with the database of a
// newer version.
func TestWayBackToAnOlderVersionIsTheLastChoice(t *testing.T) {
	for _, c := range []struct{ to, back string }{{"0.2.92", "0.2.91"}, {"0.2.91", "0.2.89"}} {
		t.Run(c.to, func(t *testing.T) {
			n := newNode(t)
			n.broken = c.to
			n.put(n.target, "0.2.91")
			n.put(n.previousFile(), "0.2.89")
			n.back(n.updateNow(c.to), c.back, c.back, "0.2.89")
		})
	}
}

// Two homes run one knoll file, for example a relay host and a node: both update, one after the other, and both can go
// back.
func TestTwoHomesWithOneBinary(t *testing.T) {
	for _, broken := range []string{"", "0.2.91"} {
		t.Run("broken "+broken, func(t *testing.T) {
			a := newNode(t)
			b := *a
			b.home, b.broken = t.TempDir(), broken
			a.want(a.updateNow("0.2.91"), model.UpdateRunSucceeded, "0.2.91", "0.2.91", "0.2.90")
			if broken != "" {
				b.back(b.updateNow("0.2.91"), "0.2.90", "0.2.90", "0.2.90")
				return
			}
			b.want(b.updateNow("0.2.91"), model.UpdateRunSucceeded, "0.2.91", "0.2.91", "0.2.90")
			a.want(a.updateNow("0.2.92"), model.UpdateRunSucceeded, "0.2.92", "0.2.92", "0.2.91")
			b.want(b.auto("0.2.92"), model.UpdateRunSucceeded, "0.2.91", "0.2.92", "0.2.91")
		})
	}
}

// Only the new version is on the disk, and nobody kept another one: the update goes on, and its log says before the
// restart that there is no way back. A version that does not answer starts a second time, and the result is true.
func TestUpdateGoesOnWithoutAWayBack(t *testing.T) {
	const alone = "Update failed: v0.2.91 did not answer within 0s (%s). Knoll has no copy of another version to go back to" // 100 ms
	for _, c := range []struct {
		name          string
		broken        string
		once, stays   bool
		state, result string
		runs, did     string
	}{
		{"it starts", "", false, false, model.UpdateRunSucceeded, "Updated to v0.2.91", "0.2.91", ""},
		{"it does not start", "0.2.91", false, false, model.UpdateRunFailed, strings.Replace(alone, "%s", nobody.Error(), 1), "", "start"},
		{"it starts the second time", "0.2.91", true, false, model.UpdateRunSucceeded,
			fmt.Sprintf("Updated to v0.2.91. v0.2.91 now runs in the background (process %d)", oldPID), "0.2.91", "start"},
		{"the server does not restart", "", false, true, model.UpdateRunFailed,
			strings.Replace(alone, "%s", "it reports v0.2.90", 1) + ". Knoll still runs v0.2.90", "0.2.90", ""},
	} {
		for _, previous := range []string{"", "0.2.91"} {
			t.Run(c.name+", previous "+previous, func(t *testing.T) {
				n := newNode(t)
				n.broken, n.once, n.stays = c.broken, c.once, c.stays
				n.put(n.target, "0.2.91")
				if previous != "" {
					n.put(n.previousFile(), previous)
				}
				f := n.updateNow("0.2.91")
				n.want(f, c.state, c.runs, "0.2.91", previous)
				if f.Run.Result != c.result || strings.Join(n.did, " ") != c.did {
					t.Errorf("result %q, want %q\nthe updater did %q, want %q", f.Run.Result, c.result, n.did, c.did)
				}
				if !slices.Contains(f.Run.Log, "There is no way back: v0.2.91 is on the disk already, and Knoll has no copy of another version to go back to") {
					t.Errorf("log %q", f.Run.Log)
				}
			})
		}
	}
}

// The kept version has its release mark, but it does not run. The updater finds this before the restart, and the way back
// is the version on the disk. When that is the new version, the update goes on without a way back.
func TestKeptVersionThatDoesNotRun(t *testing.T) {
	for _, to := range []string{"0.2.92", "0.2.91"} {
		t.Run(to, func(t *testing.T) {
			n := newNode(t)
			n.knollUpdate("0.2.91")
			if err := os.WriteFile(n.previousFile(), []byte("#!/bin/sh\n# knoll-release-version:v0.2.90;\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			n.broken = to
			if to == "0.2.92" {
				n.back(n.updateNow(to), "0.2.91", "0.2.91", "")
				return
			}
			f := n.updateNow(to)
			n.want(f, model.UpdateRunFailed, "", "0.2.91", "")
			if !strings.HasSuffix(f.Run.Result, ". Knoll has no copy of another version to go back to") {
				t.Errorf("result %q", f.Run.Result)
			}
		})
	}
}

// The update needs the copy of the version on the disk, but not the one of the kept version. When the space is enough for
// one copy only, the first one must be the disk.
func TestCopyOfTheDiskComesFirst(t *testing.T) {
	n := newNode(t)
	n.knollUpdate("0.2.91")
	saved := "the updater did not run the kept version"
	n.onRun = func(c Command) {
		if c.Path == filepath.Join(BackupDir(n.home), ".previous") {
			saved, _ = versionOf(filepath.Join(BackupDir(n.home), "knoll"))
		}
	}
	n.want(n.updateNow("0.2.92"), model.UpdateRunSucceeded, "0.2.92", "0.2.92", "0.2.91")
	if saved != "v0.2.91" {
		t.Errorf("the copy of the disk before the kept version: %q", saved)
	}
}

// A copy that fails leaves no file: a partial one can have 50 MB.
func TestFailedCopyLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.Mkdir(src, 0o755); err != nil { // it opens, and the read fails
		t.Fatal(err)
	}
	if err := replaceFile(src, filepath.Join(dir, "knoll"), runtime.GOOS); err == nil {
		t.Error("a folder was copied")
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Errorf("left: %v", left)
	}

	n := newNode(t)
	n.unpacked = "none"
	if err := errors.Join(os.Remove(n.target), os.Mkdir(n.target, 0o755)); err != nil {
		t.Fatal(err)
	}
	n.want(n.updateNow("0.2.91"), model.UpdateRunFailed, "0.2.90", "", "")
}

// A file without a readable version (a development build) is copied as before, and no update keeps it.
func TestFileWithoutAReadableVersion(t *testing.T) {
	n := newNode(t)
	n.broken = "0.2.91"
	if err := os.WriteFile(n.target, []byte("#!/bin/sh\necho 'knoll version v0.2.90'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	n.back(n.updateNow("0.2.91"), "0.2.90", "0.2.90", "")
	n.want(n.knollUpdate("0.2.92"), model.UpdateRunSucceeded, "0.2.90", "0.2.92", "")
}

// `knoll update` waits at its question while another one installs v0.2.91: the way back restores v0.2.91, and says so.
func TestKnollUpdateNamesTheVersionOnTheDisk(t *testing.T) {
	n := newNode(t)
	n.runs, n.unpacked = "", "0.2.92" // no server, and the check after the install fails
	n.put(n.target, "0.2.91")
	f := n.update("0.2.90", "0.2.93", StartNone, 0)
	n.want(f, model.UpdateRunRolledBack, "", "0.2.91", "")
	if !strings.HasPrefix(f.Run.Result, "Update failed, back on v0.2.91: ") || f.Run.Progress.Steps[0].Label != "Save a copy of v0.2.91" {
		t.Errorf("result %q, steps %+v", f.Run.Result, f.Run.Progress.Steps)
	}
}

// A system install with a relay service: an earlier update put v0.2.90 on the disk and into the relay, and the node still
// runs v0.2.89. The update to v0.2.91 works, and its way back is v0.2.90. With v0.2.91 on the disk already, the update
// restarts the relay too.
func TestSystemInstallWithAnotherVersionOnTheDisk(t *testing.T) {
	for _, start := range []string{StartNone, StartServer} { // mode Auto; Update now or a remote upgrade
		for _, c := range []struct {
			disk   string
			broken bool
		}{{"0.2.90", false}, {"0.2.90", true}, {"0.2.91", false}} {
			broken := c.broken
			t.Run(start+", disk "+c.disk+map[bool]string{true: ", the relay does not start"}[broken], func(t *testing.T) {
				s := newSystemSetup(t)
				if err := os.WriteFile(s.target, knollScript(c.disk), 0o755); err != nil {
					t.Fatal(err)
				}
				s.relay = func() (string, error) {
					v, err := versionOf(s.target)
					if broken && v == "v0.2.91" {
						return "", nobody
					}
					return v, err
				}
				r := s.request(t)
				r.From, r.Start, r.HealthTimeout = "0.2.89", start, 100*time.Millisecond
				u := &Updater{Home: s.home, Req: r, Sys: s.sys(func(context.Context) (string, error) {
					if f, err := ReadRun(s.home, r.ID); err == nil && f.RestartAt != nil {
						return versionOf(s.target)
					}
					return "v0.2.89", nil
				})}
				u.Run(context.Background())
				f := u.RunFile()
				state, disk, restarts := model.UpdateRunSucceeded, "v0.2.91", 1
				if broken {
					state, disk, restarts = model.UpdateRunRolledBack, "v0.2.90", 2
				}
				if v, _ := versionOf(s.target); f.Run.State != state || v != disk || s.host.restarts["knoll-relay-test.service"] != restarts {
					t.Errorf("%s: %q, disk %s, restarts of the relay %d", f.Run.State, f.Run.Result, v, s.host.restarts["knoll-relay-test.service"])
				}
				if broken && !strings.HasPrefix(f.Run.Result, "Update failed, back on v0.2.90: ") {
					t.Errorf("result %q", f.Run.Result)
				}
			})
		}
	}
}

// Mode Auto installed v0.2.91, and then the source has no newer release any more: it was withdrawn, or the channel changed.
func TestInstalledReleaseThatIsGone(t *testing.T) {
	s := newCLISetup(t)
	if err := SaveSettings(s.home, model.UpdateModeAuto, "", nil); err != nil {
		t.Fatal(err)
	}
	cfg := s.config()
	cfg.Restart, cfg.Interval, cfg.Jobs = s.restart, time.Hour, newQueue(t)
	m := New(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.Run(ctx)
	waitFor(t, "the install of mode Auto", func() bool { return m.Status().Installed })
	s.repo.mu.Lock()
	s.repo.releases = nil
	s.repo.mu.Unlock()
	s.repo.add(&fakeRelease{tag: "v0.2.90", files: map[string][]byte{"other": nil}})
	st, err := m.Check(context.Background())
	if err != nil || st.Installed || st.State != model.UpdateIdle {
		t.Errorf("%v: %+v", err, st)
	}
	for _, by := range []Caller{ByLocal, ByNode} {
		if _, err := m.Upgrade(context.Background(), Request{By: by}); err == nil || err.Error() != "Knoll v0.2.90 is the newest version" {
			t.Errorf("upgrade: %v", err)
		}
	}
	m.Close() // a locked manager does not end
}

// The updater looks at the files again when the app ended: the user can replace the app during the wait. The way back is
// the app that is on the disk then.
func TestAppFileThatChangesWhileTheAppQuits(t *testing.T) {
	n := newNode(t)
	app := filepath.Join(t.TempDir(), "Knoll.app")
	bin := app + "/Contents/Resources/bin/knoll"
	for _, after := range []string{"0.2.90", "0.2.91"} {
		t.Run(after, func(t *testing.T) {
			n.put(bin, "0.2.90")
			r := NewRequest(Plan{Method: model.UpdateMethodHomebrew, Kind: KindBrewCask, Target: app, GOOS: "darwin", Brew: BrewInstall{Brew: "/p/bin/brew"}},
				n.home, NewRunID(), Version{Minor: 2, Patch: 90}, Version{Minor: 2, Patch: 92})
			r.Start, r.PID = StartApp, serverPID
			fr := &fakeRunner{}
			sys := fakeSys(fr.run, nil)
			sys.WaitPID = func(int, time.Duration) bool { n.put(bin, after); return true }
			u := &Updater{Home: n.home, Req: r, Sys: sys} // no checksum of the cask: brew does not start
			u.Run(context.Background())
			if f := u.RunFile(); f.Run.State != model.UpdateRunRolledBack || !strings.HasPrefix(f.Run.Result, "Update failed, back on v"+after+": ") {
				t.Errorf("%s: %q, commands %q", f.Run.State, f.Run.Result, fr.commands())
			}
		})
	}
}

// A formula: `knoll update`, then Update now with a new version that does not start. The version that ran goes into the keg.
func TestFormulaGoesBackToTheKeptVersion(t *testing.T) {
	n := newNode(t)
	n.plan = Plan{Method: model.UpdateMethodHomebrew, Kind: KindBrewFormula, GOOS: "darwin", GOARCH: "arm64",
		Brew: BrewInstall{Prefix: t.TempDir(), Brew: "/p/bin/brew", Tap: "knoll-test/knoll"}}
	n.target = n.plan.Brew.FormulaBin()
	n.put(n.target, "0.2.90")
	run := func(from, start string, pid int) *RunFile {
		r := NewRequest(n.plan, n.home, NewRunID(), parsed(t, from), parsed(t, "0.2.91"))
		r.Start, r.PID, r.HealthTimeout = start, pid, 100*time.Millisecond
		fr := &fakeRunner{answer: func(c Command) ([]string, error) {
			if slices.Contains(c.Args, "upgrade") {
				n.put(n.target, "0.2.91")
			}
			if slices.Contains(c.Args, "--version") {
				v, err := versionOf(c.Path)
				return []string{"knoll version " + v}, err
			}
			return nil, nil
		}}
		sys := fakeSys(fr.run, func(context.Context) (string, error) {
			if f, err := ReadRun(n.home, r.ID); err == nil && f.RestartAt != nil && len(n.did) == 0 {
				n.runs = "" // v0.2.91 does not start
			}
			if n.runs == "" {
				return "", nobody
			}
			return "v" + n.runs, nil
		})
		sys.Start = func(Launch) (int, error) { n.did = append(n.did, "start"); n.start(); return 0, nil }
		u := &Updater{Home: n.home, Req: r, Sys: sys}
		u.Run(context.Background())
		f := u.RunFile()
		return &f
	}
	n.want(run("0.2.90", StartNone, 0), model.UpdateRunSucceeded, "0.2.90", "0.2.91", "0.2.90")
	n.back(run("0.2.90", StartServer, serverPID), "0.2.90", "0.2.90", "0.2.90")
}

// Mode Auto put v0.2.91 on the disk while v0.2.90 runs. Update now starts it through the updater, without a download, and
// goes back when it does not answer. The updater of this fake v0.2.91 does not pass its checks, so the kept version is the
// updater. Without a kept version, or when no updater starts, Update now only restarts Knoll, as before.
func TestUpdateNowAfterModeAuto(t *testing.T) {
	for _, c := range []struct {
		name                string
		broken, kept, space bool
	}{{"it starts", false, true, true}, {"it does not start", true, true, true}, {"nobody kept a version", false, false, true},
		{"no space for an updater", false, true, false}} {
		t.Run(c.name, func(t *testing.T) {
			s := newCLISetup(t)
			if err := os.WriteFile(s.target, knollScript("0.2.90"), 0o755); err != nil {
				t.Fatal(err)
			}
			s.repo = newFakeRepo(t)
			s.repo.add(&fakeRelease{tag: "v0.2.91", files: map[string][]byte{s.plan.Asset(v0291): knollArchive(t, "0.2.91", knollScript("0.2.91"))}})
			if err := SaveSettings(s.home, model.UpdateModeAuto, "", nil); err != nil {
				t.Fatal(err)
			}
			var started atomic.Bool // the updater started the old version
			q := newQueue(t)
			cfg := s.config()
			cfg.Jobs, cfg.Restart, cfg.Interval = q, s.restart, time.Hour
			cfg.Environ = append(os.Environ(), HealthTimeoutEnv+"=200ms")
			var full atomic.Bool
			run := inProcess(s.home, func() UpdaterSys {
				sys := fakeSys(ExecRunner, func(ctx context.Context) (string, error) {
					if ListRuns(s.home)[0].RestartAt != nil { // the health timeout starts before the manager reads the request
						for s.launched() == nil {
							time.Sleep(time.Millisecond)
						}
					}
					if c.broken && s.launched() != nil && !started.Load() {
						return "", nobody
					}
					return s.health(ctx)
				})
				sys.Start = func(Launch) (int, error) { started.Store(true); return 0, nil }
				return sys
			})
			cfg.StartUpdater = func(exe, id string) error {
				if full.Load() {
					return errors.New("no space left on device")
				}
				return run(exe, id)
			}
			m := New(cfg)
			defer m.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go m.Run(ctx)
			waitFor(t, "the install of mode Auto", func() bool { return m.Status().Installed })
			previous := filepath.Join(filepath.Dir(s.target), ".knoll.previous")
			if v, _ := versionOf(previous); v != "v0.2.90" {
				t.Fatalf("mode Auto kept %q", v)
			}
			if !c.kept {
				os.Remove(previous)
			}
			full.Store(!c.space)
			requests := s.repo.requests.Load()
			res, err := m.Upgrade(context.Background(), Request{By: ByNode})
			if err != nil {
				t.Fatal(err)
			}
			if !c.kept {
				if res.Job != nil || s.launched() == nil || len(ListRuns(s.home)) != 1 {
					t.Errorf("job %+v, restart %v", res.Job, s.launched())
				}
				return
			}
			if res.Job == nil {
				t.Fatal("Update now only restarts Knoll")
			}
			waitFor(t, "the end of the update", func() bool {
				j, _ := q.Get(res.Job.ID)
				return j.State == model.JobDone || j.State == model.JobFailed
			})
			if !c.space {
				j, _ := q.Get(res.Job.ID)
				if runs := ListRuns(s.home); j.State != model.JobDone || s.launched() == nil || len(runs) != 1 || exists(UpdaterDir(s.home, res.Job.ID)) {
					t.Errorf("job %s %q, restart %v, %d runs", j.State, j.Error, s.launched(), len(runs))
				}
				return
			}
			f, err := ReadRun(s.home, res.Job.ID)
			if err != nil {
				t.Fatal(err)
			}
			want, disk := "Updated to v0.2.91", "v0.2.91"
			if c.broken {
				want, disk = "Update failed, back on v0.2.90: v0.2.91 did not answer", "v0.2.90"
			}
			if v, _ := versionOf(s.target); !strings.HasPrefix(f.Run.Result, want) || v != disk || started.Load() != c.broken || s.launched() == nil {
				t.Errorf("result %q, disk %s, started the old one: %v", f.Run.Result, v, started.Load())
			}
			if m.Status().Installed != (disk == "v0.2.91") {
				t.Errorf("installed: %v, disk %s", m.Status().Installed, disk)
			}
			if v, _ := versionOf(f.Request.Updater); v != "v0.2.90" {
				t.Errorf("the updater is %s", v)
			}
			if n := s.repo.requests.Load(); n != requests {
				t.Errorf("%d requests to the release source", n-requests)
			}
		})
	}
}

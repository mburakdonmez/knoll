package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/buildinfo"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

func init() {
	c := &cobra.Command{
		Use:   "update",
		Short: "Update knoll to the newest version (signed GitHub releases)",
		Long: `Check for a newer knoll and install it in place of this binary.

The release must have a SHA256SUMS signed with the Knoll release key, and the
download must match it. The channel and the GitHub token come from
$KNOLL_HOME/config.json (update_channel, update_token), then KNOLL_RELEASE_TOKEN.
KNOLL_UPDATE_BASE reads releases from a mirror instead of GitHub.

A knoll of the desktop app updates with the app. A Homebrew install runs
brew update and brew upgrade (when the signed SHA256SUMS lists the release
file). A .deb install or a binary that only root may replace (install.sh --system) goes
through the Knoll root helper. When it is not set up yet, sudo asks for your
password once to set it up (see knoll root-helper setup).
A running ` + "`knoll serve`" + ` keeps the old version
until you restart it (or its service). A .deb install restarts knoll.service, and a
system install restarts its services. Such an update does not start while the running
Knoll has a job that the restart cancels, for example a build of a den image, also with
--yes. A system install refuses also when none of its services is the running Knoll,
because knoll update cannot know it. Wait until the job ends, or cancel it (knoll job
cancel). An update waits at most 6 hours, from the first refusal. After that, the next
try runs, and the restart cancels the job. No update waits for a job that runs, or
waits in the queue, for more than 6 hours: knoll update names it before the question.
knoll update looks for jobs before the question and again before the install. A job
that starts after that is lost.`,
		Args: cobra.NoArgs,
		RunE: runUpdate,
	}
	f := c.Flags()
	f.Bool("check", false, "only show whether an update exists")
	f.BoolP("yes", "y", false, "do not ask before the update")
	f.String("channel", "", "stable or beta (default: the update_channel setting, else stable)")
	f.String("version", "", "install this version, also an older one")
	f.String("home", "", "state directory (env KNOLL_HOME, default ~/.knoll)")
	c.AddCommand(newUpdateRunCmd())
	rootCmd.AddCommand(c)
}

func runUpdate(cmd *cobra.Command, _ []string) error {
	f := cmd.Flags()
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	home, err := homeDir(cmd)
	if err != nil {
		return err
	}
	settings, err := update.LoadSettings(home)
	if err != nil {
		return err
	}
	if ch, _ := f.GetString("channel"); ch != "" {
		if !update.ValidChannel(ch) {
			return fmt.Errorf("--channel must be stable or beta")
		}
		settings.Channel = ch
	}
	plan, err := cliPlan()
	if err != nil {
		return err
	}
	if plan.Method == model.UpdateMethodSelf {
		update.Cleanup(plan) // a knoll.exe.old of the last update, for example
	}
	current, isRelease := update.CurrentVersion(buildinfo.Version)
	if isRelease {
		update.RemoveInstalledDownloads(home, current) // a .deb that dpkg installed, for example
	}
	want, _ := f.GetString("version")
	if !isRelease && want == "" {
		return fmt.Errorf("this is a development build (%s): give --version to install a release", buildinfo.Version)
	}

	src := cliSource(settings)
	var rel *update.Release
	if want != "" {
		v, ok := update.ParseVersion(want)
		if !ok {
			return fmt.Errorf("--version %q is not x.y.z", want)
		}
		rel, err = src.ByVersion(cmd.Context(), v)
	} else {
		rel, err = src.Latest(cmd.Context(), settings.Channel)
	}
	if err != nil {
		if errors.As(err, new(*update.AuthError)) {
			return fmt.Errorf("%w. Set KNOLL_RELEASE_TOKEN, or the update token in Settings", err)
		}
		return err
	}
	if rel == nil {
		fmt.Fprintln(out, "No release found.")
		return nil
	}
	fmt.Fprintf(out, "Installed: %s\n", buildinfo.Version)
	label := "Latest (" + settings.Channel + ")"
	if want != "" {
		label = "Requested"
	}
	fmt.Fprintf(out, "%s: v%s%s\n", label, rel.Version, published(rel))
	if want == "" && rel.Version.Compare(current) <= 0 {
		fmt.Fprintf(out, "knoll is up to date.\n")
		return nil
	}

	if plan.Method == model.UpdateMethodNone {
		if check, _ := f.GetBool("check"); check {
			fmt.Fprintln(out, plan.Detail)
			return nil
		}
		return errors.New(plan.Detail)
	}
	if plan.Method == model.UpdateMethodHomebrew && want != "" {
		return errors.New("Homebrew installs the version of its tap: --version does not apply")
	}
	if check, _ := f.GetBool("check"); check {
		switch plan.Method {
		case model.UpdateMethodHomebrew:
			fmt.Fprintf(out, "Method: Homebrew (%s). `knoll update` runs brew update, then %s.\n", plan.Brew.Brew, plan.Command(""))
		case model.UpdateMethodDeb:
			a := cliDebAccess(cmd)
			fmt.Fprintf(out, "Method: Debian package. `knoll update` downloads the .deb and installs it with %s.\n", debWay(a))
		case model.UpdateMethodSystem:
			root := cliRootStep(cmd, plan, home)
			fmt.Fprintf(out, "Method: System (%s is not writable for this user). `knoll update` replaces it with %s.\n",
				filepath.Dir(plan.Target), rootWay(root))
		default:
			fmt.Fprintf(out, "Method: %s. Run `knoll update` to install it.\n", plan.MethodLabel())
		}
		return nil
	}
	yes, _ := f.GetBool("yes")
	what := plan.Target
	if plan.Method == model.UpdateMethodHomebrew {
		what = "the Homebrew " + strings.TrimPrefix(plan.Command(""), "brew upgrade ")
	}
	var root *update.RootStep
	if plan.Method == model.UpdateMethodSystem {
		root = cliRootStep(cmd, plan, home)
	}
	if err := waitsForJob(cmd, home, current.String(), plan, root); err != nil {
		return err
	}
	if err := confirm(cmd, yes, fmt.Sprintf("Update %s to v%s?", what, rel.Version)); err != nil {
		return err
	}

	if root != nil {
		if root.Way == update.RootSetup {
			fmt.Fprintln(errOut, "Setting up the root access of Knoll (sudo asks for your password once)")
			if err := cliRoot.Run(cmd.Context(), []string{plan.Target}, true, stdinTerminal(cmd)); err != nil {
				return err
			}
			root.Way = update.RootHelper
		}
		if root.Way == update.RootManual {
			return fmt.Errorf("Knoll cannot write to %s, and its root access is not set up: run %s in a terminal", filepath.Dir(plan.Target), update.ManualCommand)
		}
	}
	ss, err := src.SignedSums(cmd.Context(), rel)
	if err != nil {
		return err
	}
	asset := plan.Asset(rel.Version)
	sum, ok := ss.Files[asset]
	if !ok {
		return fmt.Errorf("v%s has no %s", rel.Version, asset)
	}
	token := settings.Token
	if token == "" {
		token = os.Getenv(update.TokenEnv)
	}
	req := update.NewRequest(plan, home, update.NewRunID(), current, rel.Version)
	done := fmt.Sprintf("Updated %s to v%s.", plan.Target, rel.Version)
	var file string
	var staged *update.Staged
	switch plan.Method {
	case model.UpdateMethodHomebrew:
		fmt.Fprintf(errOut, "Signature OK: v%s lists %s. Upgrading with Homebrew.\n", rel.Version, asset)
		req.BrewSum = sum
		done = fmt.Sprintf("Updated to v%s with Homebrew.", rel.Version)
	default:
		file = filepath.Join(home, "updates", rel.Version.String(), asset)
		fmt.Fprintf(errOut, "Downloading %s\n", asset)
		if err := src.Download(cmd.Context(), rel, asset, sum, file, downloadProgress(errOut)); err != nil {
			return err
		}
		fmt.Fprintf(errOut, "Signature and checksum OK.\n")
		if err := update.WriteSums(filepath.Dir(file), ss); err != nil { // the root helper checks the files with them
			return err
		}
		if plan.Method == model.UpdateMethodDeb {
			a := cliDebAccess(cmd)
			if a.Way == update.DebSetup {
				fmt.Fprintln(errOut, "Setting up the root access of Knoll (asks for your password once)")
				if err := cliRoot.Run(cmd.Context(), nil, true, stdinTerminal(cmd)); err != nil {
					return err
				}
				a = update.DebAccess{Way: update.DebRootHelper}
			}
			if a.Way == update.DebManual {
				return fmt.Errorf("%w: run %s in a terminal", update.ErrManual, update.ManualCommand)
			}
			fmt.Fprintf(errOut, "Installing with %s\n", debWay(a))
			req.File, req.DebAsk = file, true
			done = fmt.Sprintf("Updated the knoll package to v%s.", rel.Version)
			break
		}
		if root != nil {
			if staged, err = plan.StageSystem(cmd.Context(), file, rel.Version, update.SystemStagePath(home)); err != nil {
				return err
			}
			if root.Sum, err = update.FileSum(update.SystemStagePath(home)); err != nil {
				return err
			}
			if root.Way == update.RootHelper {
				root.Archive = file
			}
			fmt.Fprintf(errOut, "Installing as root with %s\n", rootWay(root))
			req.Root = root
		} else if staged, err = plan.Stage(cmd.Context(), file, rel.Version); err != nil {
			return err
		}
		req.UseStaged(staged)
	}
	exe, why, archive, err := cliNewUpdater(cmd, home, req.ID, plan, src, rel, ss.Files, file, staged)
	if err != nil {
		return err
	}
	req.HelperArchive = archive
	if req.HelperArchive == "" {
		req.HelperArchive = file
	}
	if plan.Kind == update.KindBrewFormula {
		// The formula archive that cliNewUpdater checked: the download step copies it into the Homebrew cache.
		req.File = filepath.Join(home, "updates", rel.Version.String(), asset)
	}
	defer os.RemoveAll(update.UpdaterDir(home, req.ID))
	if err := waitsForJob(cmd, home, current.String(), plan, root); err != nil { // a job can start during the download
		return err
	}
	if exe != "" {
		ran, err := runNewUpdater(cmd, exe, home, req)
		if ran {
			if err != nil {
				return err
			}
			return updated(cmd, out, home, rel.Version, done)
		}
		why = err.Error()
	}
	fmt.Fprintf(errOut, "The updater of v%s does not run (%s): this knoll installs it.\n", rel.Version, why)
	req.Updater, req.Fallback = executable(), why
	if err := update.WriteRun(home, update.NewRunFile(req, time.Now())); err != nil {
		return err
	}
	log, closeLog, err := openUpdaterLog(home)
	if err != nil {
		return err
	}
	defer closeLog()
	u := &update.Updater{Home: home, Req: req, Token: token, Log: log, Print: func(s string) { fmt.Fprintln(errOut, s) },
		Exe: req.Updater, Version: buildinfo.Version}
	if err := u.Run(cmd.Context()); err != nil {
		if r := u.RunFile().Run; r.Result != "" {
			return errors.New(r.Result)
		}
		return err
	}
	return updated(cmd, out, home, rel.Version, done)
}

// jobCheckTimeout is the time of one look at the jobs of the running Knoll: one that hangs must not stop its update.
var jobCheckTimeout = 5 * time.Second

// waitsForJob is why the update of version from must not run now: it restarts the running Knoll of home, which has a job
// that the restart cancels. The rule and the limit are the ones of Update now. A Knoll that does not answer in time, or
// that has no job list, has no job to wait for. The running Knoll still takes new jobs after this look.
func waitsForJob(cmd *cobra.Command, home, from string, plan update.Plan, root *update.RootStep) error {
	ctx := cmd.Context()
	restarts := root != nil && len(root.Units) > 0 || plan.Method == model.UpdateMethodDeb && update.UserServiceActive(ctx, cliRun)
	if !restarts {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, jobCheckTimeout)
	defer cancel()
	unknown := func(err error) error {
		fmt.Fprintln(cmd.ErrOrStderr(), "knoll: cannot read the jobs of the running Knoll:", err)
		return nil
	}
	api, err := localServer(home)
	if api == nil || err != nil {
		return nil
	}
	id, err := os.ReadFile(filepath.Join(home, "node-id"))
	if err != nil {
		return unknown(err)
	}
	node, c := strings.TrimSpace(string(id)), apiclient.New(api.url, api.token)
	js, err := c.Jobs(ctx, node) // not through the node list: the hub asks every relay for it
	if e, ok := errors.AsType[*net.OpError](err); ok && e.Op == "dial" {
		return nil // no Knoll runs
	}
	if apiclient.IsNotFound(err) {
		if _, nodeErr := c.NodeInfo(ctx, node); apiclient.IsNotFound(nodeErr) {
			return nil // no runner: no jobs
		}
	}
	if err != nil {
		return unknown(err)
	}
	now := time.Now()
	over := update.ReadWait(home).Over(from, now)
	if j, ok := jobs.RestartBlocker(js, now); ok && !over {
		return update.Refuse(home, from, jobs.Waiting(j), now)
	}
	if over && len(jobs.Lost(js)) > 0 {
		fmt.Fprintln(cmd.ErrOrStderr(), jobs.WaitOver+".")
	}
	noteLostJobs(cmd.ErrOrStderr(), js, over)
	return nil
}

// updated ends a successful `knoll update`.
func updated(cmd *cobra.Command, out io.Writer, home string, v update.Version, done string) error {
	os.RemoveAll(filepath.Join(home, "updates", v.String()))
	fmt.Fprintln(out, done)
	serveNotice(cmd, out, home, v)
	return nil
}

// cliNewUpdater prepares the updater of rel for run id: the staged binary, or the CLI archive of rel (archive).
// It returns "" and why when this knoll must install. err is only a stop (Ctrl-C).
func cliNewUpdater(cmd *cobra.Command, home, id string, plan update.Plan, src *update.Source, rel *update.Release,
	sums map[string]string, file string, staged *update.Staged) (exe, why, archive string, err error) {
	ctx, errOut := cmd.Context(), cmd.ErrOrStderr()
	us := update.UpdaterSource{}
	if staged != nil && staged.Updater() != "" {
		us.Binary = staged.Updater()
	} else {
		dir := filepath.Join(home, "updates", rel.Version.String())
		path, why, err := src.FetchUpdater(ctx, plan, rel, sums, file, dir, func(name string) update.ProgressFunc {
			fmt.Fprintf(errOut, "Downloading %s (the updater of v%s)\n", name, rel.Version)
			return downloadProgress(errOut)
		})
		if err != nil || why != "" {
			return "", why, "", err
		}
		if path == "" {
			return "", "no file of v" + rel.Version.String() + " has an updater for this system", "", nil
		}
		us.Archive = path
	}
	exe, err = update.PrepareUpdater(ctx, home, id, us, rel.Version, plan.GOOS)
	if err != nil {
		if ctx.Err() != nil {
			return "", "", us.Archive, ctx.Err()
		}
		return "", err.Error(), us.Archive, nil
	}
	return exe, "", us.Archive, nil
}

// runNewUpdater runs the updater of the new version in the foreground. ran is false when it did not
// take the run: then this knoll installs, and err tells why.
func runNewUpdater(cmd *cobra.Command, exe, home string, req update.RunRequest) (ran bool, err error) {
	req.Updater = exe
	if err := update.WriteRun(home, update.NewRunFile(req, time.Now())); err != nil {
		return false, err
	}
	c := exec.Command(exe, append(update.UpdaterArgs(home, req.ID), "--foreground")...)
	c.Stdout, c.Stderr = cmd.ErrOrStderr(), cmd.ErrOrStderr()
	runErr := c.Run()
	f, err := update.ReadRun(home, req.ID)
	switch {
	case err != nil || f.UpdaterPID == 0:
		return false, fmt.Errorf("it did not start: %v", runErr)
	case f.Run.State == model.UpdateRunRunning:
		return true, fmt.Errorf("the updater of v%s stopped before its end (%v): see %s", req.To, runErr, update.UpdaterLog(home))
	case f.Run.State != model.UpdateRunSucceeded:
		return true, errors.New(f.Run.Result)
	}
	return true, nil
}

// serveNotice tells about a `knoll serve` that still runs the old version.
func serveNotice(cmd *cobra.Command, out io.Writer, home string, v update.Version) {
	if api, _ := runningServer(cmd.Context(), home); api != nil {
		fmt.Fprintf(out, "A `knoll serve` runs at %s: restart it (or its service) to use v%s.\n", api.url, v)
	}
}

// cliPlan is how this knoll was installed, cliSource reads the releases, cliDebAccess is how the .deb gets root, and
// cliRun runs systemctl (nil: update.ExecRunner). Tests replace them.
var (
	cliPlan = func() (update.Plan, error) {
		env, err := update.HostEnv(false, "")
		if err != nil {
			return update.Plan{}, err
		}
		return update.Detect(env), nil
	}
	cliSource    = update.NewSource
	cliDebAccess = func(cmd *cobra.Command) update.DebAccess {
		return update.ChooseDebAccess(cmd.Context(), nil, update.HostDebSystem(cliRoot, stdinTerminal(cmd)), true)
	}
	cliRun update.Runner
)

// cliRoot is the root helper of this machine for `knoll update`.
var cliRoot = &update.Root{}

// stdinTerminal reports whether sudo can ask for a password on stdin.
func stdinTerminal(cmd *cobra.Command) bool {
	f, ok := cmd.InOrStdin().(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// debWay names how the .deb gets root.
func debWay(a update.DebAccess) string {
	switch a.Way {
	case update.DebRootHelper:
		return "the Knoll root helper (no password)"
	case update.DebSetup:
		return "the Knoll root helper, after its one-time setup (asks for your password once)"
	case update.DebPasswordless:
		return "pkexec and knoll-update-helper (no password: polkit rule)"
	case update.DebSudo:
		return "sudo -n"
	}
	return "nothing yet: run " + update.ManualCommand + " in a terminal once"
}

// cliRootStep is the root step of the system install of plan for `knoll update`: sudo may ask for the
// password of the one-time setup when stdin is a terminal.
func cliRootStep(cmd *cobra.Command, plan update.Plan, home string) *update.RootStep {
	sys := update.HostRootSystem(cliRoot, plan.Target, stdinTerminal(cmd))
	root, err := update.NewRootStep(cmd.Context(), nil, plan, home, sys, update.HostUnits(nil), os.Getpid(), true)
	if err != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), "knoll:", err)
	}
	return root
}

// rootWay names how a system install gets root.
func rootWay(s *update.RootStep) string {
	switch {
	case s.Way == update.RootHelper:
		return "the Knoll root helper (no password)"
	case s.Way == update.RootSetup && s.Prompt:
		return "the Knoll root helper, after its one-time setup (asks for your password once)"
	case s.Way == update.RootSetup:
		return "the Knoll root helper, after its one-time setup (no password: sudo -n works)"
	case s.Way == update.RootSudo:
		return "sudo -n (no password: a sudo rule allows it)"
	}
	return "nothing yet: run " + update.ManualCommand + " in a terminal once"
}

func published(r *update.Release) string {
	if r.PublishedAt.IsZero() {
		return ""
	}
	return ", " + r.PublishedAt.Local().Format("2006-01-02")
}

// downloadProgress rewrites one line with the percent on a terminal; elsewhere it prints the end only.
func downloadProgress(w io.Writer) update.ProgressFunc {
	tty := isTerminal(w)
	var last time.Time
	return func(done, total int64) {
		end := total > 0 && done == total
		if (!tty && !end) || (time.Since(last) < 200*time.Millisecond && !end) {
			return
		}
		last = time.Now()
		line := fmt.Sprintf("  %.1f MB", float64(done)/1e6)
		if total > 0 {
			line = fmt.Sprintf("  %3.0f%%  %.1f of %.1f MB", float64(done)*100/float64(total), float64(done)/1e6, float64(total)/1e6)
		}
		if tty {
			fmt.Fprintf(w, "\r\033[K%s", line)
			if end {
				fmt.Fprintln(w)
			}
			return
		}
		fmt.Fprintln(w, line)
	}
}

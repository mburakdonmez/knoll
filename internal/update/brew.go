package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// DefaultTap is the tap of the Knoll formula and cask.
const DefaultTap = "mburakdonmez/knoll"

// BrewTokenEnv is the GitHub token of Homebrew; the download strategy of a private tap sends it.
const BrewTokenEnv = "HOMEBREW_GITHUB_API_TOKEN"

// privateStrategy is the download strategy of a tap whose files are in a private GitHub repository
// (packaging/homebrew). Without BrewTokenEnv it stops each download, also of a file in the cache.
const privateStrategy = "GitHubPrivateReleaseDownloadStrategy"

// Steps of an update run (model.ProgressStep.ID).
const (
	StepFetch       = "fetch"        // the manager downloads and checks the release (before the updater)
	StepStage       = "stage"        // the manager unpacks the new version and checks it (before the updater)
	StepWait        = "wait"         // the app quits
	StepBackup      = "backup"       // a copy of the old version
	StepBrewUpdate  = "brew_update"  // brew update
	StepDownload    = "download"     // brew downloads the new version
	StepInstall     = "install"      // brew upgrade, dpkg, or the swap of the files
	StepVerify      = "verify"       // the new files have the new version
	StepQuarantine  = "quarantine"   // the quarantine of the new app is removed
	StepServices    = "services"     // system install: the system services of the binary restart and answer
	StepStart       = "start"        // the new version starts and answers
	StepRestore     = "restore"      // rollback: the old version is back in place
	StepServicesOld = "services_old" // rollback: the system services restart on the old version
	StepStartOld    = "start_old"    // rollback: the old version starts and answers
)

// BrewInstall is the Homebrew installation that holds this Knoll.
type BrewInstall struct {
	Prefix string // the Homebrew prefix, with Cellar, Caskroom and opt
	Brew   string // the brew program; "" when none was found
	Tap    string // the tap of the formula or cask; "" is DefaultTap
}

func (b BrewInstall) tap() string {
	if b.Tap == "" {
		return DefaultTap
	}
	return b.Tap
}

func (b BrewInstall) name() string { return b.tap() + "/knoll" }

func (b BrewInstall) command(k Kind) string {
	return "brew upgrade " + brewKindFlag(k) + " " + b.name()
}

// CaskNeedsToken reports whether the cask in the tap downloads with privateStrategy, so that brew needs
// BrewTokenEnv. A tap that Knoll does not find needs one when it is DefaultTap: its cask always does.
func (b BrewInstall) CaskNeedsToken() bool {
	user, repo, _ := strings.Cut(b.tap(), "/")
	tap := filepath.Join("Library", "Taps", strings.ToLower(user), "homebrew-"+strings.ToLower(repo), "Casks")
	// The taps are in the repository of brew: the prefix, or <prefix>/Homebrew for /usr/local.
	for _, repository := range []string{b.Prefix, filepath.Join(b.Prefix, "Homebrew")} {
		for _, f := range []string{filepath.Join(repository, tap, "knoll.rb"), filepath.Join(repository, tap, "w", "knoll.rb")} {
			if data, err := os.ReadFile(f); err == nil {
				return strings.Contains(string(data), privateStrategy)
			}
		}
	}
	return b.tap() == DefaultTap
}

func brewKindFlag(k Kind) string {
	if k == KindBrewCask {
		return "--cask"
	}
	return "--formula"
}

// FormulaBin is the knoll of the newest installed formula: the link in opt.
func (b BrewInstall) FormulaBin() string {
	return filepath.Join(b.Prefix, "opt", "knoll", "bin", "knoll")
}

// brewPlan finds a formula (exe in Cellar) or a cask (Knoll.app in the appdir of a Caskroom).
func brewPlan(e Env, exe string) (Plan, bool) {
	plan := func(kind Kind, target, prefix, receipt string) (Plan, bool) {
		return Plan{
			Method: model.UpdateMethodHomebrew, Kind: kind, Target: target, Detail: "Installed with Homebrew",
			Brew:    BrewInstall{Prefix: prefix, Brew: findBrew(prefix), Tap: receiptTap(receipt)},
			restart: e.Service,
		}, true
	}
	slash := filepath.ToSlash(exe)
	if i := strings.Index(slash, "/Cellar/knoll/"); i > 0 {
		prefix := filepath.FromSlash(slash[:i])
		version, _, _ := strings.Cut(slash[i+len("/Cellar/knoll/"):], "/")
		return plan(KindBrewFormula, exe, prefix, filepath.Join(prefix, "Cellar", "knoll", version, "INSTALL_RECEIPT.json"))
	}
	if i := strings.Index(slash, "/Caskroom/knoll/"); i > 0 {
		prefix := filepath.FromSlash(slash[:i])
		return plan(KindBrewCask, exe, prefix, caskReceipt(prefix))
	}
	// A cask moves Knoll.app to its appdir (default /Applications) and keeps its record in Caskroom.
	if e.GOOS != "darwin" {
		return Plan{}, false
	}
	bundle, ok := appBundle(exe)
	if !ok || filepath.Base(bundle) != "Knoll.app" {
		return Plan{}, false
	}
	for _, prefix := range brewPrefixes(e) {
		if !exists(filepath.Join(prefix, "Caskroom", "knoll")) {
			continue
		}
		parent := filepath.Dir(bundle)
		if appdir := caskAppdir(prefix); appdir != "" {
			if filepath.Clean(appdir) != parent {
				continue // the cask of this prefix lives in another appdir
			}
		} else if parent != "/Applications" && filepath.Base(parent) != "Applications" {
			continue
		}
		return plan(KindBrewCask, bundle, prefix, caskReceipt(prefix))
	}
	return Plan{}, false
}

// brewPrefixes is $HOMEBREW_PREFIX (set by `brew shellenv`), then the standard prefixes.
func brewPrefixes(e Env) []string {
	var out []string
	for _, p := range append([]string{e.Getenv("HOMEBREW_PREFIX")}, e.BrewPrefixes...) {
		if p != "" && !containsString(out, filepath.Clean(p)) {
			out = append(out, filepath.Clean(p))
		}
	}
	return out
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func caskReceipt(prefix string) string {
	return filepath.Join(prefix, "Caskroom", "knoll", ".metadata", "INSTALL_RECEIPT.json")
}

// caskAppdir is the appdir that the cask was installed with ("" when unknown).
func caskAppdir(prefix string) string {
	b, err := os.ReadFile(filepath.Join(prefix, "Caskroom", "knoll", ".metadata", "config.json"))
	if err != nil {
		return ""
	}
	var c map[string]struct {
		Appdir string `json:"appdir"`
	}
	if json.Unmarshal(b, &c) != nil {
		return ""
	}
	// --appdir on the command line, then HOMEBREW_CASK_OPTS, then the default.
	for _, k := range []string{"explicit", "env", "default"} {
		if d := c[k].Appdir; d != "" {
			return d
		}
	}
	return ""
}

var tapName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// receiptTap reads source.tap of an INSTALL_RECEIPT.json; DefaultTap when it has none.
func receiptTap(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return DefaultTap
	}
	var r struct {
		Source struct {
			Tap string `json:"tap"`
		} `json:"source"`
	}
	if json.Unmarshal(b, &r) != nil || !tapName.MatchString(r.Source.Tap) {
		return DefaultTap
	}
	return r.Source.Tap
}

// findBrew is the brew of prefix, else brew on PATH, else a standard one; "" when none exists.
// The brew of the prefix comes first: another brew would upgrade another installation.
func findBrew(prefix string) string {
	if b := filepath.Join(prefix, "bin", "brew"); isExecutable(b) {
		return b
	}
	if b, err := exec.LookPath("brew"); err == nil {
		return b
	}
	for _, b := range []string{"/opt/homebrew/bin/brew", "/usr/local/bin/brew", "/home/linuxbrew/.linuxbrew/bin/brew"} {
		if isExecutable(b) {
			return b
		}
	}
	return ""
}

func isExecutable(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0
}

// brewEnv is environ for brew: auto-update allowed, no questions or hints, and the
// token for a private tap. A token in environ stays when token is "".
func brewEnv(environ []string, token string) []string {
	drop := map[string]bool{"HOMEBREW_NO_AUTO_UPDATE": true, "NONINTERACTIVE": true, "HOMEBREW_NO_ENV_HINTS": true}
	if token != "" {
		drop[BrewTokenEnv] = true
	}
	var env []string
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if !drop[k] {
			env = append(env, kv)
		}
	}
	env = append(env, "NONINTERACTIVE=1", "HOMEBREW_NO_ENV_HINTS=1")
	if token != "" {
		env = append(env, BrewTokenEnv+"="+token)
	}
	return env
}

// brewCommands are `brew update --quiet` and the `brew upgrade` of p.
func brewCommands(p Plan, env []string) (update, upgrade Command) {
	update = Command{Path: p.Brew.Brew, Args: []string{"update", "--quiet"}, Env: env}
	upgrade = Command{Path: p.Brew.Brew, Args: []string{"upgrade", brewKindFlag(p.Kind), p.Brew.name()}, Env: env}
	return update, upgrade
}

var (
	brewPercent  = regexp.MustCompile(`(?:^|[\s#])(\d{1,3}(?:\.\d+)?)%\s*$`)
	brewOutdated = regexp.MustCompile(`^==> Upgrading \d+ outdated`) // the list before the downloads
)

// parseBrewLine reads one line of brew output: a download percent (curl
// progress bar), or the start of the install. percent is -1 when the line has none.
func parseBrewLine(line string) (percent float64, installing bool) {
	s := strings.TrimSpace(line)
	for _, p := range []string{"==> Upgrading", "==> Installing", "==> Pouring", "==> Moving App", "==> Linking"} {
		if strings.HasPrefix(s, p) && !brewOutdated.MatchString(s) {
			return -1, true
		}
	}
	if m := brewPercent.FindStringSubmatch(s); m != nil {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil && v <= 100 {
			return v, false
		}
	}
	return -1, false
}

// PkgRun runs the package manager of a homebrew or deb Plan.
type PkgRun struct {
	Run     Runner   // nil: ExecRunner
	Environ []string // nil: os.Environ()
	Token   string   // GitHub token for a private tap (HOMEBREW_GITHUB_API_TOKEN)
	// Sum is the SHA-256 of the cask .dmg or the formula archive in the signed SHA256SUMS.
	Sum  string
	Line func(string)
	// Step reports progress: the step id (Step*) and its percent, -1 when unknown.
	Step func(id string, percent float64)
	// Bytes reports the download of step id: the bytes so far and the size (0 when unknown).
	Bytes func(id string, done, total int64)
	HTTP  *http.Client // the download before brew; nil: no timeout
	File  string       // the formula archive that the manager downloaded and checked; "" when none
	Root  *Root        // the root helper (DebRootHelper)
}

func (r PkgRun) runner() Runner {
	if r.Run == nil {
		return ExecRunner
	}
	return r.Run
}

func (r PkgRun) step(id string, percent float64) {
	if r.Step != nil {
		r.Step(id, percent)
	}
}

func (r PkgRun) line(s string) {
	if r.Line != nil {
		r.Line(s)
	}
}

// Brew upgrades the formula or cask of p with brew and checks that the new knoll reports v.
// app is where brew put the new app (cask), else "".
func (r PkgRun) Brew(ctx context.Context, p Plan, v Version) (app string, err error) {
	if p.Brew.Brew == "" {
		return "", fmt.Errorf("Homebrew (brew) is not found: run %s", p.Command(""))
	}
	environ := r.Environ
	if environ == nil {
		environ = os.Environ()
	}
	run := r.runner()
	update, upgrade := brewCommands(p, brewEnv(environ, r.Token))
	cask := p.Kind == KindBrewCask
	noQuarantine := false
	if cask {
		if r.Sum == "" {
			return "", errors.New("no SHA-256 of the cask file from the signed SHA256SUMS")
		}
		// Older brews have --no-quarantine; brew 7 does not. Without it, Knoll removes the quarantine itself.
		help, _ := output(ctx, run, Command{Path: p.Brew.Brew, Args: []string{"upgrade", "--help"}, Env: upgrade.Env})
		if strings.Contains(help, "--no-quarantine") {
			noQuarantine = true
			n := len(upgrade.Args)
			upgrade.Args = append(append(append([]string(nil), upgrade.Args[:n-1]...), "--no-quarantine"), upgrade.Args[n-1])
		}
	}
	r.step(StepBrewUpdate, -1)
	// A failed `brew update` (another broken tap, no network for one tap) does not stop the
	// upgrade: the version check below tells when the tap was not updated.
	updateErr := runTail(ctx, run, update, r.line)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	r.step(StepDownload, -1)
	if err := r.predownload(ctx, run, p, upgrade.Env, v); err != nil {
		return "", err
	}
	installing := false
	app = p.Target
	err = runTail(ctx, run, upgrade, func(s string) {
		r.line(s)
		if m := brewMovedApp.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
			app = m[1] // the exact path brew moved the app to
		}
		pct, inst := parseBrewLine(s)
		switch {
		case inst && !installing:
			installing = true
			r.step(StepInstall, -1)
		case pct >= 0 && !installing:
			r.step(StepDownload, pct)
		}
	})
	if err != nil {
		return app, fmt.Errorf("Homebrew could not upgrade Knoll: %w", err)
	}
	r.step(StepVerify, -1)
	if cask {
		err = r.checkCask(ctx, run, p, upgrade.Env, app, v)
	} else {
		err = checkVersionRun(ctx, run, p.Brew.FormulaBin(), v)
	}
	if err != nil {
		if updateErr != nil {
			return app, fmt.Errorf("%w (brew update failed: %v)", err, updateErr)
		}
		return app, fmt.Errorf("%w: the tap %s may not have v%s yet", err, p.Brew.name(), v)
	}
	if cask {
		r.step(StepQuarantine, -1)
		if !noQuarantine {
			// Brew quarantines the new app, and Knoll is not notarized yet: macOS would refuse to start it.
			if err := RemoveQuarantine(ctx, run, app, r.line); err != nil {
				return app, err
			}
		}
	}
	if !cask {
		app = ""
	}
	return app, nil
}

// brewFile is the file of the formula or cask in the tap: what `brew upgrade` downloads.
type brewFile struct {
	Version string
	URL     string
	Sum     string // SHA-256 in the tap; "no_check" when the cask has none
	Cache   string // where brew looks for the file (`brew --cache`)
}

// brewInfoJSON is the part of `brew info --json=v2` that Knoll reads.
type brewInfoJSON struct {
	Formulae []struct {
		Versions struct {
			Stable string `json:"stable"`
		} `json:"versions"`
		URLs struct {
			Stable struct {
				URL      string `json:"url"`
				Checksum string `json:"checksum"`
			} `json:"stable"`
		} `json:"urls"`
		Installed []struct {
			Version string `json:"version"`
		} `json:"installed"`
		LinkedKeg string `json:"linked_keg"` // the installed version in opt
	} `json:"formulae"`
	Casks []struct {
		Version   string `json:"version"`
		URL       string `json:"url"`
		Sha256    string `json:"sha256"`
		Installed string `json:"installed"` // the installed version; null when none
	} `json:"casks"`
}

// readBrewInfo runs `brew info --json=v2` for the formula or cask of p.
func readBrewInfo(ctx context.Context, run Runner, p Plan, env []string) (brewInfoJSON, error) {
	flag := brewKindFlag(p.Kind)
	out, err := output(ctx, run, Command{Path: p.Brew.Brew, Args: []string{"info", "--json=v2", flag, p.Brew.name()}, Env: env})
	if err != nil {
		return brewInfoJSON{}, fmt.Errorf("brew info: %w", err)
	}
	var info brewInfoJSON
	i := strings.IndexByte(out, '{') // stdout and stderr are one stream: a warning can come first
	if i < 0 || json.NewDecoder(strings.NewReader(out[i:])).Decode(&info) != nil {
		return brewInfoJSON{}, errors.New("brew info: no JSON")
	}
	if !(p.Kind == KindBrewCask && len(info.Casks) == 1) && !(p.Kind == KindBrewFormula && len(info.Formulae) == 1) {
		return brewInfoJSON{}, fmt.Errorf("brew info has no %s %s", flag, p.Brew.name())
	}
	return info, nil
}

// brewListed is the version of the formula or cask of p that Homebrew lists as installed.
func brewListed(ctx context.Context, run Runner, p Plan, env []string) (string, error) {
	info, err := readBrewInfo(ctx, run, p, env)
	if err != nil {
		return "", err
	}
	v := ""
	if p.Kind == KindBrewCask {
		v = info.Casks[0].Installed
	} else if f := info.Formulae[0]; f.LinkedKeg != "" {
		v = f.LinkedKeg
	} else if n := len(f.Installed); n > 0 {
		v = f.Installed[n-1].Version
	}
	if v == "" {
		return "", fmt.Errorf("Homebrew lists no installed %s", p.Brew.name())
	}
	return v, nil
}

// brewInfo reads the file of the formula or cask of p: `brew info --json=v2` and `brew --cache`.
func brewInfo(ctx context.Context, run Runner, p Plan, env []string) (brewFile, error) {
	info, err := readBrewInfo(ctx, run, p, env)
	if err != nil {
		return brewFile{}, err
	}
	var f brewFile
	if p.Kind == KindBrewCask {
		c := info.Casks[0]
		f = brewFile{Version: c.Version, URL: c.URL, Sum: c.Sha256}
	} else {
		s := info.Formulae[0]
		f = brewFile{Version: s.Versions.Stable, URL: s.URLs.Stable.URL, Sum: s.URLs.Stable.Checksum}
	}
	flag := brewKindFlag(p.Kind)
	cache, err := output(ctx, run, Command{Path: p.Brew.Brew, Args: []string{"--cache", flag, p.Brew.name()}, Env: env})
	if err != nil {
		return brewFile{}, fmt.Errorf("brew --cache: %w", err)
	}
	f.Cache = strings.TrimSpace(lastLine(cache))
	if !filepath.IsAbs(f.Cache) || f.URL == "" || f.Sum == "" {
		return brewFile{}, fmt.Errorf("brew names no file for v%s (cache %q)", f.Version, f.Cache)
	}
	return f, nil
}

// stallTimeout ends the download before brew when no byte came for this long: brew downloads then.
var stallTimeout = 30 * time.Second

// predownload downloads the file of v into the Homebrew cache before `brew upgrade`, with
// sizes and speed, and checks it against the signed SHA256SUMS. brew then finds it there.
// When this is not possible, brew downloads the file itself, and the step has no sizes.
func (r PkgRun) predownload(ctx context.Context, run Runner, p Plan, env []string, v Version) error {
	if r.Sum == "" {
		return nil
	}
	f, err := brewInfo(ctx, run, p, env)
	if err != nil {
		r.line(fmt.Sprintf("Homebrew downloads v%s: %v", v, err))
		return nil
	}
	if f.Version != v.String() {
		return nil // the tap does not have v yet: the version check after the upgrade tells
	}
	if f.Sum != "no_check" && !strings.EqualFold(f.Sum, r.Sum) {
		return fmt.Errorf("the SHA-256 of v%s in the tap %s does not match the signed SHA256SUMS", v, p.Brew.name())
	}
	asset := p.Asset(v)
	if VerifyFile(f.Cache, r.Sum) == nil {
		size := fileSize(f.Cache)
		r.bytes(StepDownload, size, size)
		r.line(asset + " is in the Homebrew cache already")
		return nil
	}
	if r.File != "" && VerifyFile(r.File, r.Sum) == nil {
		if err := os.MkdirAll(filepath.Dir(f.Cache), 0o755); err == nil && copyFile(r.File, f.Cache+".part", 0o644) == nil && os.Rename(f.Cache+".part", f.Cache) == nil {
			size := fileSize(f.Cache)
			r.bytes(StepDownload, size, size)
			r.line(fmt.Sprintf("Copied %s (downloaded by Knoll, SHA-256 OK) into the Homebrew cache", asset))
			return nil
		}
		os.Remove(f.Cache + ".part")
	}
	r.line(fmt.Sprintf("Downloading %s from %s", asset, urlHost(f.URL)))
	dctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := time.AfterFunc(stallTimeout, cancel)
	src := &Source{Token: githubToken(f.URL, getenv(env, BrewTokenEnv)), HTTP: r.HTTP}
	err = src.DownloadURL(dctx, f.URL, r.Sum, f.Cache, func(done, total int64) {
		stall.Reset(stallTimeout)
		r.bytes(StepDownload, done, total)
	})
	stall.Stop()
	if err != nil {
		os.Remove(f.Cache + ".part")
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if dctx.Err() != nil {
			err = fmt.Errorf("no data for %s", stallTimeout)
		}
		r.line(fmt.Sprintf("Knoll could not download %s (%v): Homebrew downloads it", asset, err))
		return nil
	}
	r.line(fmt.Sprintf("Downloaded %s (%.1f MB), SHA-256 OK", asset, float64(fileSize(f.Cache))/1e6))
	return nil
}

// githubToken is token for a GitHub URL (the API asset URL of a private release), else "".
func githubToken(rawURL, token string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || (u.Host != "api.github.com" && u.Host != "github.com") {
		return ""
	}
	return token
}

func urlHost(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		return u.Host
	}
	return rawURL
}

func fileSize(path string) int64 {
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}

func (r PkgRun) bytes(id string, done, total int64) {
	if r.Bytes != nil {
		r.Bytes(id, done, total)
	}
}

// RemoveQuarantine removes com.apple.quarantine from app and everything in it.
func RemoveQuarantine(ctx context.Context, run Runner, app string, line func(string)) error {
	if err := runTail(ctx, run, Command{Path: "/usr/bin/xattr", Args: []string{"-dr", "com.apple.quarantine", app}}, line); err != nil {
		return fmt.Errorf("remove the quarantine of %s: %w", app, err)
	}
	return nil
}

var brewMovedApp = regexp.MustCompile(`^==> Moving App '[^']*' to '(.+)'$`)

// checkCask checks the upgraded cask by reading files, without starting anything in the new app:
// the downloaded file has the checksum of the signed SHA256SUMS, the app signature verifies,
// and Info.plist names version v.
func (r PkgRun) checkCask(ctx context.Context, run Runner, p Plan, env []string, app string, v Version) error {
	dl, err := output(ctx, run, Command{Path: p.Brew.Brew, Args: []string{"--cache", "--cask", p.Brew.name()}, Env: env})
	if err != nil {
		return fmt.Errorf("find the cask download: %v", err)
	}
	if err := VerifyFile(strings.TrimSpace(lastLine(dl)), r.Sum); err != nil {
		return fmt.Errorf("the cask download does not match the signed SHA256SUMS: %w", err)
	}
	if err := runTail(ctx, run, Command{Path: "/usr/bin/codesign", Args: []string{"--verify", "--strict", app}}, nil); err != nil {
		return fmt.Errorf("the signature of the new app does not verify: %w", err)
	}
	plist := filepath.Join(app, "Contents", "Info.plist")
	read := func(key string) string {
		s, _ := output(ctx, run, Command{Path: "/usr/bin/plutil", Args: []string{"-extract", key, "raw", "-o", "-", plist}})
		return strings.TrimSpace(s)
	}
	short := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if got, full := read("CFBundleShortVersionString"), read("NSHumanReadableCopyright"); got != short || full != "Knoll v"+v.String() {
		return fmt.Errorf("%s names version %q (%q), want v%s", plist, got, full, v)
	}
	return nil
}

func lastLine(s string) string {
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// checkVersionRun runs bin --version with run and wants "knoll version v<v>".
func checkVersionRun(ctx context.Context, run Runner, bin string, v Version) error {
	got, err := output(ctx, run, Command{Path: bin, Args: []string{"--version"}})
	if err != nil {
		return fmt.Errorf("the new knoll (%s) does not run: %v", bin, err)
	}
	if want := "knoll version v" + v.String(); strings.TrimSpace(got) != want {
		return fmt.Errorf("%s reports %q, want %q", bin, got, want)
	}
	return nil
}

// RelaunchApp is the command that starts the app bundle again. In a hidden test run
// (KNOLL_DESKTOP_TEST_HIDDEN=1) it starts a new instance in the background, hidden,
// with the KNOLL_ and HOMEBREW_ variables of environ.
func RelaunchApp(app string, environ []string) Command {
	hidden := false
	var pass []string
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if kv == "KNOLL_DESKTOP_TEST_HIDDEN=1" {
			hidden = true
		}
		if strings.HasPrefix(k, "KNOLL_") || strings.HasPrefix(k, "HOMEBREW_") {
			pass = append(pass, kv)
		}
	}
	if !hidden {
		return Command{Path: "/usr/bin/open", Args: []string{app}}
	}
	args := []string{"-n", "-g", "-j"}
	for _, kv := range pass {
		args = append(args, "--env", kv)
	}
	return Command{Path: "/usr/bin/open", Args: append(args, app)}
}

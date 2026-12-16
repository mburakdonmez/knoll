package update

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Kind is how this copy of Knoll was installed.
type Kind string

// Installation kinds.
const (
	KindCLI             Kind = "cli"              // a standalone knoll binary (install.sh, install.ps1, a copy)
	KindMacApp          Kind = "macos-app"        // Knoll.app
	KindWindowsSetup    Kind = "windows-setup"    // the NSIS per-user install
	KindWindowsPortable Kind = "windows-portable" // the desktop .zip, unpacked anywhere
	KindAppImage        Kind = "appimage"         // $APPIMAGE
	KindDeb             Kind = "deb"              // the knoll package (dpkg)
	KindBrewFormula     Kind = "brew-formula"     // brew install --formula
	KindBrewCask        Kind = "brew-cask"        // brew install --cask
	KindContainer       Kind = "container"        // the knoll server image (docker compose)
	KindNone            Kind = ""                 // nothing Knoll can update
)

// ContainerCommand updates a docker compose deploy (deploy/compose).
const ContainerCommand = "docker compose pull && docker compose up -d"

// Env describes the running process for Detect.
type Env struct {
	GOOS, GOARCH string
	Exe          string // os.Executable with symlinks resolved
	Desktop      bool   // the desktop app, not the knoll binary
	Service      string // `knoll serve` under a service manager: the command that restarts it; "" otherwise
	Container    bool   // runs in a container (KNOLL_CONTAINER, /.dockerenv or /run/.containerenv)
	Getenv       func(string) string
	BrewPrefixes []string // Homebrew prefixes, for the cask check
	DpkgInfo     string   // /var/lib/dpkg/info
}

// Plan is what an update of this installation does.
type Plan struct {
	Method string // model.UpdateMethod*
	Kind   Kind
	Target string // what is replaced: the app bundle, install folder, AppImage or binary
	Detail string // one short line for the UI and the CLI
	GOOS   string
	GOARCH string
	Brew   BrewInstall // method homebrew

	restart string // method service, and homebrew or deb under a service manager: the command that restarts the service
}

// HostEnv is Env for this process; service is the restart command of a service ("" when none).
func HostEnv(desktop bool, service string) (Env, error) {
	exe, err := os.Executable()
	if err != nil {
		return Env{}, err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return Env{
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Exe: exe, Desktop: desktop, Service: service, Getenv: os.Getenv,
		Container:    os.Getenv("KNOLL_CONTAINER") != "" || exists("/.dockerenv") || exists("/run/.containerenv"),
		BrewPrefixes: []string{"/opt/homebrew", "/usr/local", "/home/linuxbrew/.linuxbrew"},
		DpkgInfo:     "/var/lib/dpkg/info",
	}, nil
}

func none(kind Kind, target, detail string) Plan {
	return Plan{Method: model.UpdateMethodNone, Kind: kind, Target: target, Detail: detail}
}

// Detect finds how this installation updates.
func Detect(e Env) Plan {
	if e.Getenv == nil {
		e.Getenv = func(string) string { return "" }
	}
	p := detect(e)
	p.GOOS, p.GOARCH = e.GOOS, e.GOARCH
	return p
}

func detect(e Env) Plan {
	exe := filepath.Clean(e.Exe)
	if p, ok := brewPlan(e, exe); ok {
		return p
	}
	if e.Container && !e.Desktop {
		return Plan{Method: model.UpdateMethodImage, Kind: KindContainer, Target: exe, Detail: "Runs in a container: pull the new image"}
	}
	if e.Desktop {
		switch e.GOOS {
		case "darwin":
			return macAppPlan(exe)
		case "windows":
			return windowsAppPlan(e, exe)
		default:
			return linuxAppPlan(e, exe)
		}
	}
	// The knoll binary that ships inside a desktop app follows the app.
	partOfApp := "This knoll is part of the Knoll app: update the app (Settings, Updates)"
	switch {
	case strings.Contains(filepath.ToSlash(exe), ".app/Contents/"):
		return none(KindNone, exe, partOfApp)
	case e.GOOS == "linux" && e.Getenv("APPDIR") != "" && strings.HasPrefix(exe, filepath.Clean(e.Getenv("APPDIR"))+string(filepath.Separator)):
		return none(KindNone, exe, partOfApp)
	case e.GOOS == "windows" && exists(filepath.Join(filepath.Dir(exe), "knoll-desktop.exe")):
		return none(KindNone, exe, partOfApp)
	}
	if e.GOOS == "linux" && dpkgOwns(e.DpkgInfo, exe) {
		return debPlan(e, exe)
	}
	if !canWriteDir(filepath.Dir(exe)) {
		if e.GOOS == "linux" || e.GOOS == "darwin" {
			// A root-owned binary (install.sh --system): a small root step replaces it (root.go).
			return Plan{Method: model.UpdateMethodSystem, Kind: KindCLI, Target: exe,
				Detail: fmt.Sprintf("Installed in %s: Knoll replaces it as root", filepath.Dir(exe)), restart: e.Service}
		}
		return none(KindCLI, exe, fmt.Sprintf("Knoll cannot write to %s: run the update as its owner (for example with sudo)", filepath.Dir(exe)))
	}
	if e.Service != "" {
		return Plan{Method: model.UpdateMethodService, Kind: KindCLI, Target: exe, Detail: "Runs as a service: restart it after the update", restart: e.Service}
	}
	return Plan{Method: model.UpdateMethodSelf, Kind: KindCLI, Target: exe}
}

// appBundle finds X.app from X.app/Contents/MacOS/<exe> or X.app/Contents/Resources/bin/knoll.
func appBundle(exe string) (string, bool) {
	i := strings.LastIndex(exe, ".app/Contents/")
	if i < 0 {
		return "", false
	}
	return exe[:i+len(".app")], true
}

func macAppPlan(exe string) Plan {
	bundle, ok := appBundle(exe)
	if !ok {
		return none(KindNone, exe, "This app is not in an app bundle (a development build)")
	}
	parent := filepath.Dir(bundle)
	if !canWriteDir(parent) || !canWriteDir(filepath.Join(bundle, "Contents")) {
		return none(KindMacApp, bundle, fmt.Sprintf("Knoll cannot write to %s: download the new version and replace the app", parent))
	}
	return Plan{Method: model.UpdateMethodSelf, Kind: KindMacApp, Target: bundle}
}

func windowsAppPlan(e Env, exe string) Plan {
	dir := filepath.Dir(exe)
	if e.GOARCH != "amd64" {
		return none(KindNone, dir, "No desktop app download exists for Windows on "+e.GOARCH)
	}
	if !canWriteDir(dir) {
		return none(KindWindowsPortable, dir, fmt.Sprintf("Knoll cannot write to %s: download the new version", dir))
	}
	if exists(filepath.Join(dir, "uninstall.exe")) {
		return Plan{Method: model.UpdateMethodSelf, Kind: KindWindowsSetup, Target: dir}
	}
	return Plan{Method: model.UpdateMethodSelf, Kind: KindWindowsPortable, Target: dir}
}

func linuxAppPlan(e Env, exe string) Plan {
	if img := e.Getenv("APPIMAGE"); img != "" {
		if e.GOARCH != "amd64" {
			return none(KindNone, img, "No AppImage download exists for "+e.GOARCH)
		}
		if !canWriteDir(filepath.Dir(img)) {
			return none(KindAppImage, img, fmt.Sprintf("Knoll cannot write to %s: download the new AppImage", filepath.Dir(img)))
		}
		return Plan{Method: model.UpdateMethodSelf, Kind: KindAppImage, Target: img}
	}
	if dpkgOwns(e.DpkgInfo, exe) {
		return debPlan(e, exe)
	}
	return none(KindNone, exe, "This app is not an AppImage or a package (a development build)")
}

func debPlan(e Env, exe string) Plan {
	if e.GOARCH != "amd64" {
		return none(KindDeb, "", "Installed with the knoll package; no package download exists for "+e.GOARCH)
	}
	return Plan{Method: model.UpdateMethodDeb, Kind: KindDeb, Target: exe, Detail: "Installed with the knoll package", restart: e.Service}
}

// dpkgOwns reports whether the knoll package installed path.
func dpkgOwns(info, path string) bool {
	if info == "" {
		return false
	}
	b, err := os.ReadFile(filepath.Join(info, "knoll.list"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == path {
			return true
		}
	}
	return false
}

// Asset is the release file this installation updates from.
func (p Plan) Asset(v Version) string {
	switch p.Kind {
	case KindMacApp:
		return "Knoll-" + v.String() + "-macos-universal.zip"
	case KindWindowsSetup:
		return "Knoll-" + v.String() + "-windows-amd64-setup.exe"
	case KindWindowsPortable:
		return "Knoll-" + v.String() + "-windows-amd64.zip"
	case KindAppImage:
		return "Knoll-" + v.String() + "-linux-x86_64.AppImage"
	case KindDeb:
		return "knoll_" + v.String() + "_amd64.deb"
	case KindBrewFormula: // the formula installs the CLI archive
		return "knoll_" + v.String() + "_" + p.GOOS + "_" + p.GOARCH + ".tar.gz"
	case KindBrewCask:
		return "Knoll-" + v.String() + "-macos-universal.dmg"
	case KindCLI:
		if p.GOOS == "windows" {
			return "knoll_" + v.String() + "_windows_" + p.GOARCH + ".zip"
		}
		return "knoll_" + v.String() + "_" + p.GOOS + "_" + p.GOARCH + ".tar.gz"
	}
	return ""
}

// Command is what the user runs to update; file is the downloaded .deb.
func (p Plan) Command(file string) string {
	switch p.Kind {
	case KindBrewFormula, KindBrewCask:
		return p.Brew.command(p.Kind)
	case KindContainer:
		return ContainerCommand
	case KindDeb:
		if file == "" {
			return ""
		}
		return "sudo dpkg -i " + shellQuote(file)
	}
	if p.Method == model.UpdateMethodService {
		return p.restart
	}
	return ""
}

// MethodLabel is the name of the method for the UI badge.
func (p Plan) MethodLabel() string {
	switch p.Method {
	case model.UpdateMethodSelf:
		return "Self"
	case model.UpdateMethodHomebrew:
		return "Homebrew"
	case model.UpdateMethodDeb:
		return "Debian package"
	case model.UpdateMethodService:
		return "Service"
	case model.UpdateMethodImage:
		return "Container"
	case model.UpdateMethodSystem:
		return "System"
	}
	return "Manual"
}

func shellQuote(s string) string {
	if strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+:@", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// canWriteDir reports whether this process can create files in dir.
func canWriteDir(dir string) bool {
	f, err := os.CreateTemp(dir, ".knoll-write-check-*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return true
}

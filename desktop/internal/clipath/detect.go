package clipath

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// DetectOptions describes the running app: where its bundled knoll is and
// which PATH a new terminal of this user gets.
func DetectOptions(ctx context.Context) (Options, error) {
	o := Options{GOOS: runtime.GOOS}
	home, err := os.UserHomeDir()
	if err != nil {
		return o, err
	}
	o.Home = home
	exe, err := appExe()
	if err != nil {
		return o, err
	}
	o.Source, o.PackagePath = locate(exe)
	o.PackageManaged = o.PackagePath != ""
	switch runtime.GOOS {
	case "darwin":
		o.SystemBinDir = "/usr/local/bin"
		o.PathEnv = loginPath(ctx)
	case "windows":
		o.LocalAppData = os.Getenv("LOCALAPPDATA")
		o.UserEnv = NewUserEnv()
	default:
		o.PathEnv = os.Getenv("PATH")
		if appDir := os.Getenv("APPDIR"); os.Getenv("APPIMAGE") != "" && appDir != "" {
			data := os.Getenv("XDG_DATA_HOME")
			if data == "" {
				data = filepath.Join(home, ".local", "share")
			}
			o.CopyDir = filepath.Join(data, "knoll", "bin") // not knoll-desktop/: WebKitGTK keeps its data there
			o.PathEnv = withoutDir(o.PathEnv, filepath.Join(appDir, "usr", "bin"))
		}
	}
	return o, nil
}

// Bundled is the knoll binary of this app (the bundled one, or /usr/bin/knoll of the package); "" when none.
func Bundled() string {
	exe, err := appExe()
	if err != nil {
		return ""
	}
	src, pkg := locate(exe)
	if pkg != "" {
		return pkg
	}
	return src
}

func appExe() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return exe, nil
}

// locate finds the knoll binary inside the app of exe (source), or the package's binary (pkg).
func locate(exe string) (source, pkg string) {
	exeDir := filepath.Dir(exe)
	sibling := func(name string) string {
		// On a case-insensitive disk "knoll" next to Knoll.app's "Knoll" is the app itself.
		if strings.EqualFold(filepath.Base(exe), name) {
			return ""
		}
		return existing(filepath.Join(exeDir, name))
	}
	switch runtime.GOOS {
	case "darwin":
		if s := existing(filepath.Join(exeDir, "..", "Resources", "bin", "knoll")); s != "" {
			return s, ""
		}
		return sibling("knoll"), ""
	case "windows":
		return sibling("knoll.exe"), ""
	}
	switch appDir := os.Getenv("APPDIR"); {
	case os.Getenv("APPIMAGE") != "" && appDir != "":
		return existing(filepath.Join(appDir, "usr", "bin", "knoll")), ""
	case exeDir == "/usr/bin" && existing("/usr/bin/knoll") != "":
		return "", "/usr/bin/knoll"
	}
	return sibling("knoll"), ""
}

func existing(p string) string {
	p = filepath.Clean(p)
	if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
		return p
	}
	return ""
}

// loginPath is the PATH of a new login shell. An app started from Finder
// gets a short PATH, so its own environment does not show what terminals use.
func loginPath(ctx context.Context) string {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// printenv prints the exported, colon-separated PATH in every shell, fish included.
	cmd := exec.CommandContext(ctx, shell, "-l", "-c", "/usr/bin/printenv PATH")
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return os.Getenv("PATH")
	}
	return strings.TrimSpace(string(out))
}

func withoutDir(pathEnv, dir string) string {
	var kept []string
	for _, d := range filepath.SplitList(pathEnv) {
		if filepath.Clean(d) != filepath.Clean(dir) {
			kept = append(kept, d)
		}
	}
	return strings.Join(kept, string(os.PathListSeparator))
}

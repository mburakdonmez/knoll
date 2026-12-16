package update

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func touch(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDetect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses Unix permissions")
	}
	tmp := t.TempDir()
	noBrew := []string{filepath.Join(tmp, "no-brew")}
	getenv := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	v := Version{Minor: 2, Patch: 91}

	app := touch(t, filepath.Join(tmp, "apps", "Knoll.app", "Contents", "MacOS", "Knoll"))
	ro := filepath.Join(tmp, "ro")
	roApp := touch(t, filepath.Join(ro, "Knoll.app", "Contents", "MacOS", "Knoll"))
	os.Chmod(ro, 0o555)
	t.Cleanup(func() { os.Chmod(ro, 0o755) })
	brewRoot := filepath.Join(tmp, "brew")
	touch(t, filepath.Join(brewRoot, "Caskroom", "knoll", "0.2.1", ".metadata"))
	caskApp := touch(t, filepath.Join(tmp, "Applications", "Knoll.app", "Contents", "MacOS", "Knoll"))
	appImage := touch(t, filepath.Join(tmp, "img", "Knoll-0.2.90-linux-x86_64.AppImage"))
	dpkg := filepath.Join(tmp, "dpkg")
	touch(t, filepath.Join(dpkg, "knoll.list"))
	os.WriteFile(filepath.Join(dpkg, "knoll.list"), []byte("/.\n/usr\n/usr/bin\n/usr/bin/knoll\n/usr/bin/knoll-desktop\n"), 0o644)
	cli := touch(t, filepath.Join(tmp, "bin", "knoll"))
	winApp := touch(t, filepath.Join(tmp, "Programs", "Knoll", "knoll-desktop.exe"))
	touch(t, filepath.Join(tmp, "Programs", "Knoll", "uninstall.exe"))
	portable := touch(t, filepath.Join(tmp, "portable", "knoll-desktop.exe"))
	winBundledCLI := touch(t, filepath.Join(tmp, "Programs", "Knoll", "knoll.exe"))

	cases := []struct {
		name       string
		env        Env
		method     string
		kind       Kind
		target     string
		asset      string
		command    string
		commandArg string
	}{
		{"macOS app", Env{GOOS: "darwin", GOARCH: "arm64", Exe: app, Desktop: true, BrewPrefixes: noBrew},
			model.UpdateMethodSelf, KindMacApp, filepath.Dir(filepath.Dir(filepath.Dir(app))), "Knoll-0.2.91-macos-universal.zip", "", ""},
		{"macOS app not writable", Env{GOOS: "darwin", GOARCH: "arm64", Exe: roApp, Desktop: true, BrewPrefixes: noBrew},
			model.UpdateMethodNone, KindMacApp, filepath.Join(ro, "Knoll.app"), "Knoll-0.2.91-macos-universal.zip", "", ""},
		{"macOS dev build", Env{GOOS: "darwin", GOARCH: "arm64", Exe: cli, Desktop: true, BrewPrefixes: noBrew},
			model.UpdateMethodNone, KindNone, cli, "", "", ""},
		{"Homebrew cask", Env{GOOS: "darwin", GOARCH: "arm64", Exe: caskApp, Desktop: true, BrewPrefixes: []string{brewRoot}},
			model.UpdateMethodHomebrew, KindBrewCask, filepath.Join(tmp, "Applications", "Knoll.app"), "Knoll-0.2.91-macos-universal.dmg", "brew upgrade --cask mburakdonmez/knoll/knoll", ""},
		{"Homebrew formula", Env{GOOS: "darwin", GOARCH: "arm64", Exe: "/opt/homebrew/Cellar/knoll/0.2.1/bin/knoll", BrewPrefixes: noBrew},
			model.UpdateMethodHomebrew, KindBrewFormula, "/opt/homebrew/Cellar/knoll/0.2.1/bin/knoll", "knoll_0.2.91_darwin_arm64.tar.gz", "brew upgrade --formula mburakdonmez/knoll/knoll", ""},
		{"Linuxbrew formula", Env{GOOS: "linux", GOARCH: "amd64", Exe: "/home/linuxbrew/.linuxbrew/Cellar/knoll/0.2.1/bin/knoll"},
			model.UpdateMethodHomebrew, KindBrewFormula, "/home/linuxbrew/.linuxbrew/Cellar/knoll/0.2.1/bin/knoll", "knoll_0.2.91_linux_amd64.tar.gz", "brew upgrade --formula mburakdonmez/knoll/knoll", ""},
		{"CLI inside the app", Env{GOOS: "darwin", GOARCH: "arm64", Exe: "/Applications/Knoll.app/Contents/Resources/bin/knoll", BrewPrefixes: noBrew},
			model.UpdateMethodNone, KindNone, "/Applications/Knoll.app/Contents/Resources/bin/knoll", "", "", ""},
		{"AppImage", Env{GOOS: "linux", GOARCH: "amd64", Exe: "/tmp/.mount_x/usr/bin/knoll-desktop", Desktop: true, Getenv: getenv(map[string]string{"APPIMAGE": appImage, "APPDIR": "/tmp/.mount_x"})},
			model.UpdateMethodSelf, KindAppImage, appImage, "Knoll-0.2.91-linux-x86_64.AppImage", "", ""},
		{"CLI inside the AppImage", Env{GOOS: "linux", GOARCH: "amd64", Exe: "/tmp/.mount_x/usr/bin/knoll", Getenv: getenv(map[string]string{"APPIMAGE": appImage, "APPDIR": "/tmp/.mount_x"})},
			model.UpdateMethodNone, KindNone, "/tmp/.mount_x/usr/bin/knoll", "", "", ""},
		{"deb app", Env{GOOS: "linux", GOARCH: "amd64", Exe: "/usr/bin/knoll-desktop", Desktop: true, DpkgInfo: dpkg},
			model.UpdateMethodDeb, KindDeb, "/usr/bin/knoll-desktop", "knoll_0.2.91_amd64.deb", "sudo dpkg -i /home/u/.knoll/updates/0.2.91/knoll_0.2.91_amd64.deb", "/home/u/.knoll/updates/0.2.91/knoll_0.2.91_amd64.deb"},
		{"deb CLI", Env{GOOS: "linux", GOARCH: "amd64", Exe: "/usr/bin/knoll", DpkgInfo: dpkg},
			model.UpdateMethodDeb, KindDeb, "/usr/bin/knoll", "knoll_0.2.91_amd64.deb", "sudo dpkg -i '/tmp/a b.deb'", "/tmp/a b.deb"},
		{"standalone CLI", Env{GOOS: "linux", GOARCH: "arm64", Exe: cli, DpkgInfo: dpkg},
			model.UpdateMethodSelf, KindCLI, cli, "knoll_0.2.91_linux_arm64.tar.gz", "", ""},
		{"standalone CLI on Windows", Env{GOOS: "windows", GOARCH: "amd64", Exe: cli},
			model.UpdateMethodSelf, KindCLI, cli, "knoll_0.2.91_windows_amd64.zip", "", ""},
		{"service", Env{GOOS: "linux", GOARCH: "amd64", Exe: cli, Service: "systemctl --user restart knoll.service"},
			model.UpdateMethodService, KindCLI, cli, "knoll_0.2.91_linux_amd64.tar.gz", "systemctl --user restart knoll.service", ""},
		{"CLI not writable (system install)", Env{GOOS: "linux", GOARCH: "amd64", Exe: filepath.Join(ro, "knoll")},
			model.UpdateMethodSystem, KindCLI, filepath.Join(ro, "knoll"), "knoll_0.2.91_linux_amd64.tar.gz", "", ""},
		{"CLI not writable on macOS (system install)", Env{GOOS: "darwin", GOARCH: "arm64", Exe: filepath.Join(ro, "knoll"), BrewPrefixes: noBrew},
			model.UpdateMethodSystem, KindCLI, filepath.Join(ro, "knoll"), "knoll_0.2.91_darwin_arm64.tar.gz", "", ""},
		{"CLI not writable on Windows", Env{GOOS: "windows", GOARCH: "amd64", Exe: filepath.Join(ro, "knoll.exe")},
			model.UpdateMethodNone, KindCLI, filepath.Join(ro, "knoll.exe"), "knoll_0.2.91_windows_amd64.zip", "", ""},
		{"Windows setup", Env{GOOS: "windows", GOARCH: "amd64", Exe: winApp, Desktop: true},
			model.UpdateMethodSelf, KindWindowsSetup, filepath.Dir(winApp), "Knoll-0.2.91-windows-amd64-setup.exe", "", ""},
		{"Windows portable", Env{GOOS: "windows", GOARCH: "amd64", Exe: portable, Desktop: true},
			model.UpdateMethodSelf, KindWindowsPortable, filepath.Dir(portable), "Knoll-0.2.91-windows-amd64.zip", "", ""},
		{"Windows arm64 app", Env{GOOS: "windows", GOARCH: "arm64", Exe: portable, Desktop: true},
			model.UpdateMethodNone, KindNone, filepath.Dir(portable), "", "", ""},
		{"CLI of the Windows app", Env{GOOS: "windows", GOARCH: "amd64", Exe: winBundledCLI},
			model.UpdateMethodNone, KindNone, winBundledCLI, "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := Detect(c.env)
			if p.Method != c.method || p.Kind != c.kind || p.Target != c.target {
				t.Fatalf("got method %q kind %q target %q (%s), want %q %q %q", p.Method, p.Kind, p.Target, p.Detail, c.method, c.kind, c.target)
			}
			if got := p.Asset(v); got != c.asset {
				t.Errorf("asset %q, want %q", got, c.asset)
			}
			if got := p.Command(c.commandArg); got != c.command {
				t.Errorf("command %q, want %q", got, c.command)
			}
			if p.Method == model.UpdateMethodNone && p.Detail == "" {
				t.Error("method none without a detail")
			}
		})
	}
}

func TestSystemdRestart(t *testing.T) {
	for cg, want := range map[string]string{
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/knoll.service\n": "systemctl --user restart knoll.service",
		"0::/system.slice/knoll-node.service\n":                                      "sudo systemctl restart knoll-node.service",
		"0::/init.scope\n":                                                           "restart the knoll service",
	} {
		if got := systemdRestart(cg); got != want {
			t.Errorf("systemdRestart(%q) = %q, want %q", cg, got, want)
		}
	}
}

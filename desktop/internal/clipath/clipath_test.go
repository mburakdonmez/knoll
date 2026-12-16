package clipath

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeExe(t *testing.T, p, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func readLink(t *testing.T, p string) string {
	t.Helper()
	dest, err := os.Readlink(p)
	if err != nil {
		t.Fatalf("readlink %s: %v", p, err)
	}
	return dest
}

func countMarker(t *testing.T, home string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, ".zprofile"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), ZprofileMarker)
}

// skipSymlinks: creating symlinks on Windows needs Developer Mode or admin rights.
func skipSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("macOS and Linux symlink logic")
	}
}

func macOptions(t *testing.T) Options {
	skipSymlinks(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	os.MkdirAll(home, 0o755)
	src := writeExe(t, filepath.Join(root, "Applications", "Knoll.app", "Contents", "Resources", "bin", "knoll"), "v1")
	return Options{GOOS: "darwin", Source: src, Home: home, PathEnv: "/usr/bin:/bin", SystemBinDir: filepath.Join(root, "usr-local-bin-missing")}
}

func TestMacInstallAddsLinkAndZprofileOnce(t *testing.T) {
	o := macOptions(t)
	os.WriteFile(filepath.Join(o.Home, ".zprofile"), []byte("export FOO=1"), 0o600) // no trailing newline
	link := filepath.Join(o.Home, ".local", "bin", "knoll")

	st := Apply(o, true)
	if st.State != StateInstalled || st.Path != link || st.Target != o.Source {
		t.Fatalf("install: %+v", st)
	}
	if got := readLink(t, link); got != o.Source {
		t.Fatalf("link -> %s", got)
	}
	if !strings.HasPrefix(st.PathNote, "Added ~/.local/bin") {
		t.Fatalf("note: %q", st.PathNote)
	}
	b, _ := os.ReadFile(filepath.Join(o.Home, ".zprofile"))
	if want := "export FOO=1\n" + zprofileLine + "\n"; string(b) != want {
		t.Fatalf(".zprofile = %q", b)
	}
	if fi, _ := os.Stat(filepath.Join(o.Home, ".zprofile")); fi.Mode().Perm() != 0o600 {
		t.Fatalf(".zprofile mode changed to %v", fi.Mode().Perm())
	}

	st = Apply(o, true)
	if st.State != StateInstalled || countMarker(t, o.Home) != 1 || strings.HasPrefix(st.PathNote, "Added") {
		t.Fatalf("second install: %+v, markers %d", st, countMarker(t, o.Home))
	}

	st = Apply(o, false)
	if st.State != StateRemoved || st.Enabled {
		t.Fatalf("uninstall: %+v", st)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("link still there: %v", err)
	}
	b, _ = os.ReadFile(filepath.Join(o.Home, ".zprofile"))
	if string(b) != "export FOO=1\n" {
		t.Fatalf(".zprofile after uninstall = %q", b)
	}
	if st := Apply(o, false); st.State != StateRemoved {
		t.Fatalf("second uninstall: %+v", st)
	}
}

func TestMacNoZprofileWhenLocalBinOnPath(t *testing.T) {
	o := macOptions(t)
	o.PathEnv = filepath.Join(o.Home, ".local", "bin") + ":/usr/bin"
	st := Apply(o, true)
	if st.State != StateInstalled || st.PathNote != "" {
		t.Fatalf("install: %+v", st)
	}
	if countMarker(t, o.Home) != 0 {
		t.Fatal(".zprofile changed although ~/.local/bin is on the PATH")
	}
}

func TestMacZprofileSymlinkStaysALink(t *testing.T) {
	o := macOptions(t)
	real := filepath.Join(o.Home, "dotfiles", "zprofile")
	writeExe(t, real, "# mine\n")
	os.Symlink(real, filepath.Join(o.Home, ".zprofile"))
	Apply(o, true)
	Apply(o, false)
	if fi, err := os.Lstat(filepath.Join(o.Home, ".zprofile")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf(".zprofile is no longer a link: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(real); string(b) != "# mine\n" {
		t.Fatalf("dotfile = %q", b)
	}
}

func TestMacUsesWritableSystemDirOnPath(t *testing.T) {
	o := macOptions(t)
	o.SystemBinDir = filepath.Join(filepath.Dir(o.Home), "usr-local-bin")
	os.MkdirAll(o.SystemBinDir, 0o755)
	o.PathEnv = o.SystemBinDir + ":/usr/bin"
	st := Apply(o, true)
	if st.Path != filepath.Join(o.SystemBinDir, "knoll") || countMarker(t, o.Home) != 0 {
		t.Fatalf("install: %+v", st)
	}
	Apply(o, false)
	if _, err := os.Lstat(st.Path); !os.IsNotExist(err) {
		t.Fatalf("system link still there: %v", err)
	}
}

func TestMacKeepsExistingLinkLocation(t *testing.T) {
	o := macOptions(t)
	first := Apply(o, true) // system dir missing: ~/.local/bin
	o.SystemBinDir = filepath.Join(filepath.Dir(o.Home), "usr-local-bin")
	os.MkdirAll(o.SystemBinDir, 0o755)
	o.PathEnv = o.SystemBinDir + ":/usr/bin"
	st := Apply(o, true)
	if st.Path != first.Path {
		t.Fatalf("link moved from %s to %s", first.Path, st.Path)
	}
	if _, err := os.Lstat(filepath.Join(o.SystemBinDir, "knoll")); !os.IsNotExist(err) {
		t.Fatal("second link created")
	}
}

func TestMacRetargetsLinkOfMovedApp(t *testing.T) {
	o := macOptions(t)
	link := filepath.Join(o.Home, ".local", "bin", "knoll")
	os.MkdirAll(filepath.Dir(link), 0o755)
	os.Symlink("/Users/x/Downloads/Knoll.app/Contents/Resources/bin/knoll", link)
	st := Apply(o, true)
	if st.State != StateInstalled || readLink(t, link) != o.Source {
		t.Fatalf("install: %+v -> %s", st, readLink(t, link))
	}
}

func TestUnixConflictLeavesForeignKnoll(t *testing.T) {
	for _, kind := range []string{"file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			o := macOptions(t)
			p := filepath.Join(o.Home, ".local", "bin", "knoll")
			if kind == "file" {
				writeExe(t, p, "installed by install.sh")
			} else {
				os.MkdirAll(filepath.Dir(p), 0o755)
				os.Symlink("/opt/knoll/knoll", p)
			}
			st := Apply(o, true)
			if st.State != StateConflict || st.Path != p || !strings.Contains(st.Message, "not installed by the Knoll app") {
				t.Fatalf("install: %+v", st)
			}
			if countMarker(t, o.Home) != 0 {
				t.Fatal(".zprofile changed on conflict")
			}
			st = Apply(o, false)
			if st.State != StateRemoved || st.Path != p {
				t.Fatalf("uninstall: %+v", st)
			}
			if _, err := os.Lstat(p); err != nil {
				t.Fatalf("foreign knoll removed: %v", err)
			}
			if kind == "file" {
				if b, _ := os.ReadFile(p); string(b) != "installed by install.sh" {
					t.Fatalf("foreign knoll changed: %q", b)
				}
			} else if readLink(t, p) != "/opt/knoll/knoll" {
				t.Fatal("foreign link changed")
			}
		})
	}
}

func TestUnixNoteWhenOtherKnollComesFirst(t *testing.T) {
	o := macOptions(t)
	other := writeExe(t, filepath.Join(filepath.Dir(o.Home), "opt", "knoll"), "other")
	o.PathEnv = filepath.Dir(other) + ":" + filepath.Join(o.Home, ".local", "bin")
	st := Apply(o, true)
	if st.State != StateInstalled || !strings.HasPrefix(st.PathNote, other+" comes first") {
		t.Fatalf("install: %+v", st)
	}
}

func TestUnsupportedWithoutBundledBinary(t *testing.T) {
	o := macOptions(t)
	o.Source = ""
	if st := Apply(o, true); st.State != StateUnsupported {
		t.Fatalf("install: %+v", st)
	}
	if countMarker(t, o.Home) != 0 {
		t.Fatal(".zprofile changed")
	}
}

func TestLinuxAppImageCopiesAndLinks(t *testing.T) {
	skipSymlinks(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	mount := filepath.Join(root, "tmp", ".mount_KnollAbc", "usr", "bin")
	o := Options{
		GOOS: "linux", Home: home, PathEnv: filepath.Join(home, ".local", "bin") + ":/usr/bin",
		Source:  writeExe(t, filepath.Join(mount, "knoll"), "v1"),
		CopyDir: filepath.Join(home, ".local", "share", "knoll", "bin"),
	}
	copyPath := filepath.Join(o.CopyDir, "knoll")
	link := filepath.Join(home, ".local", "bin", "knoll")

	st := Apply(o, true)
	if st.State != StateInstalled || st.Path != link || st.Target != copyPath || st.PathNote != "" {
		t.Fatalf("install: %+v", st)
	}
	if readLink(t, link) != copyPath {
		t.Fatal("link does not point to the copy")
	}
	if b, _ := os.ReadFile(link); string(b) != "v1" {
		t.Fatalf("copy = %q", b)
	}
	if countMarker(t, home) != 0 {
		t.Fatal("linux wrote .zprofile")
	}

	// A new AppImage version mounts somewhere else with new bytes.
	o.Source = writeExe(t, filepath.Join(root, "tmp", ".mount_KnollXyz", "usr", "bin", "knoll"), "v2")
	if st := Apply(o, true); st.State != StateInstalled {
		t.Fatalf("update: %+v", st)
	}
	if b, _ := os.ReadFile(link); string(b) != "v2" {
		t.Fatalf("copy after update = %q", b)
	}

	if st := Apply(o, false); st.State != StateRemoved {
		t.Fatalf("uninstall: %+v", st)
	}
	for _, p := range []string{link, copyPath, o.CopyDir, filepath.Dir(o.CopyDir)} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("%s still there: %v", p, err)
		}
	}
}

func TestLinuxNoteWhenLocalBinNotOnPath(t *testing.T) {
	skipSymlinks(t)
	root := t.TempDir()
	o := Options{GOOS: "linux", Home: filepath.Join(root, "home"), PathEnv: "/usr/bin", Source: writeExe(t, filepath.Join(root, "app", "knoll"), "v1")}
	st := Apply(o, true)
	if st.State != StateInstalled || !strings.Contains(st.PathNote, "not on your PATH") {
		t.Fatalf("install: %+v", st)
	}
}

func TestLinuxPackageManaged(t *testing.T) {
	o := Options{GOOS: "linux", PackageManaged: true, Home: t.TempDir()}
	for _, enabled := range []bool{true, false} {
		st := Apply(o, enabled)
		if st.State != StateInstalled || st.Path != "/usr/bin/knoll" || st.Enabled != enabled {
			t.Fatalf("enabled=%v: %+v", enabled, st)
		}
	}
}

type fakeEnv struct {
	path   string
	writes int
}

func (f *fakeEnv) Path() (string, error)  { return f.path, nil }
func (f *fakeEnv) SetPath(v string) error { f.path = v; f.writes++; return nil }

func winOptions(t *testing.T, path string) (Options, *fakeEnv) {
	root := t.TempDir()
	env := &fakeEnv{path: path}
	return Options{
		GOOS: "windows", Home: filepath.Join(root, "home"), LocalAppData: filepath.Join(root, "AppData", "Local"),
		Source:  writeExe(t, filepath.Join(root, "AppData", "Local", "Programs", "Knoll", "knoll.exe"), "v1"),
		UserEnv: env,
	}, env
}

func TestWindowsInstallCopiesAndAddsPathOnce(t *testing.T) {
	o, env := winOptions(t, `C:\Tools;%USERPROFILE%\bin`)
	dir := WindowsBinDir(o.LocalAppData)
	exe := filepath.Join(dir, "knoll.exe")

	st := Apply(o, true)
	if st.State != StateInstalled || st.Path != exe || !strings.HasPrefix(st.PathNote, "Added ") {
		t.Fatalf("install: %+v", st)
	}
	if b, _ := os.ReadFile(exe); string(b) != "v1" {
		t.Fatalf("copy = %q", b)
	}
	if want := `C:\Tools;%USERPROFILE%\bin;` + dir; env.path != want {
		t.Fatalf("PATH = %q, want %q", env.path, want)
	}

	st = Apply(o, true)
	if st.State != StateInstalled || st.PathNote != "" || env.writes != 1 {
		t.Fatalf("second install: %+v, PATH writes %d", st, env.writes)
	}

	writeExe(t, o.Source, "v2")
	Apply(o, true)
	if b, _ := os.ReadFile(exe); string(b) != "v2" {
		t.Fatalf("copy after update = %q", b)
	}

	st = Apply(o, false)
	if st.State != StateRemoved {
		t.Fatalf("uninstall: %+v", st)
	}
	if env.path != `C:\Tools;%USERPROFILE%\bin` {
		t.Fatalf("PATH after uninstall = %q", env.path)
	}
	if _, err := os.Stat(filepath.Dir(dir)); !os.IsNotExist(err) {
		t.Fatalf("%s still there: %v", filepath.Dir(dir), err)
	}
	if st := Apply(o, false); st.State != StateRemoved || env.writes != 2 {
		t.Fatalf("second uninstall: %+v, PATH writes %d", st, env.writes)
	}
}

func TestWindowsKeepsPathEntryItDidNotAdd(t *testing.T) {
	o, env := winOptions(t, "")
	dir := WindowsBinDir(o.LocalAppData)
	env.path = `C:\Tools;` + strings.ToUpper(dir) + `\`
	before := env.path
	if st := Apply(o, true); st.State != StateInstalled || st.PathNote != "" || env.writes != 0 {
		t.Fatalf("install: %+v, writes %d", st, env.writes)
	}
	Apply(o, false)
	if env.path != before {
		t.Fatalf("PATH = %q, want %q", env.path, before)
	}
}

func TestWindowsConflictWithStandaloneInstall(t *testing.T) {
	o, env := winOptions(t, `C:\Tools`)
	exe := writeExe(t, filepath.Join(WindowsBinDir(o.LocalAppData), "knoll.exe"), "from install.ps1")
	st := Apply(o, true)
	if st.State != StateConflict || st.Path != exe {
		t.Fatalf("install: %+v", st)
	}
	st = Apply(o, false)
	if st.State != StateRemoved || !strings.Contains(st.Message, "not installed by the Knoll app") {
		t.Fatalf("uninstall: %+v", st)
	}
	if b, _ := os.ReadFile(exe); string(b) != "from install.ps1" || env.writes != 0 {
		t.Fatalf("foreign knoll.exe = %q, PATH writes %d", b, env.writes)
	}
}

func TestWindowsReinstallsWhenCopyDeleted(t *testing.T) {
	o, _ := winOptions(t, "")
	st := Apply(o, true)
	os.Remove(st.Path)
	if st := Apply(o, true); st.State != StateInstalled {
		t.Fatalf("reinstall: %+v", st)
	}
	if _, err := os.Stat(st.Path); err != nil {
		t.Fatal(err)
	}
}

func TestManagerAppliesOnChangeAndRetriesConflict(t *testing.T) {
	o := macOptions(t)
	m := NewManager(o)
	if m.Status().State != StatePending {
		t.Fatalf("initial: %+v", m.Status())
	}
	link := filepath.Join(o.Home, ".local", "bin", "knoll")
	if st := m.Sync(true); st.State != StateInstalled {
		t.Fatalf("sync on: %+v", st)
	}
	os.Remove(link) // not noticed: nothing changed in the settings
	if st := m.Sync(true); st.State != StateInstalled {
		t.Fatalf("cached: %+v", st)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatal("sync re-applied without a change")
	}
	m.Sync(false)
	writeExe(t, link, "foreign")
	if st := m.Sync(true); st.State != StateConflict {
		t.Fatalf("conflict: %+v", st)
	}
	os.Remove(link) // the user fixes the conflict
	if st := m.Sync(true); st.State != StateInstalled {
		t.Fatalf("after fix: %+v", st)
	}
	if !Enabled(nil) || Enabled(new(bool)) {
		t.Fatal("Enabled: nil must mean on")
	}
}

// Before the first Sync the app does not know the command on the PATH yet.
// An agent update at the start of the app then wrote the bundled path into
// the MCP entries, and the agents list showed "MCP outdated" a moment later.
func TestAgentCommandWaitsForTheFirstSync(t *testing.T) {
	o := macOptions(t)
	m := NewManager(o)
	if got := m.AgentCommand(); got != "" {
		t.Fatalf("before the first sync: %q, want \"\"", got)
	}
	link := filepath.Join(o.Home, ".local", "bin", "knoll")
	m.Sync(true)
	if got := m.AgentCommand(); got != link {
		t.Fatalf("installed: %q, want %q", got, link)
	}
	m.Sync(false)
	if got := m.AgentCommand(); got != o.Source {
		t.Fatalf("off: %q, want the bundled %q", got, o.Source)
	}
}

package autostart

import (
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeLoginItem is SMAppService.mainApp.
type fakeLoginItem struct {
	status      LoginItemStatus
	approval    bool // Register leaves the item waiting for the user's approval
	registerErr error
	calls       []string
}

func (f *fakeLoginItem) Status() (LoginItemStatus, error) { return f.status, nil }

func (f *fakeLoginItem) Register() error {
	f.calls = append(f.calls, "register")
	if f.registerErr != nil {
		return f.registerErr
	}
	f.status = LoginItemEnabled
	if f.approval {
		f.status = LoginItemRequiresApproval
	}
	return nil
}

func (f *fakeLoginItem) Unregister() error {
	f.calls = append(f.calls, "unregister")
	f.status = LoginItemNotRegistered
	return nil
}

func (f *fakeLoginItem) OpenSettings() error {
	f.calls = append(f.calls, "open")
	return nil
}

func macOpts(t *testing.T, li LoginItem) Options {
	home := t.TempDir()
	return Options{GOOS: "darwin", Home: home, Exe: "/Applications/Knoll.app/Contents/MacOS/Knoll", LoginItem: li}
}

func TestMacLoginItem(t *testing.T) {
	li := &fakeLoginItem{}
	o := macOpts(t, li)
	if st := Apply(o, false); st.State != StateOff || len(li.calls) != 0 {
		t.Fatalf("off while not registered: %+v %v", st, li.calls)
	}
	st := Apply(o, true)
	if st.State != StateOn || !st.Enabled || st.Command != "/Applications/Knoll.app" || st.OpenSettings {
		t.Fatalf("on: %+v", st)
	}
	if st = Apply(o, true); st.State != StateOn || !slices.Equal(li.calls, []string{"register"}) {
		t.Fatalf("second apply must not register again: %+v %v", st, li.calls)
	}
	if st = Apply(o, false); st.State != StateOff || st.Enabled || li.status != LoginItemNotRegistered {
		t.Fatalf("off: %+v %v", st, li.status)
	}
	if err := OpenSettings(o); err != nil || li.calls[len(li.calls)-1] != "open" {
		t.Fatalf("open settings: %v %v", err, li.calls)
	}
}

func TestMacLoginItemApproval(t *testing.T) {
	li := &fakeLoginItem{approval: true}
	o := macOpts(t, li)
	st := Apply(o, true)
	if st.State != StateApproval || !st.OpenSettings || !strings.Contains(st.Message, "Login Items") {
		t.Fatalf("approval: %+v", st)
	}
	// The user turned Knoll off in Login Items: macOS refuses a new register. Knoll only reports it.
	li.registerErr = errors.New("Operation not permitted")
	if st = Apply(o, true); st.State != StateApproval || !slices.Equal(li.calls, []string{"register"}) {
		t.Fatalf("approval again: %+v %v", st, li.calls)
	}
	if st = Apply(o, false); st.State != StateOff || li.calls[len(li.calls)-1] != "unregister" {
		t.Fatalf("off removes a waiting item: %+v %v", st, li.calls)
	}
	li.status, li.calls = LoginItemNotRegistered, nil
	if st = Apply(o, true); st.State != StateError || !strings.Contains(st.Message, "Operation not permitted") {
		t.Fatalf("register error: %+v", st)
	}
}

func TestMacOutsideBundle(t *testing.T) {
	li := &fakeLoginItem{}
	o := macOpts(t, li)
	o.Exe = "/Users/me/knoll/bin/knoll-desktop"
	if st := Apply(o, true); st.State != StateUnsupported || len(li.calls) != 0 {
		t.Fatalf("outside a bundle: %+v %v", st, li.calls)
	}
}

func TestMacRemovesOwnLaunchAgentOn13(t *testing.T) {
	li := &fakeLoginItem{}
	o := macOpts(t, li)
	agent := launchAgentPath(o.Home)
	writeFile(agent, launchAgent(o.Exe))
	if st := Apply(o, true); st.State != StateOn || exists(agent) {
		t.Fatalf("own LaunchAgent stays: %+v", st)
	}
	writeFile(agent, "<plist>someone else</plist>")
	if st := Apply(o, true); st.State != StateOn || !exists(agent) {
		t.Fatalf("foreign LaunchAgent removed: %+v", st)
	}
}

func TestMacLaunchAgentBefore13(t *testing.T) {
	o := macOpts(t, nil)
	o.Exe = "/Applications/Knoll & Co.app/Contents/MacOS/Knoll"
	agent := launchAgentPath(o.Home)
	st := Apply(o, true)
	if st.State != StateOn || st.Entry != agent {
		t.Fatalf("on: %+v", st)
	}
	b, err := os.ReadFile(agent)
	if err != nil {
		t.Fatal(err)
	}
	var plist struct {
		Dict struct {
			Keys    []string `xml:"key"`
			Strings []string `xml:"string"`
			Args    []string `xml:"array>string"`
		} `xml:"dict"`
	}
	if err := xml.Unmarshal(b, &plist); err != nil {
		t.Fatalf("plist: %v\n%s", err, b)
	}
	if !slices.Equal(plist.Dict.Args, []string{o.Exe, BackgroundFlag}) || plist.Dict.Strings[0] != LaunchAgentLabel {
		t.Fatalf("plist: %+v", plist.Dict)
	}
	info, _ := os.Stat(agent)
	if st = Apply(o, true); st.State != StateOn {
		t.Fatalf("again: %+v", st)
	}
	if again, _ := os.Stat(agent); !again.ModTime().Equal(info.ModTime()) {
		t.Fatal("a second apply rewrote the file")
	}
	if st = Apply(o, false); st.State != StateOff || exists(agent) {
		t.Fatalf("off: %+v", st)
	}
	writeFile(agent, "<plist>someone else</plist>")
	if st = Apply(o, true); st.State != StateConflict || readFile(t, agent) != "<plist>someone else</plist>" {
		t.Fatalf("conflict: %+v", st)
	}
	if st = Apply(o, false); st.State != StateOff || !exists(agent) {
		t.Fatalf("off keeps a foreign file: %+v", st)
	}
}

// fakeRunKey is HKCU\...\Run plus StartupApproved\Run.
type fakeRunKey struct {
	values   map[string]string
	approved map[string][]byte
	sets     int
}

func (f *fakeRunKey) Value(name string) (string, bool, error) {
	v, ok := f.values[name]
	return v, ok, nil
}

func (f *fakeRunKey) SetValue(name, value string) error {
	f.sets++
	f.values[name] = value
	return nil
}

func (f *fakeRunKey) DeleteValue(name string) error {
	delete(f.values, name)
	return nil
}

func (f *fakeRunKey) UserDisabled(name string) (bool, error) {
	return approvedOff(f.approved[name]), nil
}

func winOpts() (Options, *fakeRunKey) {
	rk := &fakeRunKey{values: map[string]string{}, approved: map[string][]byte{}}
	return Options{GOOS: "windows", Exe: `C:\Users\me\AppData\Local\Programs\Knoll\knoll-desktop.exe`, RunKey: rk}, rk
}

func TestWindowsRunKey(t *testing.T) {
	o, rk := winOpts()
	want := `"C:\Users\me\AppData\Local\Programs\Knoll\knoll-desktop.exe" --background`
	st := Apply(o, true)
	if st.State != StateOn || rk.values["Knoll"] != want || st.Command != want || !strings.HasSuffix(st.Entry, `\Run\Knoll`) {
		t.Fatalf("on: %+v %v", st, rk.values)
	}
	if st = Apply(o, true); st.State != StateOn || rk.sets != 1 {
		t.Fatalf("idempotent: %+v sets %d", st, rk.sets)
	}
	// A new install folder: the entry is still the app's own.
	rk.values["Knoll"] = `"D:\Old\knoll-desktop.exe" --background`
	if st = Apply(o, true); st.State != StateOn || rk.values["Knoll"] != want {
		t.Fatalf("new path: %+v %v", st, rk.values)
	}
	if st = Apply(o, false); st.State != StateOff || len(rk.values) != 0 {
		t.Fatalf("off: %+v %v", st, rk.values)
	}
}

func TestWindowsTurnedOffInTaskManager(t *testing.T) {
	o, rk := winOpts()
	Apply(o, true)
	rk.approved["Knoll"] = []byte{3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	st := Apply(o, true)
	if st.State != StateUserOff || !strings.Contains(st.Message, "Task Manager") || rk.values["Knoll"] == "" {
		t.Fatalf("user off: %+v", st)
	}
	if string(rk.approved["Knoll"][:1]) != "\x03" {
		t.Fatal("Knoll changed the Task Manager switch")
	}
	rk.approved["Knoll"] = []byte{2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	if st = Apply(o, true); st.State != StateOn {
		t.Fatalf("turned on again: %+v", st)
	}
}

func TestWindowsConflict(t *testing.T) {
	o, rk := winOpts()
	for _, foreign := range []string{`"C:\Tools\other.exe" --background`, `"C:\Programs\Knoll\knoll-desktop.exe"`, `C:\x\knoll-desktop.exe --minimized`} {
		rk.values["Knoll"] = foreign
		if st := Apply(o, true); st.State != StateConflict || rk.values["Knoll"] != foreign || st.Command != foreign {
			t.Fatalf("%s: %+v", foreign, st)
		}
		if st := Apply(o, false); st.State != StateOff || rk.values["Knoll"] != foreign {
			t.Fatalf("%s: off removed a foreign value: %+v", foreign, st)
		}
	}
	if st := Apply(Options{GOOS: "windows"}, true); st.State != StateUnsupported {
		t.Fatalf("no registry: %+v", st)
	}
}

func linuxOpts(t *testing.T) Options {
	home := t.TempDir()
	return Options{GOOS: "linux", Home: home, Exe: "/usr/bin/knoll-desktop"}
}

func TestLinuxDesktopEntry(t *testing.T) {
	o := linuxOpts(t)
	path := filepath.Join(o.Home, ".config", "autostart", "knoll.desktop")
	st := Apply(o, true)
	if st.State != StateOn || st.Entry != path || st.Command != "/usr/bin/knoll-desktop --background" {
		t.Fatalf("on: %+v", st)
	}
	got := readFile(t, path)
	for _, line := range []string{"[Desktop Entry]", "Type=Application", "Name=Knoll", "Exec=/usr/bin/knoll-desktop --background",
		"TryExec=/usr/bin/knoll-desktop", "X-GNOME-Autostart-enabled=true", "X-Knoll-Managed=true"} {
		if !hasLine([]byte(got), line) {
			t.Fatalf("missing %q in\n%s", line, got)
		}
	}
	info, _ := os.Stat(path)
	if st = Apply(o, true); st.State != StateOn {
		t.Fatalf("again: %+v", st)
	}
	if again, _ := os.Stat(path); !again.ModTime().Equal(info.ModTime()) {
		t.Fatal("a second apply rewrote the file")
	}
	// The AppImage moved: the next start writes the new path.
	o.Exe = "/home/me/Apps/Knoll 0.3.AppImage"
	if st = Apply(o, true); st.State != StateOn || !strings.Contains(readFile(t, path), `Exec="/home/me/Apps/Knoll 0.3.AppImage" --background`) {
		t.Fatalf("moved: %+v\n%s", st, readFile(t, path))
	}
	if st = Apply(o, false); st.State != StateOff || exists(path) {
		t.Fatalf("off: %+v", st)
	}
}

func TestLinuxConfigHomeAndUserOff(t *testing.T) {
	o := linuxOpts(t)
	o.ConfigHome = filepath.Join(o.Home, "xdg")
	path := filepath.Join(o.ConfigHome, "autostart", "knoll.desktop")
	Apply(o, true)
	if !exists(path) {
		t.Fatal("XDG_CONFIG_HOME not used")
	}
	for _, off := range []string{"Hidden=true", "X-GNOME-Autostart-enabled=false"} {
		content := strings.Replace(desktopEntry(o.Exe), "X-GNOME-Autostart-enabled=true", off, 1)
		writeFile(path, content)
		if st := Apply(o, true); st.State != StateUserOff || readFile(t, path) != content {
			t.Fatalf("%s: %+v", off, st)
		}
	}
	if st := Apply(o, false); st.State != StateOff || exists(path) {
		t.Fatalf("off removes the turned off file: %+v", st)
	}
}

func TestLinuxConflict(t *testing.T) {
	o := linuxOpts(t)
	path := filepath.Join(o.Home, ".config", "autostart", "knoll.desktop")
	foreign := "[Desktop Entry]\nType=Application\nName=knoll serve\nExec=knoll serve\n"
	writeFile(path, foreign)
	if st := Apply(o, true); st.State != StateConflict || readFile(t, path) != foreign {
		t.Fatalf("conflict: %+v", st)
	}
	if st := Apply(o, false); st.State != StateOff || readFile(t, path) != foreign {
		t.Fatalf("off keeps a foreign file: %+v", st)
	}
}

func TestExecArg(t *testing.T) {
	for in, want := range map[string]string{
		"/usr/bin/knoll-desktop":    "/usr/bin/knoll-desktop",
		"/opt/My Apps/Knoll":        `"/opt/My Apps/Knoll"`,
		`/a/"q"$x` + "`b`" + `\c`:   `"/a/\"q\"\$x\` + "`b\\`" + `\\c"`,
		"/apps/100%/knoll":          "/apps/100%%/knoll",
		"/apps/it's/Knoll.AppImage": `"/apps/it's/Knoll.AppImage"`,
	} {
		if got := execArg(in); got != want {
			t.Errorf("execArg(%q) = %s, want %s", in, got, want)
		}
	}
	// A backslash in the value is escaped again for the string type.
	if got := escapeString(execArg(`/a\b`)); got != `"/a\\\\b"` {
		t.Errorf("escaped = %s", got)
	}
}

func TestManager(t *testing.T) {
	o, rk := winOpts()
	m := NewManager(o)
	if st := m.Status(); st.State != StatePending {
		t.Fatalf("before sync: %+v", st)
	}
	if st := m.Sync(true); st.State != StateOn || rk.sets != 1 {
		t.Fatalf("first sync: %+v", st)
	}
	delete(rk.values, "Knoll") // removed outside Knoll
	if st := m.Sync(true); st.State != StateOn || rk.sets != 1 {
		t.Fatalf("a settled sync applies nothing: %+v %d", st, rk.sets)
	}
	if st := m.Refresh(true); st.State != StateOn || rk.sets != 2 {
		t.Fatalf("refresh applies: %+v %d", st, rk.sets)
	}
	rk.values["Knoll"] = "other.exe"
	if st := m.Refresh(true); st.State != StateConflict {
		t.Fatalf("conflict: %+v", st)
	}
	delete(rk.values, "Knoll") // the user removed the other entry
	if st := m.Sync(true); st.State != StateOn {
		t.Fatalf("a conflict is checked again: %+v", st)
	}
	if st := m.Sync(false); st.State != StateOff || len(rk.values) != 0 {
		t.Fatalf("off: %+v", st)
	}
}

func TestFlags(t *testing.T) {
	bg, rest := TakeBackgroundFlag([]string{"--wait-pid=3", "--background", "x"})
	if !bg || !slices.Equal(rest, []string{"--wait-pid=3", "x"}) {
		t.Fatalf("take: %v %v", bg, rest)
	}
	if HasBackgroundFlag([]string{"/Applications/Knoll.app/Contents/MacOS/Knoll"}) || !HasBackgroundFlag([]string{"a", "--background"}) {
		t.Fatal("HasBackgroundFlag")
	}
	if Enabled(nil) || !Enabled(new(true)) {
		t.Fatal("Enabled: missing means off")
	}
	if approvedOff(nil) || approvedOff([]byte{2}) || !approvedOff([]byte{3}) {
		t.Fatal("approvedOff")
	}
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

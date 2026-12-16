//go:build windows

package clipath

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

// TestRegistryUserPath runs install and uninstall against a scratch key under
// HKCU, never against HKCU\Environment.
func TestRegistryUserPath(t *testing.T) {
	key := fmt.Sprintf(`Software\knoll-test-%d`, time.Now().UnixNano())
	t.Setenv(TestEnvKeyVar, key)
	t.Cleanup(func() { registry.DeleteKey(registry.CURRENT_USER, key) })

	env := NewUserEnv()
	if v, err := env.Path(); err != nil || v != "" {
		t.Fatalf("empty key: %q %v", v, err)
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, key, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	k.SetExpandStringValue("Path", `%USERPROFILE%\bin;C:\Tools`)
	k.Close()

	root := t.TempDir()
	src := filepath.Join(root, "Programs", "Knoll", "knoll.exe")
	os.MkdirAll(filepath.Dir(src), 0o755)
	os.WriteFile(src, []byte("bundled"), 0o755)
	o := Options{GOOS: "windows", Source: src, LocalAppData: root, UserEnv: env}

	st := Apply(o, true)
	if st.State != StateInstalled {
		t.Fatalf("install: %+v", st)
	}
	dir := WindowsBinDir(root)
	got := readValue(t, key)
	if got != `%USERPROFILE%\bin;C:\Tools;`+dir {
		t.Fatalf("Path = %q", got)
	}
	Apply(o, true)
	if after := readValue(t, key); strings.Count(after, dir) != 1 {
		t.Fatalf("Path after second install = %q", after)
	}
	if st := Apply(o, false); st.State != StateRemoved {
		t.Fatalf("uninstall: %+v", st)
	}
	if got := readValue(t, key); got != `%USERPROFILE%\bin;C:\Tools` {
		t.Fatalf("Path after uninstall = %q", got)
	}
}

func readValue(t *testing.T, key string) string {
	t.Helper()
	k, err := registry.OpenKey(registry.CURRENT_USER, key, registry.QUERY_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	v, typ, err := k.GetStringValue("Path")
	if err != nil || typ != registry.EXPAND_SZ {
		t.Fatalf("Path: %q type %d %v", v, typ, err)
	}
	return v
}

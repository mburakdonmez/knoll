package roothelper

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A folder that a user made first is refused, not repaired: its owner or its ACL is the user's.
func TestPrepareConfigDirRefusesUserFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Knoll")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := prepareConfigDir(dir); err == nil || !strings.Contains(err.Error(), "remove it") {
		t.Fatalf("a folder of the test user: %v", err)
	}
}

// A junction or symbolic link in place of the folder is refused.
func TestPrepareConfigDirRefusesLink(t *testing.T) {
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "Knoll")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symbolic link: %v", err)
	}
	if err := prepareConfigDir(link); err == nil || !strings.Contains(err.Error(), "reparse point") {
		t.Fatalf("a link: %v", err)
	}
}

// A config file of the test user is refused.
func TestCheckOwnerRefusesUserFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "root.json")
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "its ") {
		t.Fatalf("a config of the test user: %v", err)
	}
}

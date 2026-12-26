package configfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestUpdateKeepsOtherKeysAndSerializes(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(Path(home), []byte(`{"engine":"docker","node_token":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := Set(home, fmt.Sprintf("k%d", i), i); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	raw, err := Read(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 22 || string(raw["engine"]) != `"docker"` {
		t.Fatalf("keys = %d %s", len(raw), raw["engine"])
	}
	var v int
	if ok, err := Get(home, "k7", &v); !ok || err != nil || v != 7 {
		t.Fatalf("Get = %v %v %d", ok, err, v)
	}
	if err := Set(home, "engine", nil); err != nil {
		t.Fatal(err)
	}
	if ok, _ := Get(home, "engine", &v); ok {
		t.Fatal("engine not deleted")
	}
	if fi, _ := os.Stat(Path(home)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if err := Update(home, func(raw map[string]json.RawMessage) error { return fmt.Errorf("stop") }); err == nil {
		t.Fatal("callback error lost")
	}
}

func TestReadMissingAndBroken(t *testing.T) {
	home := t.TempDir()
	if raw, err := Read(home); err != nil || len(raw) != 0 {
		t.Fatalf("missing = %v %v", raw, err)
	}
	os.WriteFile(Path(home), []byte("{"), 0o600)
	if _, err := Read(home); err == nil {
		t.Fatal("broken JSON accepted")
	}
	if err := Set(home, "a", 1); err == nil {
		t.Fatal("Update overwrote a broken file")
	}
}

// A file with the word null has no keys, and a write to it works.
func TestNullFile(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(Path(home), []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Set(home, "a", 1); err != nil {
		t.Fatal(err)
	}
	var a int
	if ok, err := Get(home, "a", &a); !ok || err != nil || a != 1 {
		t.Fatalf("a = %d, %v, %v", a, ok, err)
	}
}

// Two open files of one process exclude each other too, and the lock needs no write access to the file.
func TestTryLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.flock")
	unlock, err := TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("a second lock: %v", err)
	}
	unlock()
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	unlock, err = TryLock(path)
	if err != nil {
		t.Fatalf("a file without write access: %v", err)
	}
	if _, err := TryLock(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("a second lock without write access: %v", err)
	}
	unlock()
}

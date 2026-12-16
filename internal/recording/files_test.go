package recording

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestFileName(t *testing.T) {
	at := time.Date(2026, 10, 31, 9, 5, 7, 0, time.UTC)
	if got, err := FileName("", "desk", at); err != nil || got != "desk-2026-10-31-090507" {
		t.Fatalf("default: %q %v", got, err)
	}
	if got, err := FileName("demo {date}", "desk", at); err != nil || got != "demo 2026-10-31" {
		t.Fatalf("template: %q %v", got, err)
	}
	for _, bad := range []string{"../x", "a/b", ".hidden", "..", "a:b", strings.Repeat("x", 201)} {
		if _, err := FileName(bad, "desk", at); err == nil {
			t.Errorf("FileName(%q) must fail", bad)
		}
	}
}

func TestCreateUniqueNeverReplaces(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for range 3 {
		f, p, err := CreateUnique(dir, "rec", "mp4")
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(p)
		f.Close()
		paths = append(paths, filepath.Base(p))
	}
	if strings.Join(paths, ",") != "rec.mp4,rec-1.mp4,rec-2.mp4" {
		t.Fatalf("names %v", paths)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "rec.mp4")); !strings.HasSuffix(string(data), "rec.mp4") {
		t.Fatalf("first file was replaced: %q", data)
	}
	d, base, ext := PartBase(filepath.Join(dir, "rec.mp4"), 2)
	if d != dir || base != "rec.part2" || ext != "mp4" {
		t.Fatalf("PartBase %q %q %q", d, base, ext)
	}
}

func TestCheckDir(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	if err := os.Symlink(other, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	roots := []string{root}
	for _, ok := range []string{root, filepath.Join(root, "a", "b"), filepath.Join(root, "a", "..", "c")} {
		if _, err := CheckDir(ok, roots); err != nil {
			t.Errorf("CheckDir(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{other, filepath.Join(root, ".."), filepath.Join(root, "escape"), filepath.Join(root, "escape", "x")} {
		if _, err := CheckDir(bad, roots); !errors.Is(err, ErrOutside) {
			t.Errorf("CheckDir(%q) = %v, want ErrOutside", bad, err)
		}
	}
	if _, err := CheckDir("relative/dir", roots); err == nil || errors.Is(err, ErrOutside) {
		t.Errorf("a relative path must fail as not absolute: %v", err)
	}
}

func TestNormalize(t *testing.T) {
	o, err := Normalize(model.RecordOptions{})
	if err != nil || o.Format != "mp4" || o.FPS != 15 || o.Scale != 1 {
		t.Fatalf("defaults %+v %v", o, err)
	}
	for _, bad := range []model.RecordOptions{{Format: "avi"}, {FPS: 31}, {FPS: -1}, {Scale: 0.1}, {Scale: 1.5}, {MaxBytes: -1}} {
		if _, err := Normalize(bad); err == nil {
			t.Errorf("Normalize(%+v) must fail", bad)
		}
	}
	if w, h := OutputSize(1280, 800, 0.75); w != 960 || h != 600 {
		t.Fatalf("OutputSize %dx%d", w, h)
	}
	if w, h := OutputSize(1279, 799, 1); w != 1278 || h != 798 {
		t.Fatalf("OutputSize must be even: %dx%d", w, h)
	}
}

func box(typ string, payload int) []byte {
	b := make([]byte, 8+payload)
	binary.BigEndian.PutUint32(b, uint32(8+payload))
	copy(b[4:], typ)
	for i := range payload {
		b[8+i] = byte(i)
	}
	return b
}

func TestWriterWritesWholeFragments(t *testing.T) {
	var stream []byte
	stream = append(stream, box("ftyp", 20)...)
	stream = append(stream, box("moov", 300)...)
	for range 3 {
		stream = append(stream, box("moof", 50)...)
		stream = append(stream, box("mdat", 5000)...)
	}
	path := filepath.Join(t.TempDir(), "v.mp4")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := NewWriter(f, true)
	// Feed odd chunks; after each, the file must hold whole boxes and never a lone moof.
	for i := 0; i < len(stream); i += 777 {
		end := min(i+777, len(stream))
		if _, err := w.Write(stream[i:end]); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(path)
		if n := boxEnd(got); n != len(got) {
			t.Fatalf("after %d bytes the file has a partial box or a lone moof (%d of %d)", end, n, len(got))
		}
	}
	// A cut stream: the last fragment is half there.
	w.Write(box("moof", 50))
	w.Write(box("mdat", 5000)[:100])
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, stream) || w.Bytes() != int64(len(stream)) {
		t.Fatalf("file has %d bytes, want the %d of the whole fragments", len(got), len(stream))
	}
}

func TestRepairCutsBrokenTail(t *testing.T) {
	var whole []byte
	whole = append(whole, box("ftyp", 20)...)
	whole = append(whole, box("moov", 100)...)
	whole = append(whole, box("moof", 50)...)
	whole = append(whole, box("mdat", 500)...)
	broken := append(append(append([]byte{}, whole...), box("moof", 50)...), box("mdat", 500)[:30]...)
	path := filepath.Join(t.TempDir(), "v.mp4")
	if err := os.WriteFile(path, broken, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Repair(path); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, whole) {
		t.Fatalf("repaired file has %d bytes, want %d", len(got), len(whole))
	}
	webm := filepath.Join(t.TempDir(), "v.webm")
	os.WriteFile(webm, []byte("not touched"), 0o644)
	if err := Repair(webm); err != nil {
		t.Fatal(err)
	}
}

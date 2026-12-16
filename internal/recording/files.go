package recording

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// DefaultTemplate is the file name of a recording or screenshot without its extension.
const DefaultTemplate = "{den}-{date}-{time}"

// ErrOutside is a folder outside every allowed folder.
var ErrOutside = errors.New("folder is not inside an allowed folder")

// FileName fills tmpl (DefaultTemplate when empty) and checks that the
// result is one plain file name.
func FileName(tmpl, den string, t time.Time) (string, error) {
	if tmpl == "" {
		tmpl = DefaultTemplate
	}
	name := strings.NewReplacer("{den}", den, "{date}", t.Format("2006-01-02"), "{time}", t.Format("150405")).Replace(tmpl)
	name = strings.TrimSpace(name)
	switch {
	case name == "", name == ".", name == "..", strings.HasPrefix(name, "."):
		return "", fmt.Errorf("file name %q is not allowed", name)
	case strings.ContainsAny(name, "/\\\x00:*?\"<>|"):
		return "", fmt.Errorf("file name %q must not contain / \\ : * ? \" < > |", name)
	case len(name) > 200:
		return "", errors.New("file name is longer than 200 bytes")
	}
	return name, nil
}

// CreateUnique creates dir/base.ext, or base-1.ext, base-2.ext ... when it
// exists: a file is never replaced.
func CreateUnique(dir, base, ext string) (*os.File, string, error) {
	for i := range 1000 {
		name := base + "." + ext
		if i > 0 {
			name = fmt.Sprintf("%s-%d.%s", base, i, ext)
		}
		p := filepath.Join(dir, name)
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			return f, p, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, "", err
		}
	}
	return nil, "", fmt.Errorf("%s: too many files with this name", filepath.Join(dir, base))
}

// PartBase is the base name of part n (n >= 2) of the recording whose first file is first.
func PartBase(first string, n int) (dir, base, ext string) {
	ext = strings.TrimPrefix(filepath.Ext(first), ".")
	base = strings.TrimSuffix(filepath.Base(first), filepath.Ext(first))
	return filepath.Dir(first), fmt.Sprintf("%s.part%d", base, n), ext
}

// Resolve cleans an absolute path and resolves the symlinks of the part of
// it that exists.
func Resolve(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("path %q is not absolute", p)
	}
	p = filepath.Clean(p)
	rest := ""
	for cur := p; ; {
		r, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(r, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p, nil
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// Inside reports whether the resolved dir is root or inside it (root resolved too).
func Inside(dir, root string) bool {
	r, err := Resolve(root)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(r, dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// CheckDir resolves dir and checks it is inside one of roots.
func CheckDir(dir string, roots []string) (string, error) {
	d, err := Resolve(dir)
	if err != nil {
		return "", err
	}
	for _, r := range roots {
		if Inside(d, r) {
			return d, nil
		}
	}
	return "", fmt.Errorf("%s: %w", dir, ErrOutside)
}

// ListFolders lists the folders in dir, by name. Dot names are left out.
func ListFolders(dir string) ([]model.FolderEntry, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := []model.FolderEntry{}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if !e.IsDir() {
			if st, err := os.Stat(p); err != nil || !st.IsDir() {
				continue
			}
		}
		out = append(out, model.FolderEntry{Name: e.Name(), Path: p})
	}
	slices.SortFunc(out, func(a, b model.FolderEntry) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out, nil
}

// boxEnd scans MP4 boxes in b and returns the end of the longest prefix of
// whole boxes that does not end in a moof (a moof waits for its mdat).
func boxEnd(b []byte) int {
	off, end := 0, 0
	for len(b)-off >= 8 {
		size := uint64(binary.BigEndian.Uint32(b[off:]))
		typ := string(b[off+4 : off+8])
		switch size {
		case 0:
			return end // to the end of the file: never whole while it streams
		case 1:
			if len(b)-off < 16 {
				return end
			}
			size = binary.BigEndian.Uint64(b[off+8:])
			if size < 16 {
				return end
			}
		default:
			if size < 8 {
				return end
			}
		}
		if size > uint64(len(b)-off) {
			return end
		}
		off += int(size)
		if typ != "moof" {
			end = off
		}
	}
	return end
}

// Writer writes a video to a file. For MP4 it writes only whole boxes (a
// moof with its mdat), so the file is playable whenever the process stops.
type Writer struct {
	f     *os.File
	mp4   bool
	buf   []byte
	n     atomic.Int64
	limit int64 // buffered bytes before giving up on box parsing
}

// NewWriter writes to f; mp4 turns on box-aligned writes.
func NewWriter(f *os.File, mp4 bool) *Writer {
	return &Writer{f: f, mp4: mp4, limit: 256 << 20}
}

// Bytes is the size written to the file so far.
func (w *Writer) Bytes() int64 { return w.n.Load() }

func (w *Writer) Write(p []byte) (int, error) {
	if !w.mp4 {
		n, err := w.f.Write(p)
		w.n.Add(int64(n))
		return n, err
	}
	w.buf = append(w.buf, p...)
	end := boxEnd(w.buf)
	if end == 0 && len(w.buf) > int(w.limit) {
		return 0, errors.New("recording: the encoder output is not MP4")
	}
	if end > 0 {
		n, err := w.f.Write(w.buf[:end])
		w.n.Add(int64(n))
		if err != nil {
			return 0, err
		}
		w.buf = append(w.buf[:0], w.buf[end:]...)
	}
	return len(p), nil
}

// Close drops an unfinished box and closes the file.
func (w *Writer) Close() error {
	w.buf = nil
	if err := w.f.Sync(); err != nil {
		w.f.Close()
		return err
	}
	return w.f.Close()
}

// Repair cuts an MP4 file after its last whole fragment, so a file that a
// crash cut is playable. Other formats are left as they are.
func Repair(path string) error {
	if !strings.EqualFold(filepath.Ext(path), ".mp4") {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	var off, end int64
	var hdr [16]byte
	for off+8 <= st.Size() {
		if _, err := f.ReadAt(hdr[:8], off); err != nil {
			return err
		}
		size := int64(binary.BigEndian.Uint32(hdr[:]))
		typ := string(hdr[4:8])
		if size == 1 {
			if _, err := f.ReadAt(hdr[8:16], off+8); err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			size = int64(binary.BigEndian.Uint64(hdr[8:]))
		}
		if size < 8 || off+size > st.Size() {
			break
		}
		off += size
		if typ != "moof" {
			end = off
		}
	}
	if end < st.Size() {
		return f.Truncate(end)
	}
	return nil
}

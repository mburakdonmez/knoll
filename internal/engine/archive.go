package engine

import (
	"archive/tar"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// openTar opens a .tar, .tar.gz/.tgz or .tar.bz2 file.
func openTar(file string) (*tar.Reader, io.Closer, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, nil, err
	}
	var r io.Reader = f
	switch {
	case strings.HasSuffix(file, ".gz"), strings.HasSuffix(file, ".tgz"):
		gz, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		r = gz
	case strings.HasSuffix(file, ".bz2"):
		r = bzip2.NewReader(f)
	}
	return tar.NewReader(r), f, nil
}

// mapFunc maps an archive member to a relative destination path, or "" to skip it.
type mapFunc func(name string) string

// eachMember calls fn for every regular file, directory and symlink the map keeps.
func eachMember(file string, m mapFunc, fn func(h *tar.Header, dest string, r io.Reader) error) error {
	tr, c, err := openTar(file)
	if err != nil {
		return err
	}
	defer c.Close()
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(file), err)
		}
		dest := m(strings.TrimPrefix(h.Name, "./"))
		if dest == "" {
			continue
		}
		dest = path.Clean(dest)
		if dest == "." {
			continue
		}
		if dest == ".." || strings.HasPrefix(dest, "../") || path.IsAbs(dest) {
			return fmt.Errorf("%s: unsafe path %q", filepath.Base(file), h.Name)
		}
		switch h.Typeflag {
		case tar.TypeReg, tar.TypeDir, tar.TypeSymlink, tar.TypeLink:
			if err := fn(h, dest, tr); err != nil {
				return err
			}
		}
	}
}

// extract unpacks the kept members of an archive below dir.
func extract(file, dir string, m mapFunc) error {
	return eachMember(file, m, func(h *tar.Header, dest string, r io.Reader) error {
		target := filepath.Join(dir, filepath.FromSlash(dest))
		switch h.Typeflag {
		case tar.TypeDir:
			return os.MkdirAll(target, 0o755)
		case tar.TypeLink:
			return fmt.Errorf("hard link %q is not supported", h.Name)
		case tar.TypeSymlink:
			if path.IsAbs(h.Linkname) || strings.Contains(h.Linkname, "..") {
				return fmt.Errorf("unsafe link %q", h.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			os.Remove(target)
			return os.Symlink(h.Linkname, target)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		tmp := target + ".tmp"
		f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode&0o755)|0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, r); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		return os.Rename(tmp, target)
	})
}

// repack copies the kept members of archives into one tar stream, under prefix.
func repack(w *tar.Writer, file, prefix string, m mapFunc) error {
	return eachMember(file, m, func(h *tar.Header, dest string, r io.Reader) error {
		nh := &tar.Header{
			Name:     path.Join(prefix, dest),
			Mode:     h.Mode,
			Typeflag: h.Typeflag,
			Linkname: h.Linkname,
			Uid:      h.Uid,
			Gid:      h.Gid,
			Uname:    h.Uname,
			Gname:    h.Gname,
			ModTime:  h.ModTime,
			Format:   tar.FormatPAX,
		}
		switch h.Typeflag {
		case tar.TypeReg:
			nh.Size = h.Size
		case tar.TypeDir:
			nh.Name += "/"
		case tar.TypeLink:
			target := m(strings.TrimPrefix(h.Linkname, "./"))
			if target == "" {
				return fmt.Errorf("hard link %q points outside the kept files", h.Name)
			}
			nh.Linkname = path.Join(prefix, target)
		}
		if prefix != "" { // the upstream build user means nothing on the target
			nh.Uid, nh.Gid, nh.Uname, nh.Gname = 0, 0, "root", "root"
		}
		if err := w.WriteHeader(nh); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg {
			_, err := io.Copy(w, r)
			return err
		}
		return nil
	})
}

// fileTime is the fixed time of generated files, so that builds are reproducible.
var fileTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// writeFiles adds generated files (absolute paths) to a tar stream, root-owned.
func writeFiles(w *tar.Writer, fs []file) error {
	for _, f := range fs {
		h := &tar.Header{
			Name:     strings.TrimPrefix(f.Path, "/"),
			Mode:     f.Mode,
			Size:     int64(len(f.Content)),
			Typeflag: tar.TypeReg,
			ModTime:  fileTime,
			Format:   tar.FormatPAX,
		}
		if err := w.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.WriteString(w, f.Content); err != nil {
			return err
		}
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Member maps of the pinned archives.

// dockerMembers keeps docker/<file> as <file>, without the CLIs (docker, ctr):
// Knoll speaks the API.
func dockerMembers(name string) string {
	rest, ok := strings.CutPrefix(name, "docker/")
	if !ok || rest == "" || rest == "docker" || rest == "ctr" {
		return ""
	}
	return rest
}

// gvisorMembers keeps runsc and the gvisor-bin helpers runsc loads from its
// own directory, without the checkpoint and metrics tools.
func gvisorMembers(name string) string {
	switch name {
	case "runsc", "gvisor-bin/":
		return name
	case "gvisor-bin/checkpointgofer", "gvisor-bin/runsc-metric-server":
		return ""
	}
	if strings.HasPrefix(name, "gvisor-bin/") {
		return name
	}
	return ""
}

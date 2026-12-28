// Package images embeds the Dockerfiles and files of the den images and
// gives the runner a Docker build context for each kind.
//
// Version is a hash of the embedded files, so any change to an image gives a
// new tag and the runner builds the new image on the next create.
package images

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"time"
)

//go:embed all:desktop all:shell
var files embed.FS

// SoundConfig is the PulseAudio script with the sound devices of a desktop den.
//
//go:embed desktop/knoll.pa
var SoundConfig string

// Repository is the image repository prefix of the den images.
const Repository = "knoll/"

// Version identifies the embedded image sources. It is the tag of the images.
var Version = computeVersion()

// Kinds lists the kinds with an embedded image.
func Kinds() []string { return []string{"desktop", "shell"} }

// Tag returns the image reference of a kind, for example "knoll/shell:1a2b3c4d5e6f".
func Tag(kind string) string { return Repository + kind + ":" + Version }

// Context returns the build context of a kind as an uncompressed tar archive,
// with the Dockerfile at its root.
func Context(kind string) ([]byte, error) {
	if !known(kind) {
		return nil, fmt.Errorf("images: no image for kind %q", kind)
	}
	paths, err := list(kind)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	// A fixed time keeps the context bytes stable, so the build cache works.
	mtime := time.Unix(0, 0)
	dirs := map[string]bool{}
	for _, p := range paths {
		rel := p[len(kind)+1:]
		for d := path.Dir(rel); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	dirList := make([]string, 0, len(dirs))
	for d := range dirs {
		dirList = append(dirList, d)
	}
	sort.Strings(dirList)
	for _, d := range dirList {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o755, ModTime: mtime}); err != nil {
			return nil, err
		}
	}
	for _, p := range paths {
		data, err := files.ReadFile(p)
		if err != nil {
			return nil, err
		}
		mode := int64(0o644)
		if isExecutable(data) {
			mode = 0o755
		}
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: p[len(kind)+1:], Mode: mode, Size: int64(len(data)), ModTime: mtime}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func known(kind string) bool {
	for _, k := range Kinds() {
		if k == kind {
			return true
		}
	}
	return false
}

// list returns the sorted file paths under dir.
func list(dir string) ([]string, error) {
	var out []string
	err := fs.WalkDir(files, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// isExecutable reports whether an embedded file is a script. embed.FS drops
// file modes, so scripts are recognized by their shebang.
func isExecutable(data []byte) bool { return bytes.HasPrefix(data, []byte("#!")) }

func computeVersion() string {
	h := sha256.New()
	for _, kind := range Kinds() {
		paths, err := list(kind)
		if err != nil {
			panic(fmt.Sprintf("images: walk embedded %s: %v", kind, err))
		}
		for _, p := range paths {
			data, err := files.ReadFile(p)
			if err != nil {
				panic(fmt.Sprintf("images: read embedded %s: %v", p, err))
			}
			fmt.Fprintf(h, "%s\x00%d\x00", p, len(data))
			h.Write(data)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

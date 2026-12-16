package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// RunProtocol is the version of the run file format. The manager writes it into each run file. An
// updater runs a run file of this protocol or older, and refuses a newer one. Protocol 2: method
// system (RunRequest.Root) and the steps of the manager (RunRequest.Prepared).
const RunProtocol = 2

// ErrProtocol is a run file of a newer protocol than this updater knows.
var ErrProtocol = errors.New("the run file has a newer protocol than this updater")

// ErrNotOwner is a run file that names another updater binary (the manager started the installed updater).
var ErrNotOwner = errors.New("the run file names another updater")

// CLIAsset is the CLI archive of goos and goarch in release v: it has the knoll binary.
func CLIAsset(goos, goarch string, v Version) string {
	if goos == "windows" {
		return "knoll_" + v.String() + "_windows_" + goarch + ".zip"
	}
	return "knoll_" + v.String() + "_" + goos + "_" + goarch + ".tar.gz"
}

// UpdaterAsset is the release file that has the updater of version v: the CLI archive of this
// system. It is "" when the download of the update has the knoll binary already (the macOS app
// and the Windows .zip), and Asset when the update is the CLI archive.
func (p Plan) UpdaterAsset(v Version) string {
	switch p.Kind {
	case KindMacApp, KindWindowsPortable:
		return ""
	case KindNone, KindContainer:
		return ""
	}
	if p.GOOS == "" || p.GOARCH == "" {
		return ""
	}
	return CLIAsset(p.GOOS, p.GOARCH, v)
}

// Updater is the knoll binary of the staged update: "" when the staged item has none.
func (s *Staged) Updater() string {
	switch s.Plan.Kind {
	case KindCLI:
		return s.item
	case KindMacApp:
		return filepath.Join(s.item, "Contents", "Resources", "bin", "knoll")
	case KindWindowsPortable:
		return filepath.Join(s.item, "knoll.exe")
	}
	return ""
}

// UpdaterSource is a file of the new version that passed the checks of the release (the signed
// SHA256SUMS): a knoll binary, or a CLI archive with one.
type UpdaterSource struct {
	Binary  string
	Archive string
}

// FetchUpdater downloads the CLI archive with the updater of rel into dir and checks it against sums. file is the
// download of the update (it can be that archive). It returns the archive, or "" and why. err is only ctx.Err().
func (s *Source) FetchUpdater(ctx context.Context, p Plan, rel *Release, sums map[string]string, file, dir string, begin func(name string) ProgressFunc) (path, why string, err error) {
	name := p.UpdaterAsset(rel.Version)
	switch {
	case name == "":
		return "", "", nil // the download of the update has the updater
	case name == p.Asset(rel.Version) && file != "":
		return file, "", nil
	}
	sum, ok := sums[name]
	if !ok {
		return "", fmt.Sprintf("v%s has no %s", rel.Version, name), nil
	}
	dst := filepath.Join(dir, name)
	var progress ProgressFunc
	if begin != nil {
		progress = begin(name)
	}
	if err := s.Download(ctx, rel, name, sum, dst, progress); err != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		return "", fmt.Sprintf("download %s: %v", name, err), nil
	}
	return dst, "", nil
}

// newUpdaterWait is how long the updater of the new version has to take the run (its pid in the run file).
var newUpdaterWait = 15 * time.Second

// probeTimeout is how long `knoll update run --protocol` of the new version may take.
const probeTimeout = 20 * time.Second

// UpdaterDir is the folder of the updater copies of run id.
func UpdaterDir(home, id string) string { return filepath.Join(RunDir(home), id) }

// PrepareUpdater puts the knoll binary of src at RunDir/<id>/knoll and checks it: quarantine, version, protocol.
// The only exec comes after the read-only checks. On an error nothing stays.
func PrepareUpdater(ctx context.Context, home, id string, src UpdaterSource, v Version, goos string) (string, error) {
	dir := UpdaterDir(home, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := updaterExeName(goos)
	exe := filepath.Join(dir, name)
	err := func() error {
		var err error
		switch {
		case src.Binary != "":
			err = copyFile(src.Binary, exe, 0o755)
		case strings.HasSuffix(src.Archive, ".zip"):
			err = extractZipFile(src.Archive, name, exe)
		case src.Archive != "":
			err = extractTarFile(src.Archive, name, exe)
		default:
			err = errors.New("no file of the new version has the updater")
		}
		if err != nil {
			return err
		}
		if err := os.Chmod(exe, 0o755); err != nil {
			return err
		}
		if goos == "darwin" {
			if err := clearQuarantine(exe); err != nil {
				return err
			}
		}
		got, err := BinaryVersion(exe)
		if err != nil {
			return err
		}
		if gv, ok := ParseVersion(got); !ok || gv != v {
			return fmt.Errorf("the updater is version %s, want v%s", got, v)
		}
		p, err := probeProtocol(ctx, exe)
		if err != nil {
			return err
		}
		if p < RunProtocol {
			return fmt.Errorf("the updater of v%s reads run file protocol %d, this Knoll writes %d", v, p, RunProtocol)
		}
		return nil
	}()
	if err != nil {
		os.Remove(exe)
		os.Remove(dir) // only when empty
		return "", err
	}
	return exe, nil
}

// releaseMark is the text that scripts/lib.sh links into a release binary (internal/buildinfo).
var releaseMark = regexp.MustCompile(`knoll-release-version:(v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?);`)

// BinaryVersion reads the version of the knoll binary at path from the release mark in its file,
// without starting it ("v0.2.91").
func BinaryVersion(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read the version of %s: %w", filepath.Base(path), err)
	}
	defer f.Close()
	const overlap = 128 // longer than a mark: a mark across two reads is found in the second
	buf := make([]byte, 1<<20)
	found := ""
	n := 0
	for {
		m, err := io.ReadFull(f, buf[n:])
		n += m
		for _, sub := range releaseMark.FindAllSubmatch(buf[:n], -1) {
			if v := string(sub[1]); found == "" {
				found = v
			} else if v != found {
				return "", fmt.Errorf("%s has two release versions: %s and %s", filepath.Base(path), found, v)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			return "", fmt.Errorf("read the version of %s: %w", filepath.Base(path), err)
		}
		n = copy(buf, buf[n-overlap:n])
	}
	if found == "" {
		return "", fmt.Errorf("read the version of %s: it has no release mark", filepath.Base(path))
	}
	return found, nil
}

// probeProtocol runs `exe update run --protocol`: the run file protocol of the updater. An updater
// older than RunProtocol 1 does not know the flag and fails.
func probeProtocol(ctx context.Context, exe string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "update", "run", "--protocol")
	hideConsole(cmd)
	out, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("the updater does not run, or it is older than run file protocol %d: %v", RunProtocol, err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, fmt.Errorf("the updater answers %q for its protocol", strings.TrimSpace(string(out)))
	}
	return n, nil
}

// samePath reports whether a and b name the same file.
func samePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && filepath.Clean(ra) == filepath.Clean(rb)
}

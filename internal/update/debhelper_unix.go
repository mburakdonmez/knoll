//go:build !windows

package update

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// DebHelper installs one .deb of a Knoll release as root: the deb.install operation of the root helper.
// It fetches nothing. See docs/security.md, "The root helper".
type DebHelper struct {
	Keys      []ed25519.PublicKey
	CallerUID int    // PKEXEC_UID or SUDO_UID: the user that asked for the update
	WorkDir   string // parent of the root-owned copy; "" is os.TempDir()
	Run       Runner
	Log       io.Writer
	Env       []string // more environment for dpkg (the root helper: KNOLL_ROOT_HELPER=1)
}

// Program paths of the helper. It does not use PATH.
const (
	dpkgPath      = "/usr/bin/dpkg"
	dpkgDebPath   = "/usr/bin/dpkg-deb"
	dpkgQueryPath = "/usr/bin/dpkg-query"
	systemctlPath = "/usr/bin/systemctl"
)

// helperEnv is the whole environment of the programs the helper starts.
var helperEnv = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "DEBIAN_FRONTEND=noninteractive", "LC_ALL=C"}

var debName = regexp.MustCompile(`^knoll_[0-9][0-9A-Za-z.~+-]*_[a-z0-9]+\.deb$`)

func (h DebHelper) logf(format string, args ...any) {
	if h.Log != nil {
		fmt.Fprintf(h.Log, format+"\n", args...)
	}
}

// Install checks args and installs the .deb. The error is a *HelperError.
func (h DebHelper) Install(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return helperErr(HelperUsage, "want one /absolute/path/knoll_<version>_<arch>.deb (got %d arguments)", len(args))
	}
	deb := args[0]
	if !filepath.IsAbs(deb) || filepath.Clean(deb) != deb || !debName.MatchString(filepath.Base(deb)) {
		return helperErr(HelperUsage, "%q is not the absolute path of a knoll_<version>_<arch>.deb", deb)
	}
	dir := filepath.Dir(deb)
	work, err := os.MkdirTemp(h.WorkDir, "knoll-update-")
	if err != nil {
		return helperErr(HelperFailed, "make a work folder: %v", err)
	}
	defer os.RemoveAll(work)
	// Copy first, check the copies: the caller cannot change a file after the check.
	copies := map[string]string{}
	for _, f := range []struct {
		name string
		max  int64
	}{{filepath.Base(deb), maxDeb}, {"SHA256SUMS", maxSums}, {"SHA256SUMS.sig", maxSig}} {
		dst := filepath.Join(work, f.name)
		if err := h.copyIn(filepath.Join(dir, f.name), dst, f.max); err != nil {
			return err
		}
		copies[f.name] = dst
	}
	sums, err := os.ReadFile(copies["SHA256SUMS"])
	if err != nil {
		return helperErr(HelperFailed, "%v", err)
	}
	sig, err := os.ReadFile(copies["SHA256SUMS.sig"])
	if err != nil {
		return helperErr(HelperFailed, "%v", err)
	}
	files, err := VerifySums(sums, sig, h.Keys)
	if err != nil {
		return helperErr(HelperSignatureRefused, "%v", err)
	}
	want, ok := files[filepath.Base(deb)]
	if !ok {
		return helperErr(HelperSignatureRefused, "SHA256SUMS does not list %s", filepath.Base(deb))
	}
	copyDeb := copies[filepath.Base(deb)]
	if err := VerifyFile(copyDeb, want); err != nil {
		return helperErr(HelperSignatureRefused, "%s: %v", filepath.Base(deb), err)
	}
	h.logf("signature and checksum of %s verify", filepath.Base(deb))

	fields, err := h.output(ctx, Command{Path: dpkgDebPath, Args: []string{"-f", copyDeb, "Package", "Version"}})
	if err != nil {
		return helperErr(HelperPackageRefused, "read the package fields: %v", err)
	}
	pkg, version := debField(fields, "Package"), debField(fields, "Version")
	if pkg != "knoll" || version == "" {
		return helperErr(HelperPackageRefused, "the package is %q (version %q), not knoll", pkg, version)
	}
	installed, err := h.output(ctx, Command{Path: dpkgQueryPath, Args: []string{"-W", "-f=${Version}", "knoll"}})
	if err != nil || installed == "" {
		return helperErr(HelperPackageRefused, "knoll is not installed: the helper only updates it")
	}
	if err := h.run(ctx, Command{Path: dpkgPath, Args: []string{"--compare-versions", version, "gt", installed}}, nil); err != nil {
		return helperErr(HelperPackageRefused, "knoll %s is not newer than the installed %s", version, installed)
	}
	h.logf("installing knoll %s (installed: %s)", version, installed)
	if err := runTail(ctx, h.runner(), Command{Path: dpkgPath, Args: []string{"-i", copyDeb}, Env: append(append([]string(nil), helperEnv...), h.Env...)}, func(s string) { h.logf("%s", s) }); err != nil {
		return helperErr(HelperFailed, "dpkg: %v", err)
	}
	h.restartUserService(ctx)
	return nil
}

// copyIn copies the regular file src (not a symlink, owned by the caller or root) to dst.
func (h DebHelper) copyIn(src, dst string, max int64) error {
	return copyIn(src, dst, h.CallerUID, max)
}

func (h DebHelper) runner() Runner {
	if h.Run == nil {
		return ExecRunner
	}
	return h.Run
}

func (h DebHelper) run(ctx context.Context, c Command, line func(string)) error {
	c.Env = helperEnv
	return h.runner()(ctx, c, line)
}

func (h DebHelper) output(ctx context.Context, c Command) (string, error) {
	c.Env = helperEnv
	return output(ctx, h.runner(), c)
}

// debField reads "Name: value" from dpkg-deb -f output.
func debField(out, name string) string {
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == name {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// restartUserService restarts the knoll user service of the caller when it runs.
// The desktop app starts again by itself.
func (h DebHelper) restartUserService(ctx context.Context) {
	if h.CallerUID == 0 {
		return
	}
	u, err := user.LookupId(strconv.Itoa(h.CallerUID))
	if err != nil {
		h.logf("no user %d: the knoll service is not restarted", h.CallerUID)
		return
	}
	machine := u.Username + "@"
	if h.run(ctx, Command{Path: systemctlPath, Args: []string{"--user", "-M", machine, "is-active", "--quiet", "knoll.service"}}, nil) != nil {
		return
	}
	if err := h.run(ctx, Command{Path: systemctlPath, Args: []string{"--user", "-M", machine, "restart", "knoll.service"}}, nil); err != nil {
		h.logf("restart the knoll service of %s: %v", u.Username, err)
		return
	}
	h.logf("restarted the knoll service of %s", u.Username)
}

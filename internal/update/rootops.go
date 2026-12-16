package update

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// InHelperEnv is set for dpkg when the root helper installs a .deb: the postinst then leaves the restart of the helper to it.
const InHelperEnv = "KNOLL_ROOT_HELPER"

// RootOps are the update operations of the root helper. They trust no file of the caller: each
// release file must verify with the keys built into the helper.
type RootOps struct {
	Keys    []ed25519.PublicKey // default TrustedKeys()
	Run     Runner              // default ExecRunner
	WorkDir string              // parent of the root-owned copies; "" is os.TempDir()
	GOOS    string              // default runtime.GOOS
	GOARCH  string              // default runtime.GOARCH
}

// Add puts the operations into h.
func (o RootOps) Add(h roothelper.Handlers) {
	h[roothelper.OpHelperUpdate] = o.helperUpdate
	h[roothelper.OpBinaryBackup] = o.binaryBackup
	h[roothelper.OpBinaryInstall] = o.binaryInstall
	h[roothelper.OpBinaryRestore] = o.binaryRestore
	h[roothelper.OpBinaryDropBackup] = o.binaryDropBackup
	o.addOS(h)
}

func (o RootOps) keys() []ed25519.PublicKey {
	if o.Keys != nil {
		return o.Keys
	}
	return TrustedKeys()
}

func (o RootOps) runner() Runner {
	if o.Run != nil {
		return o.Run
	}
	return ExecRunner
}

func (o RootOps) platform() (string, string) {
	goos, goarch := o.GOOS, o.GOARCH
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	return goos, goarch
}

// rootErr maps an error of the release checks to a helper error code.
func rootErr(err error) error {
	var he *HelperError
	if errors.As(err, &he) {
		switch he.Code {
		case HelperSignatureRefused:
			return roothelper.Errorf(roothelper.CodeSignature, "%s", he.Msg)
		case HelperUsage, HelperFileRefused, HelperPackageRefused:
			return roothelper.Errorf(roothelper.CodeRefused, "%s", he.Msg)
		}
		return roothelper.Errorf(roothelper.CodeFailed, "%s", he.Msg)
	}
	return err
}

// release is a knoll binary taken from a release archive that verified: Bin is in the root-owned Work.
type release struct {
	Bin, Work string
	Version   Version
}

func (r *release) drop() { os.RemoveAll(r.Work) }

// verifiedRelease copies archive, SHA256SUMS and SHA256SUMS.sig (next to it) into a root-owned folder,
// checks the copies against the built-in keys, and takes the knoll binary out. app also accepts the
// macOS app archive (helper.update of an app install).
func (o RootOps) verifiedRelease(c *roothelper.Call, archive, version string, app bool) (*release, error) {
	v, ok := ParseVersion(version)
	if !ok {
		return nil, roothelper.Errorf(roothelper.CodeBadArgs, "%q is not a version", version)
	}
	if !filepath.IsAbs(archive) || filepath.Clean(archive) != archive {
		return nil, roothelper.Errorf(roothelper.CodeRefused, "%q is not a clean absolute path", archive)
	}
	goos, goarch := o.platform()
	asset := filepath.Base(archive)
	member := updaterExeName(goos)
	switch {
	case asset == CLIAsset(goos, goarch, v):
	case app && goos == "darwin" && asset == "Knoll-"+v.String()+"-macos-universal.zip":
	default:
		return nil, roothelper.Errorf(roothelper.CodeRefused, "%s is not the knoll archive of v%s for %s/%s", asset, v, goos, goarch)
	}
	work, err := os.MkdirTemp(o.WorkDir, "knoll-root-")
	if err != nil {
		return nil, err
	}
	r := &release{Work: work, Version: v}
	fail := func(err error) (*release, error) {
		r.drop()
		return nil, rootErr(err)
	}
	dir := filepath.Dir(archive)
	for _, f := range []struct {
		name string
		max  int64
	}{{asset, maxDeb}, {"SHA256SUMS", maxSums}, {"SHA256SUMS.sig", maxSig}} {
		if err := copyIn(filepath.Join(dir, f.name), filepath.Join(work, f.name), c.Caller.UID, f.max); err != nil {
			return fail(err)
		}
	}
	sums, err := os.ReadFile(filepath.Join(work, "SHA256SUMS"))
	if err != nil {
		return fail(err)
	}
	sig, err := os.ReadFile(filepath.Join(work, "SHA256SUMS.sig"))
	if err != nil {
		return fail(err)
	}
	files, err := VerifySums(sums, sig, o.keys())
	if err != nil {
		return fail(helperErr(HelperSignatureRefused, "%v", err))
	}
	want, ok := files[asset]
	if !ok {
		return fail(helperErr(HelperSignatureRefused, "SHA256SUMS does not list %s", asset))
	}
	if err := VerifyFile(filepath.Join(work, asset), want); err != nil {
		return fail(helperErr(HelperSignatureRefused, "%s: %v", asset, err))
	}
	c.Line(fmt.Sprintf("The signature and the checksum of %s verify", asset))
	r.Bin = filepath.Join(work, "bin-"+member)
	if strings.HasSuffix(asset, ".zip") {
		err = extractZipFile(filepath.Join(work, asset), member, r.Bin)
	} else {
		err = extractTarFile(filepath.Join(work, asset), member, r.Bin)
	}
	if err != nil {
		return fail(helperErr(HelperFileRefused, "unpack %s: %v", asset, err))
	}
	got, err := BinaryVersion(r.Bin)
	if gv, ok := ParseVersion(got); err != nil || !ok || gv != v {
		return fail(helperErr(HelperFileRefused, "the knoll in %s is not v%s (%s %v)", asset, v, got, err))
	}
	return r, nil
}

// notOlder refuses v when the release binary at path is newer: a rollback uses binary.restore.
func notOlder(path string, v Version) error {
	got, err := BinaryVersion(path)
	if err != nil {
		return nil // missing, or a development build: any release replaces it
	}
	if cur, ok := ParseVersion(got); ok && v.Compare(cur) < 0 {
		return roothelper.Errorf(roothelper.CodeRefused, "v%s is older than the installed %s", v, got)
	}
	return nil
}

// placeBinary installs src at target in one step, with the mode and the owner of the old target.
func placeBinary(src, target string) error {
	mode, uid, gid := uint32(0o755), 0, 0
	if m, u, g, err := fileOwner(target); err == nil {
		mode, uid, gid = m, u, g
	}
	tmp := target + rootNewSuffix
	os.Remove(tmp)
	if err := copyFile(src, tmp, os.FileMode(mode&0o777)); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := chownFile(tmp, uid, gid); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := roothelper.ReplaceFile(tmp, target); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func (o RootOps) helperUpdate(_ context.Context, c *roothelper.Call) (any, error) {
	var a roothelper.BinaryArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	r, err := o.verifiedRelease(c, a.Archive, a.Version, true)
	if err != nil {
		return nil, err
	}
	defer r.drop()
	if err := notOlder(c.Config.Exe, r.Version); err != nil {
		return nil, err
	}
	if err := placeBinary(r.Bin, c.Config.Exe); err != nil {
		return nil, err
	}
	c.Line(fmt.Sprintf("Installed the root helper v%s: it restarts", r.Version))
	c.Restart()
	return nil, nil
}

// knownBinary refuses a path that the config does not name.
func knownBinary(c *roothelper.Call, target string) error {
	if !c.Config.HasBinary(target) {
		return roothelper.Errorf(roothelper.CodeRefused, "%q is not a Knoll binary that this helper may replace", target)
	}
	return nil
}

func (o RootOps) binaryInstall(_ context.Context, c *roothelper.Call) (any, error) {
	var a roothelper.BinaryArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	if err := knownBinary(c, a.Target); err != nil {
		return nil, err
	}
	r, err := o.verifiedRelease(c, a.Archive, a.Version, false)
	if err != nil {
		return nil, err
	}
	defer r.drop()
	if err := notOlder(a.Target, r.Version); err != nil {
		return nil, err
	}
	if err := placeBinary(r.Bin, a.Target); err != nil {
		return nil, err
	}
	c.Line(fmt.Sprintf("Installed knoll v%s at %s", r.Version, a.Target))
	return nil, nil
}

func targetArgs(c *roothelper.Call) (string, error) {
	var a roothelper.BinaryArgs
	if err := c.Decode(&a); err != nil {
		return "", err
	}
	return a.Target, knownBinary(c, a.Target)
}

func (o RootOps) binaryBackup(_ context.Context, c *roothelper.Call) (any, error) {
	target, err := targetArgs(c)
	if err != nil {
		return nil, err
	}
	mode, uid, gid, err := fileOwner(target)
	if err != nil {
		return nil, err
	}
	backup := target + rootBackupSuffix
	os.Remove(backup)
	if err := copyFile(target, backup, os.FileMode(mode&0o777)); err != nil {
		return nil, err
	}
	return nil, chownFile(backup, uid, gid)
}

func (o RootOps) binaryRestore(_ context.Context, c *roothelper.Call) (any, error) {
	target, err := targetArgs(c)
	if err != nil {
		return nil, err
	}
	backup := target + rootBackupSuffix
	fi, err := os.Lstat(backup)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, roothelper.Errorf(roothelper.CodeRefused, "%s is not a regular file", backup)
	}
	return nil, roothelper.ReplaceFile(backup, target)
}

func (o RootOps) binaryDropBackup(_ context.Context, c *roothelper.Call) (any, error) {
	target, err := targetArgs(c)
	if err != nil {
		return nil, err
	}
	if err := os.Remove(target + rootBackupSuffix); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return nil, nil
}

package scripts

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/images"
)

// fakeGh is a gh that serves releases from $FAKE_GH_ROOT/<tag>/: "release view TAG ... --jq"
// prints "name size" for each file, "release view TAG --json isDraft" prints the content of
// $FAKE_GH_ROOT/<tag>.draft (default false), "release download TAG -D DIR -p NAME..." copies
// files. "release upload" and "release edit" only append their name to $FAKE_GH_ROOT/calls.
// "release create" appends "create" and its --verify-tag, and copies the files into the release.
const fakeGh = `#!/bin/bash
set -e
[ "$1" = release ] || { echo "fake gh: $*" >&2; exit 2; }
cmd="$2" tag="$3" dir="$FAKE_GH_ROOT/$3"
shift 3
if [ "$cmd" = create ]; then
	verify=""
	mkdir -p "$dir"
	for a in "$@"; do
		if [ "$a" = --verify-tag ]; then verify=" --verify-tag"; elif [ -f "$a" ]; then cp "$a" "$dir/"; fi
	done
	echo "create$verify" >>"$FAKE_GH_ROOT/calls"
	exit 0
fi
[ -d "$dir" ] || { echo "release not found" >&2; exit 1; }
case "$cmd" in
view)
	case "$*" in
	*isDraft*) cat "$FAKE_GH_ROOT/$tag.draft" 2>/dev/null || echo false ;;
	*) for f in "$dir"/*; do echo "$(basename "$f") $(wc -c <"$f" | tr -d ' ')"; done ;;
	esac ;;
upload | edit) echo "$cmd" >>"$FAKE_GH_ROOT/calls" ;;
download)
	out=.
	while [ $# -gt 0 ]; do
		case "$1" in -D) out="$2"; shift ;; -p) cp "$dir/$2" "$out/"; shift ;; esac
		shift
	done ;;
*) echo "fake gh: release $cmd" >&2; exit 2 ;;
esac
`

// fakeGit is git with a fake origin for tags: "ls-remote" prints the commit in $FAKE_GH_ROOT/remote-tag for the ref in its
// last argument (no file: no tag), no tag exists locally, and "tag" and "push" append their arguments to
// $FAKE_GH_ROOT/calls. Other commands run $REAL_GIT.
const fakeGit = `#!/bin/bash
args=("$@")
i=0
while [ "${args[$i]}" = -c ]; do i=$((i + 2)); done
case "${args[$i]}" in
ls-remote)
	[ -f "$FAKE_GH_ROOT/remote-tag" ] && printf '%s\t%s\n' "$(cat "$FAKE_GH_ROOT/remote-tag")" "${args[${#args[@]}-1]}"
	exit 0 ;;
tag | push) echo "${args[*]:$i}" >>"$FAKE_GH_ROOT/calls"; exit 0 ;;
rev-parse)
	case "$*" in *refs/tags/*) exit 1 ;; esac ;;
esac
exec "$REAL_GIT" "$@"
`

// imagesFixture is a complete images release images-<images.Version>, signed with a test key.
type imagesFixture struct {
	root, dir, pubkeys string
	priv               ed25519.PrivateKey
	bin, realGit       string
}

func newImagesFixture(t *testing.T) *imagesFixture {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("the release scripts run on macOS and Linux")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	fx := &imagesFixture{root: t.TempDir(), priv: priv, bin: t.TempDir(), realGit: realGit}
	fx.dir = filepath.Join(fx.root, "images-"+images.Version)
	fx.pubkeys = filepath.Join(t.TempDir(), "keys")
	write(t, fx.pubkeys, "# test key\n"+base64.StdEncoding.EncodeToString(pub)+"\n")
	for name, body := range map[string]string{"gh": fakeGh, "git": fakeGit} {
		write(t, filepath.Join(fx.bin, name), body)
		if err := os.Chmod(filepath.Join(fx.bin, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var entries []string
	for _, spec := range []string{"desktop/amd64", "desktop/arm64", "shell/amd64", "shell/arm64"} {
		kind, arch, _ := strings.Cut(spec, "/")
		name := fmt.Sprintf("knoll-image-%s-%s-linux-%s.tar.zst", kind, images.Version, arch)
		body := strings.Repeat(spec, 10)
		write(t, filepath.Join(fx.dir, name), body)
		entries = append(entries, fmt.Sprintf("\n    {\"kind\": \"%s\", \"os\": \"linux\", \"arch\": \"%s\", \"file\": \"%s\", \"size\": %d, \"image_size\": %d}", kind, arch, name, len(body), 3*len(body)))
	}
	write(t, filepath.Join(fx.dir, fx.manifest()), fmt.Sprintf("{\n  \"version\": \"%s\",\n  \"images\": [%s\n  ]\n}\n", images.Version, strings.Join(entries, ",")))
	fx.sign(t, priv)
	return fx
}

func (fx *imagesFixture) manifest() string { return "knoll-images-" + images.Version + ".json" }

// sign writes SHA256SUMS of the images and the manifest, and its signature with key.
func (fx *imagesFixture) sign(t *testing.T, key ed25519.PrivateKey) {
	t.Helper()
	names, _ := filepath.Glob(filepath.Join(fx.dir, "knoll-*"))
	var sums bytes.Buffer
	for _, p := range names {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(b)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(h[:]), filepath.Base(p))
	}
	write(t, filepath.Join(fx.dir, "SHA256SUMS"), sums.String())
	write(t, filepath.Join(fx.dir, "SHA256SUMS.sig"), base64.StdEncoding.EncodeToString(ed25519.Sign(key, sums.Bytes()))+"\n")
}

// env is the environment of images-release.sh with the fakes, and extra.
func (fx *imagesFixture) env(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "KNOLL_") {
			env = append(env, kv)
		}
	}
	return append(append(env, "PATH="+fx.bin+":"+os.Getenv("PATH"), "FAKE_GH_ROOT="+fx.root, "REAL_GIT="+fx.realGit,
		"GH_TOKEN=test", "KNOLL_RELEASE_PUBKEYS="+fx.pubkeys, "KNOLL_RELEASE_EMAIL=owner@example.org"), extra...)
}

// check runs images-release.sh check and returns the state and the reason.
func (fx *imagesFixture) check(t *testing.T) (string, string) {
	t.Helper()
	cmd := exec.Command("bash", "images-release.sh", "check")
	cmd.Env = fx.env()
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("images-release.sh check: %v\n%s", err, errOut.String())
	}
	return strings.TrimSpace(out.String()), errOut.String()
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestImagesReleaseCheck is the decision of release.sh: reuse a complete
// images release, build when it is missing or partial.
func TestImagesReleaseCheck(t *testing.T) {
	tarball := "knoll-image-desktop-" + images.Version + "-linux-arm64.tar.zst"
	for _, tc := range []struct {
		name, state, reason string
		change              func(t *testing.T, fx *imagesFixture)
	}{
		{"complete", "complete", "", func(*testing.T, *imagesFixture) {}},
		{"missing", "missing", "no release images-" + images.Version, func(t *testing.T, fx *imagesFixture) {
			if err := os.RemoveAll(fx.dir); err != nil {
				t.Fatal(err)
			}
		}},
		{"no image", "partial", "has no " + tarball, func(t *testing.T, fx *imagesFixture) {
			os.Remove(filepath.Join(fx.dir, tarball))
		}},
		{"no signature", "partial", "has no SHA256SUMS.sig", func(t *testing.T, fx *imagesFixture) {
			os.Remove(filepath.Join(fx.dir, "SHA256SUMS.sig"))
		}},
		{"other key", "partial", "SHA256SUMS.sig does not verify", func(t *testing.T, fx *imagesFixture) {
			_, other, _ := ed25519.GenerateKey(rand.Reader)
			fx.sign(t, other)
		}},
		{"changed manifest", "partial", "does not match SHA256SUMS", func(t *testing.T, fx *imagesFixture) {
			write(t, filepath.Join(fx.dir, fx.manifest()), "{}\n")
		}},
		{"other size", "partial", tarball + " has 999 bytes, ", func(t *testing.T, fx *imagesFixture) {
			write(t, filepath.Join(fx.dir, tarball), strings.Repeat("x", 999))
		}},
		{"extra file in SHA256SUMS", "partial", "SHA256SUMS lists", func(t *testing.T, fx *imagesFixture) {
			write(t, filepath.Join(fx.dir, "knoll-extra"), "x")
			fx.sign(t, fx.priv)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newImagesFixture(t)
			tc.change(t, fx)
			state, reason := fx.check(t)
			if state != tc.state || !strings.Contains(reason, tc.reason) {
				t.Fatalf("state %q, reason %q; want %q with %q", state, reason, tc.state, tc.reason)
			}
		})
	}
}

// TestImagesReleasePublishPublished: the release scripts never change the files of a published
// release. publish stops before any upload when images-<imgver> is published, and publishes a
// draft after the tag push and the upload.
func TestImagesReleasePublishPublished(t *testing.T) {
	head := headCommit(t)
	tag := "images-" + images.Version
	for _, tc := range []struct {
		name, draft string
		ok          bool
		calls       string
	}{
		{"published", "false", false, ""},
		{"draft", "true", true, "tag -a " + tag + " -m Knoll den images " + images.Version + " " + head + "\npush -q origin refs/tags/" + tag + "\nupload\nedit\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newImagesFixture(t)
			write(t, filepath.Join(fx.root, tag+".draft"), tc.draft+"\n")
			cmd := exec.Command("bash", "images-release.sh", "publish", fx.dir)
			cmd.Env = fx.env("KNOLL_IMAGES_TARGET=" + head)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.ok {
				t.Fatalf("publish: %v, want ok %v\n%s", err, tc.ok, out)
			}
			if !tc.ok && !strings.Contains(string(out), "is published, and the release scripts do not change its files: ") {
				t.Fatalf("no published message:\n%s", out)
			}
			calls, _ := os.ReadFile(filepath.Join(fx.root, "calls"))
			if string(calls) != tc.calls {
				t.Fatalf("calls %q, want %q", calls, tc.calls)
			}
		})
	}
}

// TestImagesReleasePublishTag: a new images release gets an annotated tag that publish pushes with
// KNOLL_TAG_URL before gh release create --verify-tag, so GitHub never makes the tag with the job
// token (the tag ruleset lets only the admin and the tag deploy key create it).
func TestImagesReleasePublishTag(t *testing.T) {
	head := headCommit(t)
	tag := "images-" + images.Version
	for _, tc := range []struct {
		name, remote string
		ok           bool
		calls        string
	}{
		{"new", "", true, "tag -a " + tag + " -m Knoll den images " + images.Version + " " + head +
			"\npush -q git@knoll-tag:owner/knoll.git refs/tags/" + tag + "\ncreate --verify-tag\n"},
		{"on origin", head, true, "create --verify-tag\n"},
		{"on origin elsewhere", strings.Repeat("0", 40), false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newImagesFixture(t)
			src := filepath.Join(t.TempDir(), "src")
			if err := os.Rename(fx.dir, src); err != nil {
				t.Fatal(err)
			}
			if tc.remote != "" {
				write(t, filepath.Join(fx.root, "remote-tag"), tc.remote+"\n")
			}
			cmd := exec.Command("bash", "images-release.sh", "publish", src)
			cmd.Env = fx.env("KNOLL_IMAGES_TARGET="+head, "KNOLL_TAG_URL=git@knoll-tag:owner/knoll.git")
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.ok {
				t.Fatalf("publish: %v, want ok %v\n%s", err, tc.ok, out)
			}
			if !tc.ok && !strings.Contains(string(out), "origin has tag "+tag+" on ") {
				t.Fatalf("no message about the tag of origin:\n%s", out)
			}
			calls, _ := os.ReadFile(filepath.Join(fx.root, "calls"))
			if string(calls) != tc.calls {
				t.Fatalf("calls %q, want %q", calls, tc.calls)
			}
		})
	}
}

func headCommit(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		t.Skipf("no git commit: %v", err)
	}
	return strings.TrimSpace(string(out))
}

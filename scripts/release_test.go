package scripts

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestReleaseNeedsLinuxHost: release.sh has no default build host. Without
// KNOLL_LINUX_HOST it stops before it builds, and it names the variable.
func TestReleaseNeedsLinuxHost(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "scripts")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"release.sh", "lib.sh"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", filepath.Join(dir, "release.sh"), "--dry-run", "9.9.9")
	cmd.Dir = root
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "KNOLL_") && !strings.HasPrefix(kv, "UPDATETEST=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("release.sh without KNOLL_LINUX_HOST: %v, want exit 1\n%s", err, out)
	}
	if !strings.Contains(string(out), "set KNOLL_LINUX_HOST") {
		t.Fatalf("the message does not name KNOLL_LINUX_HOST:\n%s", out)
	}
}

// fakeReleaseGh is a gh for release.sh. Each call goes to $FAKE_GH_LOG. A release TAG exists when
// $FAKE_GH_DIR/TAG.draft exists: "release view --json isDraft" prints its content, "--json assets"
// prints $FAKE_GH_DIR/TAG.assets, "--json isImmutable" prints TAG.immutable (default false), and
// "release download" copies from TAG.files/. "api .../immutable-releases" prints the file
// immutable-releases, else it fails with HTTP 404. With FAKE_GH_EDIT=1, "release create", "upload"
// and "edit" keep the draft state and the files in TAG.draft and TAG.files/, and "--json assets"
// lists TAG.files/ when there is no TAG.assets. Other calls that change GitHub fail.
const fakeReleaseGh = `#!/bin/bash
echo "$*" >>"$FAKE_GH_LOG"
case "$1 $2" in
"auth token") echo test-token ;;
"repo view") echo "$FAKE_GH_VISIBILITY" ;;
"api repos/"*/immutable-releases)
	cat "$FAKE_GH_DIR/immutable-releases" 2>/dev/null || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; } ;;
"release view")
	f="$FAKE_GH_DIR/$3"
	[ -f "$f.draft" ] || { echo "release not found" >&2; exit 1; }
	case "$*" in
	*isDraft*) cat "$f.draft" ;;
	*isImmutable*) cat "$f.immutable" 2>/dev/null || echo false ;;
	*assets*)
		[ ! -f "$f.assets" ] || { cat "$f.assets"; exit; }
		for p in "$f.files"/*; do
			[ ! -f "$p" ] || echo "${p##*/} $(($(wc -c <"$p")))"
		done ;;
	esac ;;
"release download")
	f="$FAKE_GH_DIR/$3"
	shift 3
	out=.
	while [ $# -gt 0 ]; do
		case "$1" in -D) out="$2"; shift ;; -p) cp "$f.files/$2" "$out/" || exit 1; shift ;; esac
		shift
	done ;;
"release create" | "release upload" | "release edit")
	[ "$FAKE_GH_EDIT" = 1 ] || { echo "fake gh: $*" >&2; exit 3; }
	f="$FAKE_GH_DIR/$3"
	[ "$2" != create ] || echo false >"$f.draft"
	shift 3
	mkdir -p "$f.files"
	for a in "$@"; do
		case "$a" in
		--draft) echo true >"$f.draft" ;;
		--draft=false) echo false >"$f.draft" ;;
		*) [ ! -f "$a" ] || cp "$a" "$f.files/" ;;
		esac
	done ;;
*) echo "fake gh: $*" >&2; exit 3 ;;
esac
`

// releaseRepo is a copy of release.sh in a git repository with an origin, with stubs for the
// other release scripts, the build tools and gh.
type releaseRepo struct {
	root, bin, ghDir, ghLog string
	env                     []string
}

func newReleaseRepo(t *testing.T) *releaseRepo {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("the release scripts run on macOS and Linux")
	}
	base := t.TempDir()
	r := &releaseRepo{root: filepath.Join(base, "repo"), bin: filepath.Join(base, "bin"), ghDir: filepath.Join(base, "gh")}
	r.ghLog = filepath.Join(r.ghDir, "log")
	for _, f := range []string{"release.sh", "lib.sh"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(r.root, "scripts", f), string(b))
	}
	for name, body := range map[string]string{
		"release-key.sh":    `echo "$*" >>"$FAKE_GH_DIR/release-key.log"; [ "$1" != sign ] || echo signature >"$2.sig"`,
		"release-ghcr.sh":   "exit 0",
		"release-notes.sh":  "echo notes",
		"build-images.sh":   "printf 'knoll-image-a.tar.zst\\nknoll-images-abc.json\\n'",
		"images-release.sh": `echo "${FAKE_IMAGES_STATE:-complete}"; echo "fake images state" >&2`,
		"install.sh":        "echo install.sh",
		"install.ps1":       "Write-Host install.ps1",
	} {
		write(t, filepath.Join(r.root, "scripts", name), "#!/bin/bash\n"+body+"\n")
	}
	write(t, filepath.Join(r.root, ".gitignore"), "dist/\n")
	write(t, filepath.Join(r.bin, "gh"), fakeReleaseGh)
	for _, tool := range []string{"bun", "makensis", "lipo", "hdiutil", "codesign", "zip", "unzip", "curl", "shasum", "file", "zstd"} {
		if _, err := exec.LookPath(tool); err != nil {
			write(t, filepath.Join(r.bin, tool), "#!/bin/sh\nexit 0\n")
		}
	}
	for _, dir := range []string{filepath.Join(r.root, "scripts"), r.bin} {
		names, _ := filepath.Glob(filepath.Join(dir, "*"))
		for _, p := range names {
			if err := os.Chmod(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.MkdirAll(r.ghDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "KNOLL_") && !strings.HasPrefix(kv, "UPDATETEST=") && !strings.HasPrefix(kv, "GIT_") &&
			!strings.HasPrefix(kv, "GH_") && !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "PATH=") {
			r.env = append(r.env, kv)
		}
	}
	r.env = append(r.env, "HOME="+base, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"PATH="+r.bin+":"+os.Getenv("PATH"), "FAKE_GH_DIR="+r.ghDir, "FAKE_GH_LOG="+r.ghLog,
		"FAKE_GH_VISIBILITY=PRIVATE", "KNOLL_LINUX_HOST=local")
	r.git(t, "", "init", "-q", "-b", "main", ".")
	r.git(t, "", "init", "-q", "--bare", filepath.Join(base, "origin.git"))
	r.git(t, "", "remote", "add", "origin", filepath.Join(base, "origin.git"))
	return r
}

// git runs git in the repository; who is "name <email>" for the author and the committer.
func (r *releaseRepo) git(t *testing.T, who string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.root
	cmd.Env = r.env
	if who != "" {
		name, email, _ := strings.Cut(strings.TrimSuffix(who, ">"), " <")
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email,
			"GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// commit commits all files with the author and the committer given as "name <email>".
func (r *releaseRepo) commit(t *testing.T, author, committer, msg string) {
	t.Helper()
	write(t, filepath.Join(r.root, "file"), msg)
	r.git(t, "", "add", "-A")
	an, ae, _ := strings.Cut(strings.TrimSuffix(author, ">"), " <")
	cn, ce, _ := strings.Cut(strings.TrimSuffix(committer, ">"), " <")
	cmd := exec.Command("git", "commit", "-q", "-m", msg)
	cmd.Dir = r.root
	cmd.Env = append(r.env, "GIT_AUTHOR_NAME="+an, "GIT_AUTHOR_EMAIL="+ae, "GIT_COMMITTER_NAME="+cn, "GIT_COMMITTER_EMAIL="+ce)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
}

// firstRelease makes the first commit and the release tag v0.0.1 of me, so that the next release has an identity.
func (r *releaseRepo) firstRelease(t *testing.T) {
	t.Helper()
	r.commit(t, me, me, "first")
	r.git(t, me, "tag", "-a", "v0.0.1", "-m", "Knoll v0.0.1")
}

// release pushes main and runs release.sh with args and env. It returns the output and the exit code.
func (r *releaseRepo) release(t *testing.T, env []string, args ...string) (string, int) {
	t.Helper()
	r.git(t, "", "push", "-q", "origin", "main")
	cmd := exec.Command("bash", append([]string{"scripts/release.sh"}, args...)...)
	cmd.Dir = r.root
	cmd.Env = append(append([]string{}, r.env...), env...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &exit):
		return string(out), exit.ExitCode()
	}
	t.Fatalf("release.sh: %v", err)
	return "", 0
}

// published makes the GitHub release tag published, with no files.
func (r *releaseRepo) published(t *testing.T, tag string) {
	write(t, filepath.Join(r.ghDir, tag+".draft"), "false\n")
}

// ghChanges are the gh calls that change GitHub.
func (r *releaseRepo) ghChanges() []string {
	b, _ := os.ReadFile(r.ghLog)
	var changes []string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "release create") || strings.HasPrefix(l, "release edit") ||
			strings.HasPrefix(l, "release upload") || strings.HasPrefix(l, "repo create") {
			changes = append(changes, l)
		}
	}
	return changes
}

const (
	me   = "Release Owner <owner@example.org>"
	work = "Release Owner <owner@work.example.com>"
	// The committer of a merge on GitHub, and the author of a Dependabot commit.
	github     = "GitHub <noreply@github.com>"
	dependabot = "dependabot[bot] <49699333+dependabot[bot]@users.noreply.github.com>"
)

// TestReleaseIdentityGuard: release.sh refuses to publish when a commit since the last release
// tag has another author or committer email than the release identity, before it builds or
// changes anything on GitHub. A merge on GitHub of the release identity or of Dependabot passes.
func TestReleaseIdentityGuard(t *testing.T) {
	for _, tc := range []struct {
		name              string
		author, committer string
		env               []string
		refused           bool
	}{
		{"work author", work, me, nil, true},
		{"work committer", me, work, nil, true},
		{"same identity", me, me, nil, false},
		{"KNOLL_RELEASE_EMAIL allows another address", work, work, []string{"KNOLL_RELEASE_EMAIL=owner@work.example.com"}, false},
		{"KNOLL_RELEASE_EMAIL refuses the address of the tag", me, me, []string{"KNOLL_RELEASE_EMAIL=owner@work.example.com"}, true},
		{"merge on GitHub", me, github, nil, false},
		{"merge of Dependabot on GitHub", dependabot, github, nil, false},
		{"KNOLL_RELEASE_EMAIL allows its merge on GitHub", work, github, []string{"KNOLL_RELEASE_EMAIL=owner@work.example.com"}, false},
		{"KNOLL_RELEASE_EMAIL refuses another merge on GitHub", me, github, []string{"KNOLL_RELEASE_EMAIL=owner@work.example.com"}, true},
		{"merge of another author on GitHub", work, github, nil, true},
		{"GitHub as author", github, github, nil, true},
		{"Dependabot with the release committer", dependabot, me, nil, true},
		{"Dependabot as committer", dependabot, dependabot, nil, true},
		{"address similar to GitHub", me, "GitHub <noreply@github.com.example.org>", nil, true},
		{"address similar to Dependabot", "dependabot[bot] <1+dependabot[bot]@users.noreply.github.com>", github, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReleaseRepo(t)
			r.commit(t, me, me, "first")
			r.git(t, me, "tag", "-a", "v0.1.0", "-m", "Knoll v0.1.0")
			r.commit(t, tc.author, tc.committer, "second change")
			r.published(t, "v0.1.1")
			out, code := r.release(t, tc.env, "0.1.1")
			if code != 1 {
				t.Fatalf("exit %d, want 1:\n%s", code, out)
			}
			if got := strings.Contains(out, "have another email than"); got != tc.refused {
				t.Fatalf("refused %v, want %v:\n%s", got, tc.refused, out)
			}
			if tc.refused {
				if !strings.Contains(out, "second change") {
					t.Fatalf("the message does not name the commit:\n%s", out)
				}
				if b, _ := os.ReadFile(r.ghLog); strings.Contains(string(b), "release") {
					t.Fatalf("release.sh went on to the GitHub release:\n%s", b)
				}
			} else if !strings.Contains(out, "identity: the 1 commits since v0.1.0 have author and committer") {
				t.Fatalf("no identity line:\n%s", out)
			}
			if c := r.ghChanges(); len(c) > 0 {
				t.Fatalf("release.sh changed GitHub: %v", c)
			}
		})
	}
}

// TestReleaseIdentityNoTag: without an earlier release tag, or with a tag that has no tagger, the release has no
// identity. A release that publishes stops and names KNOLL_RELEASE_EMAIL. A dry run shows the message and continues.
func TestReleaseIdentityNoTag(t *testing.T) {
	const notChecked = "identity: HEAD has no earlier release tag v*: the commit identities are not checked"
	for _, tag := range []struct{ name, why string }{
		{"no tag", "HEAD has no earlier release tag v*, so the release has no identity. When origin has release tags, run: git fetch --tags origin. Else set KNOLL_RELEASE_EMAIL"},
		{"lightweight tag", "the last release tag v0.0.1 has no tagger, so the release has no identity. Set KNOLL_RELEASE_EMAIL"},
	} {
		t.Run(tag.name, func(t *testing.T) {
			r := newReleaseRepo(t)
			r.commit(t, me, me, "first")
			if tag.name == "lightweight tag" {
				r.git(t, "", "tag", "v0.0.1")
			}
			for _, tc := range []struct {
				args string
				env  []string
				code int
			}{
				{"0.1.0", nil, 1},
				{"--preflight 0.1.0", nil, 1},
				{"--dry-run 0.1.0", nil, 0},
				{"--preflight --skip-upload 0.1.0", nil, 0},
				{"--preflight 0.1.0", []string{"KNOLL_RELEASE_EMAIL=owner@example.org"}, 0},
			} {
				out, code := r.release(t, tc.env, strings.Fields(tc.args)...)
				if code != tc.code || strings.Contains(out, tag.why) != (tc.env == nil) {
					t.Fatalf("release.sh %s %v: exit %d, want %d, with the message %q only without KNOLL_RELEASE_EMAIL:\n%s", tc.args, tc.env, code, tc.code, tag.why, out)
				}
				if strings.Contains(out, notChecked) != (code == 0 && tag.name == "no tag") || strings.Contains(out, "have another email than") {
					t.Fatalf("release.sh %s: a wrong line about the check of the commits:\n%s", tc.args, out)
				}
				if tc.env != nil && !strings.Contains(out, "are from owner@example.org <owner@example.org>\n") {
					t.Fatalf("release.sh %s: no line with the release identity:\n%s", tc.args, out)
				}
				if b, _ := os.ReadFile(r.ghLog); code != 0 && len(b) > 0 {
					t.Fatalf("release.sh %s called gh before it stopped:\n%s", tc.args, b)
				}
			}
		})
	}
}

// TestReleaseIdentity runs a full release from a commit of Dependabot, and the preflight of the next one. The tags and
// the tap commit have the release identity, never that of the last commit or of this machine (issue #86).
func TestReleaseIdentity(t *testing.T) {
	const newEmail = "owner@new.example.org"
	for _, tc := range []struct {
		name    string
		lastTag bool
		env     []string
		want    string
		next    string // the author of the commit after the release
		tagged  bool   // v0.1.0 is on origin only, before the release
	}{
		{"tagger of the last release tag", true, nil, me, me, false},
		{"the tag is on origin only", true, nil, me, me, true},
		{"KNOLL_RELEASE_EMAIL, with a work identity on this machine", true, []string{"KNOLL_RELEASE_EMAIL=" + newEmail,
			"GIT_AUTHOR_NAME=Work", "GIT_AUTHOR_EMAIL=owner@work.example.com", "GIT_COMMITTER_NAME=Work", "GIT_COMMITTER_EMAIL=owner@work.example.com"},
			"Release Owner <" + newEmail + ">", "Release Owner <" + newEmail + ">", false},
		{"KNOLL_RELEASE_EMAIL without an earlier tag", false, []string{"KNOLL_RELEASE_EMAIL=" + newEmail},
			newEmail + " <" + newEmail + ">", "Release Owner <" + newEmail + ">", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReleaseRepo(t)
			tap := r.fullRelease(t)
			if tc.lastTag {
				r.firstRelease(t)
			} else {
				r.commit(t, me, me, "first")
			}
			r.commit(t, dependabot, github, "Bump a dependency")
			origin := filepath.Join(filepath.Dir(r.root), "origin.git")
			var tagged string
			if tc.tagged {
				r.originTag(t, me)
				tagged = r.gitOut(t, origin, "rev-parse", "refs/tags/v0.1.0")
			}
			for name, b := range r.releaseFiles(t, "0.1.0") {
				if !strings.HasPrefix(name, "install.") {
					write(t, filepath.Join(r.root, "dist", "0.1.0", name), string(b))
				}
			}
			write(t, filepath.Join(r.root, "dist", "0.1.0", ".checks"), "")
			out, code := r.release(t, append([]string{"FAKE_GH_EDIT=1", "KNOLL_TAP_URL=" + tap}, tc.env...), "0.1.0")
			if code != 0 {
				t.Fatalf("exit %d, want 0:\n%s", code, out)
			}
			if !strings.Contains(out, "identity: the tags and the tap commit of v0.1.0 are from "+tc.want+"\n") {
				t.Errorf("no line with the release identity %s:\n%s", tc.want, out)
			}
			local, onOrigin := r.gitOut(t, r.root, "rev-parse", "refs/tags/v0.1.0"), r.gitOut(t, origin, "rev-parse", "refs/tags/v0.1.0")
			if local != onOrigin || (tc.tagged && onOrigin != tagged) {
				t.Errorf("the tag v0.1.0 is %s, and %s on origin, want the same tag (before the release: %q)", local, onOrigin, tagged)
			}
			for _, tag := range []string{"v0.1.0", "images-abc"} {
				if got := r.gitOut(t, origin, "for-each-ref", "--format=%(taggername) %(taggeremail)", "refs/tags/"+tag); got != tc.want {
					t.Errorf("the tagger of %s is %q, want %q", tag, got, tc.want)
				}
			}
			if got := r.gitOut(t, tap, "log", "-1", "--format=%an <%ae>, %cn <%ce>, %s", "main"); got != tc.want+", "+tc.want+", knoll 0.1.0" {
				t.Errorf("the tap commit has %q, want author and committer %q", got, tc.want)
			}

			r.commit(t, tc.next, tc.next, "after the release")
			out, code = r.release(t, nil, "--preflight", "0.1.1")
			if code != 0 || !strings.Contains(out, "identity: the 1 commits since v0.1.0 have author and committer") {
				t.Errorf("the next release: exit %d, want 0 with 1 checked commit:\n%s", code, out)
			}
		})
	}
}

// originTag makes the tag v0.1.0 on HEAD, annotated by who or lightweight without who, and moves it to origin.
func (r *releaseRepo) originTag(t *testing.T, who string) {
	t.Helper()
	r.tag(t, who)
	r.git(t, "", "push", "-q", "origin", "refs/tags/v0.1.0")
	r.git(t, "", "tag", "-d", "v0.1.0")
}

// tag makes the local tag v0.1.0 on HEAD, annotated by who, or lightweight without who.
func (r *releaseRepo) tag(t *testing.T, who string) {
	t.Helper()
	if who == "" {
		r.git(t, "", "tag", "v0.1.0")
	} else {
		r.git(t, who, "tag", "-a", "v0.1.0", "-m", "made before the release")
	}
}

// TestReleaseLastTag: the last release tag gives the identity and the start of the identity guard. The tag of this
// version and a tag that is not a release tag do not count, also when they are nearer to HEAD.
func TestReleaseLastTag(t *testing.T) {
	for _, tc := range []struct{ tag, tagger string }{
		{"v0.1.0", me}, {"images-old", work}, {"v9/x", work}, {"v9.9.9/x", work}, {"v9", work},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			r := newReleaseRepo(t)
			r.firstRelease(t)
			r.commit(t, work, work, "second change")
			r.git(t, tc.tagger, "tag", "-a", tc.tag, "-m", tc.tag)
			out, code := r.release(t, nil, "--preflight", "0.1.0")
			if code != 1 || !strings.Contains(out, "are from "+me+"\n") || !strings.Contains(out, "commits since v0.0.1 have another email than") {
				t.Fatalf("exit %d, want 1 with the identity %s and the commits since v0.0.1:\n%s", code, me, out)
			}
		})
	}
}

// TestRemoteTagCommit: a ref of origin counts as a release tag only with its exact name.
func TestRemoteTagCommit(t *testing.T) {
	r := newReleaseRepo(t)
	r.commit(t, me, me, "first")
	r.git(t, "", "push", "-q", "origin", "HEAD:refs/heads/x/refs/tags/v0.1.0")
	r.git(t, me, "tag", "-a", "x/refs/tags/v0.1.0", "-m", "not a release tag")
	r.git(t, "", "push", "-q", "origin", "refs/tags/x/refs/tags/v0.1.0")
	r.commit(t, me, me, "second")
	commit := func() string {
		t.Helper()
		cmd := exec.Command("bash", "-c", ". scripts/lib.sh; remote_tag_commit v0.1.0")
		cmd.Dir, cmd.Env = r.root, r.env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("remote_tag_commit: %v\n%s", err, out)
		}
		return string(out)
	}
	if got := commit(); got != "" {
		t.Errorf("no tag v0.1.0 on origin: got %q, want nothing", got)
	}
	head := r.gitOut(t, r.root, "rev-parse", "HEAD")
	for _, who := range []string{"", me} {
		r.originTag(t, who)
		if got := commit(); got != head {
			t.Errorf("tag v0.1.0 of %q: got %q, want %q", who, got, head)
		}
		r.git(t, "", "push", "-q", "origin", ":refs/tags/v0.1.0")
	}
}

// TestReleaseGhcrTags: the server images get x.y and latest when origin has no newer release tag. A ref counts as a
// release tag only with its exact name. Docker is a fake: the test uses no engine and no registry.
func TestReleaseGhcrTags(t *testing.T) {
	r := newReleaseRepo(t)
	b, err := os.ReadFile("release-ghcr.sh")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(r.root, "scripts", "release-ghcr.sh"), string(b))
	write(t, filepath.Join(r.root, "deploy", "docker", "Dockerfile"), "FROM golang:1.99.0-alpine@sha256:abc AS build\n")
	for name, body := range map[string]string{
		"docker": `[ "$1 $2" != "buildx imagetools" ]`, // the registry has no image
		"go":     "echo go1.99.0",
	} {
		write(t, filepath.Join(r.bin, name), "#!/bin/bash\n"+body+"\n")
		if err := os.Chmod(filepath.Join(r.bin, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.commit(t, me, me, "first")
	for _, tc := range []struct{ tag, want string }{
		{"v0.1.0", "0.2.0 0.2 latest"},
		{"x/refs/tags/v0.2.9", "0.2.0 0.2 latest"},
		{"x/refs/tags/v99.0.0", "0.2.0 0.2 latest"},
		{"v0.3.0", "0.2.0 0.2"},
		{"v0.2.1", "0.2.0"},
	} {
		r.git(t, "", "tag", tc.tag)
		r.git(t, "", "push", "-q", "origin", "refs/tags/"+tc.tag)
		cmd := exec.Command("bash", "scripts/release-ghcr.sh", "--dry-run", "publish", "0.2.0")
		cmd.Dir = r.root
		cmd.Env = append(append([]string{}, r.env...), "DOCKER_HOST=unix:///nonexistent", "KNOLL_GHCR_REPO=registry.example.org/owner")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "GHCR: tags "+tc.want+", ") {
			t.Errorf("after the tag %s: %v, want the tags %q:\n%s", tc.tag, err, tc.want, out)
		}
	}
}

// TestReleaseExistingTag: a tag of this version that has no tagger or not the release email stops a release that is not
// published, before the builds and the draft. A dry run shows the message and continues.
func TestReleaseExistingTag(t *testing.T) {
	const noTagger, otherTagger = "its tagger is missing (a lightweight tag), not the release email owner@example.org", "its tagger is owner@work.example.com, not the release email owner@example.org"
	const deleteTag, nextVersion = "delete it (git tag -d v0.1.0)", "A tag on origin cannot change: release the next version"
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *releaseRepo)
		draft bool
		want  []string // parts of the message; nil: the release continues
	}{
		{"local, lightweight", func(t *testing.T, r *releaseRepo) { r.tag(t, "") }, false, []string{noTagger, deleteTag}},
		{"local, another tagger, draft", func(t *testing.T, r *releaseRepo) { r.tag(t, work) }, true, []string{otherTagger, deleteTag}},
		{"local, release identity", func(t *testing.T, r *releaseRepo) { r.tag(t, me) }, true, nil},
		{"origin, lightweight, draft", func(t *testing.T, r *releaseRepo) { r.originTag(t, "") }, true, []string{noTagger, nextVersion}},
		{"origin, another tagger", func(t *testing.T, r *releaseRepo) { r.originTag(t, work) }, false, []string{otherTagger, nextVersion}},
		{"another tag on origin", func(t *testing.T, r *releaseRepo) { r.originTag(t, work); r.tag(t, me) }, false,
			[]string{"cannot get the tag v0.1.0 of origin", deleteTag}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReleaseRepo(t)
			r.firstRelease(t)
			r.commit(t, me, me, "second change")
			tc.setup(t, r)
			if tc.draft {
				write(t, filepath.Join(r.ghDir, "v0.1.0.draft"), "true\n")
			}
			for _, args := range []string{"--preflight 0.1.0", "0.1.0", "--preflight --skip-upload 0.1.0", "--dry-run 0.1.0"} {
				publishes := args == "0.1.0" || args == "--preflight 0.1.0"
				if args == "0.1.0" && tc.want == nil {
					continue // TestReleaseIdentity makes the full release
				}
				out, code := r.release(t, nil, strings.Fields(args)...)
				if want := publishes && tc.want != nil; (code != 0) != want {
					t.Fatalf("release.sh %s: exit %d, want a stop: %v:\n%s", args, code, want, out)
				}
				for _, w := range tc.want {
					if !strings.Contains(out, w) {
						t.Errorf("release.sh %s: no %q:\n%s", args, w, out)
					}
				}
				if publishes && strings.Contains(out, "UI: bun run build") || len(r.ghChanges()) > 0 {
					t.Fatalf("release.sh %s built or changed GitHub: %v\n%s", args, r.ghChanges(), out)
				}
			}
		})
	}
}

// publishImages runs images-release.sh sign and publish by hand, without release.sh.
func (r *releaseRepo) publishImages(t *testing.T) (string, error) {
	t.Helper()
	r.git(t, "", "push", "-q", "origin", "main")
	cmd := exec.Command("bash", "-c", `export DIST="$PWD/dist/images-abc" && mkdir -p "$DIST" && scripts/build-images.sh && scripts/images-release.sh sign "$DIST" && scripts/images-release.sh publish "$DIST"`)
	cmd.Dir = r.root
	cmd.Env = append(append([]string{}, r.env...), "FAKE_GH_EDIT=1")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestImagesReleaseNoIdentity: images-release.sh publish makes no tag and no release without a release identity.
func TestImagesReleaseNoIdentity(t *testing.T) {
	r := newReleaseRepo(t)
	r.fullRelease(t)
	r.commit(t, me, me, "first")
	out, err := r.publishImages(t)
	if err == nil || !strings.Contains(out, "so the release has no identity. When origin has release tags, run: git fetch --tags origin. Else set KNOLL_RELEASE_EMAIL") {
		t.Fatalf("publish: %v, want the message about the identity:\n%s", err, out)
	}
	if tags := r.gitOut(t, r.root, "tag"); tags != "" || len(r.ghChanges()) > 0 {
		t.Fatalf("publish made the tag %q or changed GitHub: %v", tags, r.ghChanges())
	}
}

// TestImagesReleaseOnReleaseTag: a publish by hand on the commit of the last release tag uses the tagger of this tag.
func TestImagesReleaseOnReleaseTag(t *testing.T) {
	r := newReleaseRepo(t)
	r.fullRelease(t)
	r.commit(t, work, work, "first")
	r.git(t, work, "tag", "-a", "v0.0.1", "-m", "Knoll v0.0.1")
	r.commit(t, me, me, "second")
	r.tag(t, me)
	if out, err := r.publishImages(t); err != nil {
		t.Fatalf("publish: %v\n%s", err, out)
	}
	if got := r.gitOut(t, r.root, "for-each-ref", "--format=%(taggername) %(taggeremail)", "refs/tags/images-abc"); got != me {
		t.Fatalf("the tagger of images-abc is %q, want %q", got, me)
	}
}

// fullRelease prepares a release to its end: the real images-release.sh with images to build, and a tap. It returns
// the folder of the tap repository. Call it before the first commit.
func (r *releaseRepo) fullRelease(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("images-release.sh")
	if err != nil {
		t.Fatal(err)
	}
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go")
	}
	write(t, filepath.Join(r.root, "images", "desktop", "Dockerfile"), "FROM scratch\n")
	for path, body := range map[string]string{
		filepath.Join(r.root, "scripts", "images-release.sh"): string(b),
		filepath.Join(r.root, "scripts", "build-images.sh"): `#!/bin/bash
if [ "$1" = --list ]; then printf 'knoll-image-a.tar.zst\nknoll-images-abc.json\n'; exit; fi
echo image >"$DIST/knoll-image-a.tar.zst"
echo '{"file": "knoll-image-a.tar.zst", "size": 6, "image_size": 6}' >"$DIST/knoll-images-abc.json"
`,
		filepath.Join(r.root, "packaging", "homebrew", "generate.sh"): `#!/bin/bash
while [ $# -gt 1 ]; do [ "$1" != --out ] || out="$2"; shift; done
echo "$1" >"$out/knoll.rb"
`,
		filepath.Join(r.bin, "sleep"): "#!/bin/sh\nexec /bin/sleep 0.1\n",
		// "go run ./internal/update/signtool verify" accepts each signature.
		filepath.Join(r.bin, "go"): "#!/bin/bash\n[ \"$1\" = run ] || exec '" + realGo + "' \"$@\"\n",
	} {
		write(t, path, body)
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tap := filepath.Join(filepath.Dir(r.root), "tap.git")
	r.git(t, "", "init", "-q", "--bare", "-b", "main", tap)
	return tap
}

// gitOut is the trimmed output of git in dir.
func (r *releaseRepo) gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, r.env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// TestReleaseTapMode: the tap is public when the Knoll repository is public, else private.
// KNOLL_TAP_PUBLIC overrides the visibility.
func TestReleaseTapMode(t *testing.T) {
	for _, tc := range []struct {
		visibility string
		env        []string
		want       string
	}{
		{"PUBLIC", nil, "Homebrew tap: public mode (mburakdonmez/knoll is PUBLIC)"},
		{"PRIVATE", nil, "Homebrew tap: private mode (mburakdonmez/knoll is PRIVATE)"},
		{"PUBLIC", []string{"KNOLL_TAP_PUBLIC=0"}, "Homebrew tap: private mode (KNOLL_TAP_PUBLIC=0)"},
		{"PRIVATE", []string{"KNOLL_TAP_PUBLIC=1"}, "Homebrew tap: public mode (KNOLL_TAP_PUBLIC=1)"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			r := newReleaseRepo(t)
			r.firstRelease(t)
			r.published(t, "v0.1.0")
			out, _ := r.release(t, append([]string{"FAKE_GH_VISIBILITY=" + tc.visibility}, tc.env...), "0.1.0")
			if !strings.Contains(out, tc.want) {
				t.Fatalf("no %q:\n%s", tc.want, out)
			}
		})
	}
}

// TestReleasePublishedStopsEarly: the release scripts never change the files of a published release.
// release.sh stops before it builds when dist/<version> does not have the files of the published
// release, and the message names the real immutable releases state. It also stops when it must
// build the images for a published images-<imgver>.
func TestReleasePublishedStopsEarly(t *testing.T) {
	for _, tc := range []struct{ name, immutable, setting, want string }{
		{"immutable release", "true", "true", "v0.1.0 is an immutable release, so GitHub refuses any change to its files"},
		{"older release", "false", "true", "immutable releases are on for mburakdonmez/knoll, but v0.1.0 is not an immutable release"},
		{"setting off", "false", "", "immutable releases are off for mburakdonmez/knoll"},
	} {
		t.Run("app release, "+tc.name, func(t *testing.T) {
			r := newReleaseRepo(t)
			r.firstRelease(t)
			r.published(t, "v0.1.0")
			write(t, filepath.Join(r.ghDir, "v0.1.0.immutable"), tc.immutable+"\n")
			if tc.setting != "" {
				write(t, filepath.Join(r.ghDir, "immutable-releases"), tc.setting+"\n")
			}
			out, code := r.release(t, nil, "0.1.0")
			if code != 1 || !strings.Contains(out, "release v0.1.0 is published, and the release scripts do not change its files: "+tc.want) {
				t.Fatalf("exit %d, want 1 with %q:\n%s", code, tc.want, out)
			}
			if strings.Contains(out, "UI: bun run build") || len(r.ghChanges()) > 0 {
				t.Fatalf("release.sh built or changed GitHub before it stopped:\n%s\n%v", out, r.ghChanges())
			}
		})
	}
	t.Run("images release", func(t *testing.T) {
		r := newReleaseRepo(t)
		r.firstRelease(t)
		r.published(t, "images-abc")
		out, code := r.release(t, []string{"FAKE_IMAGES_STATE=partial"}, "0.1.0")
		if code != 1 || !strings.Contains(out, "the release images-abc is published") {
			t.Fatalf("exit %d, want 1 with the published message:\n%s", code, out)
		}
		if strings.Contains(out, "UI: bun run build") || len(r.ghChanges()) > 0 {
			t.Fatalf("release.sh built or changed GitHub before it stopped:\n%s\n%v", out, r.ghChanges())
		}
	})
}

// TestReleasePublishedRerun: "Re-run failed jobs" after the publish (GHCR failed, issue #8) has the
// files of the release in dist/<version>, but no SHA256SUMS. release.sh takes SHA256SUMS and its
// signature from the release, signs and uploads nothing, and finishes with GHCR.
func TestReleasePublishedRerun(t *testing.T) {
	r := newReleaseRepo(t)
	r.firstRelease(t)
	r.git(t, "", "tag", "v0.1.0")
	r.git(t, "", "push", "-q", "origin", "refs/tags/v0.1.0")
	r.published(t, "v0.1.0")
	dist := filepath.Join(r.root, "dist", "0.1.0")
	files := r.releaseFiles(t, "0.1.0")
	var sums, assets strings.Builder
	for name, b := range files {
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(b), name)
		if !strings.HasPrefix(name, "install.") {
			write(t, filepath.Join(dist, name), string(b))
		}
	}
	files["SHA256SUMS"] = []byte(sums.String())
	files["SHA256SUMS.sig"] = []byte("the signature on the release\n")
	for _, name := range []string{"SHA256SUMS", "SHA256SUMS.sig"} {
		write(t, filepath.Join(r.ghDir, "v0.1.0.files", name), string(files[name]))
	}
	for name, b := range files {
		fmt.Fprintf(&assets, "%s %d sha256:%x\n", name, len(b), sha256.Sum256(b))
	}
	write(t, filepath.Join(r.ghDir, "v0.1.0.assets"), assets.String())
	write(t, filepath.Join(dist, ".checks"), "")

	out, code := r.release(t, []string{"FAKE_GH_EDIT=1"}, "--skip-tap", "0.1.0")
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	for _, c := range r.ghChanges() {
		if !strings.HasPrefix(c, "release edit v0.1.0 ") {
			t.Errorf("gh %s, want only release edit on a published release", c)
		}
	}
	for _, name := range []string{"SHA256SUMS", "SHA256SUMS.sig"} {
		b, err := os.ReadFile(filepath.Join(dist, name))
		if err != nil || !bytes.Equal(b, files[name]) {
			t.Errorf("dist/0.1.0/%s is not the file of the release (%v):\n%s", name, err, b)
		}
	}
	keyLog, _ := os.ReadFile(filepath.Join(r.ghDir, "release-key.log"))
	if !strings.Contains(string(keyLog), "verify ") || !strings.Contains(string(keyLog), "/dist/0.1.0/SHA256SUMS\n") || strings.Contains(string(keyLog), "sign ") {
		t.Errorf("release-key.sh calls %q, want a verify of the SHA256SUMS of the release and no sign", keyLog)
	}
}

// releaseFiles are the files of the release version, without SHA256SUMS and its signature. It also puts a fake "file"
// on the PATH that accepts each binary.
func (r *releaseRepo) releaseFiles(t *testing.T, version string) map[string][]byte {
	t.Helper()
	write(t, filepath.Join(r.bin, "file"), "#!/bin/sh\necho 'Mach-O ELF PE32+ x86-64 arm64'\n")
	if err := os.Chmod(filepath.Join(r.bin, "file"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, osArch := range []string{"darwin_amd64", "darwin_arm64", "linux_amd64", "linux_arm64", "windows_amd64", "windows_arm64"} {
		if strings.HasPrefix(osArch, "windows") {
			files["knoll_"+version+"_"+osArch+".zip"] = cliArchive(t, version, true)
		} else {
			files["knoll_"+version+"_"+osArch+".tar.gz"] = cliArchive(t, version, false)
		}
	}
	for _, name := range []string{"Knoll-" + version + "-macos-universal.dmg", "Knoll-" + version + "-macos-universal.zip",
		"Knoll-" + version + "-windows-amd64-setup.exe", "Knoll-" + version + "-windows-amd64.zip",
		"knoll_" + version + "_amd64.deb", "Knoll-" + version + "-linux-x86_64.AppImage"} {
		files[name] = []byte(name + " content\n")
	}
	for _, name := range []string{"install.sh", "install.ps1"} {
		b, err := os.ReadFile(filepath.Join(r.root, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = b
	}
	return files
}

// cliArchive is a CLI archive: a knoll script that prints version, LICENSE, NOTICE and README.md.
func cliArchive(t *testing.T, version string, isZip bool) []byte {
	t.Helper()
	entries := []struct {
		name, body string
		mode       int64
	}{
		{"knoll", "#!/bin/sh\necho 'knoll version v" + version + "'\n", 0o755},
		{"LICENSE", "license\n", 0o644}, {"NOTICE", "notice\n", 0o644}, {"README.md", "readme\n", 0o644},
	}
	var buf bytes.Buffer
	if isZip {
		zw := zip.NewWriter(&buf)
		for _, e := range entries {
			name := e.name
			if name == "knoll" {
				name = "knoll.exe"
			}
			w, err := zw.Create("knoll/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: "knoll/" + e.name, Mode: e.mode, Size: int64(len(e.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestReleasePreflight: --preflight (the job prepare of the release workflow) prints the decisions
// and builds nothing. It stops for a published release, which a new build cannot change, and a
// release that publishes refuses the throwaway keys of KNOLL_RELEASE_KEY_PUB.
func TestReleasePreflight(t *testing.T) {
	r := newReleaseRepo(t)
	r.firstRelease(t)
	out, code := r.release(t, []string{"FAKE_IMAGES_STATE=missing"}, "--preflight", "0.1.0")
	if code != 0 || !strings.Contains(out, "version=0.1.0\nimgver=abc\nimages=build\nrelease=none\n") {
		t.Fatalf("exit %d, want 0 with the decisions:\n%s", code, out)
	}
	if strings.Contains(out, "UI: bun run build") || len(r.ghChanges()) > 0 {
		t.Fatalf("--preflight built or changed GitHub:\n%s\n%v", out, r.ghChanges())
	}
	out, code = r.release(t, []string{"KNOLL_RELEASE_KEY_PUB=" + filepath.Join(r.root, "test.pub")}, "0.1.0")
	if code != 1 || !strings.Contains(out, "KNOLL_RELEASE_KEY_PUB is set") || len(r.ghChanges()) > 0 {
		t.Fatalf("exit %d, want 1 before any change with the KNOLL_RELEASE_KEY_PUB message:\n%s\n%v", code, out, r.ghChanges())
	}
	r.published(t, "v0.1.0")
	out, code = r.release(t, nil, "--preflight", "0.1.0")
	if code != 1 || !strings.Contains(out, "release v0.1.0 is published") {
		t.Fatalf("exit %d, want 1 for a published release:\n%s", code, out)
	}
}

// TestReleaseLatest: x.y.z is a full release and the latest release, also for 0.x, so that
// releases/latest/download/install.sh works. x.y.z-suffix is a pre-release and never the latest.
func TestReleaseLatest(t *testing.T) {
	for _, tc := range []struct{ version, want string }{
		{"0.1.0", "--prerelease=false --latest=true"},
		{"1.0.0", "--prerelease=false --latest=true"},
		{"1.0.0-rc.1", "--prerelease=true --latest=false"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			r := newReleaseRepo(t)
			r.firstRelease(t)
			// The fake gh refuses the create: release.sh stops right after it.
			out, _ := r.release(t, nil, tc.version)
			c := r.ghChanges()
			if len(c) != 1 || !strings.HasPrefix(c[0], "release create v"+tc.version+" ") || !strings.Contains(c[0], tc.want) {
				t.Fatalf("gh calls %q, want one release create with %s:\n%s", c, tc.want, out)
			}
			for _, f := range []string{"install.sh", "install.ps1"} {
				if _, err := os.Stat(filepath.Join(r.root, "dist", tc.version, f)); err != nil {
					t.Errorf("dist/%s has no %s, so SHA256SUMS and the release do not have it: %v", tc.version, f, err)
				}
			}
		})
	}
}

// TestTapLicense: the tap gets the LICENSE of Knoll (Apache-2.0), so GitHub shows its license.
func TestTapLicense(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("generate.sh runs on macOS and Linux")
	}
	dir := t.TempDir()
	var sums strings.Builder
	for _, f := range []string{"knoll_9.9.9_darwin_arm64.tar.gz", "knoll_9.9.9_darwin_amd64.tar.gz",
		"knoll_9.9.9_linux_arm64.tar.gz", "knoll_9.9.9_linux_amd64.tar.gz", "Knoll-9.9.9-macos-universal.dmg"} {
		sums.WriteString(strings.Repeat("a", 64) + "  " + f + "\n")
	}
	write(t, filepath.Join(dir, "SHA256SUMS"), sums.String())
	tap := filepath.Join(dir, "tap")
	cmd := exec.Command("bash", "../packaging/homebrew/generate.sh", "--public", "--sums", filepath.Join(dir, "SHA256SUMS"), "--out", tap, "9.9.9")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate.sh: %v\n%s", err, out)
	}
	want, err := os.ReadFile("../LICENSE")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(tap, "LICENSE"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("tap LICENSE: %v, same as ../LICENSE: %v", err, bytes.Equal(got, want))
	}
}

// TestTapModes: the public formula passes brew audit --strict (literal release URLs, no version line,
// which audit calls redundant), and the private one keeps its version, because API asset URLs have none.
func TestTapModes(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("generate.sh runs on macOS and Linux")
	}
	dir := t.TempDir()
	assets := []string{"knoll_9.9.9_darwin_arm64.tar.gz", "knoll_9.9.9_darwin_amd64.tar.gz",
		"knoll_9.9.9_linux_arm64.tar.gz", "knoll_9.9.9_linux_amd64.tar.gz", "Knoll-9.9.9-macos-universal.dmg"}
	var sums, ids strings.Builder
	for i, f := range assets {
		sums.WriteString(strings.Repeat("a", 64) + "  " + f + "\n")
		fmt.Fprintf(&ids, "%s %d\n", f, 100+i)
	}
	write(t, filepath.Join(dir, "SHA256SUMS"), sums.String())
	bin := filepath.Join(dir, "bin")
	write(t, filepath.Join(bin, "gh"), "#!/bin/sh\nprintf '%s' '"+ids.String()+"'\n")
	if err := os.Chmod(filepath.Join(bin, "gh"), 0o755); err != nil {
		t.Fatal(err)
	}
	gen := func(t *testing.T, flags ...string) (formula, cask string) {
		t.Helper()
		tap := filepath.Join(t.TempDir(), "tap")
		args := append([]string{"../packaging/homebrew/generate.sh"}, flags...)
		cmd := exec.Command("bash", append(args, "--sums", filepath.Join(dir, "SHA256SUMS"), "--out", tap, "9.9.9")...)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generate.sh %v: %v\n%s", flags, err, out)
		}
		f, _ := os.ReadFile(filepath.Join(tap, "Formula", "knoll.rb"))
		c, _ := os.ReadFile(filepath.Join(tap, "Casks", "knoll.rb"))
		return string(f), string(c)
	}
	check := func(t *testing.T, what, text string, want bool, part string) {
		t.Helper()
		if strings.Contains(text, part) != want {
			t.Errorf("%s has %q: %v, want %v\n%s", what, part, !want, want, text)
		}
	}

	formula, cask := gen(t, "--public")
	check(t, "public formula", formula, false, "  version ")
	check(t, "public formula", formula, true, `url "https://github.com/mburakdonmez/knoll/releases/download/v9.9.9/knoll_9.9.9_darwin_arm64.tar.gz"`)
	check(t, "public formula", formula, false, "download/v#{version}")
	check(t, "public formula", formula, true, `"knoll version v#{version}"`)
	check(t, "public cask", cask, true, `version "9.9.9"`)
	check(t, "public cask", cask, true, `download/v#{version}/Knoll-#{version}-macos-universal.dmg"`)
	check(t, "public cask", cask, true, "strategy :github_latest")

	formula, cask = gen(t)
	check(t, "private formula", formula, true, "\n  version \"9.9.9\"\n  license ")
	check(t, "private formula", formula, true, "releases/assets/100\",\n          using: GitHubPrivateReleaseDownloadStrategy")
	check(t, "private formula", formula, true, `require_relative "../lib/github_private_release_download_strategy"`)
	check(t, "private cask", cask, true, "releases/assets/104")
	check(t, "private cask", cask, false, "livecheck")
}

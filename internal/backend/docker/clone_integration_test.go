//go:build integration

// Real-engine tests of the clone ops. Env: KNOLL_TEST_DOCKER_HOST_A and
// KNOLL_TEST_DOCKER_HOST_B (an unset one is skipped), KNOLL_TEST_CLONE_IMAGE
// (default ubuntu:24.04: it has /etc/legal and /home/ubuntu/.bashrc).
package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
)

type cloneEngine struct {
	name     string
	be       *Backend
	arch     string
	runtimes []string // runc, and runsc when the engine offers it
}

func cloneImage() string {
	if v := os.Getenv("KNOLL_TEST_CLONE_IMAGE"); v != "" {
		return v
	}
	return "ubuntu:24.04"
}

func cloneEngines(t *testing.T) []cloneEngine {
	t.Helper()
	var out []cloneEngine
	for _, k := range []string{"KNOLL_TEST_DOCKER_HOST_A", "KNOLL_TEST_DOCKER_HOST_B"} {
		host := os.Getenv(k)
		if host == "" {
			continue
		}
		be, err := New(host)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { be.Close() })
		ctx := context.Background()
		info, err := be.Info(ctx)
		if err != nil {
			t.Fatalf("%s=%s: %v", k, host, err)
		}
		e := cloneEngine{name: strings.TrimPrefix(k, "KNOLL_TEST_DOCKER_HOST_"), be: be, arch: info.Arch, runtimes: []string{"runc"}}
		if info.HasRuntime("runsc") {
			e.runtimes = append(e.runtimes, "runsc")
		}
		if ok, _ := be.ImageExists(ctx, cloneImage()); !ok {
			if err := be.PullImage(ctx, cloneImage(), nil); err != nil {
				t.Fatal(err)
			}
		}
		out = append(out, e)
	}
	if len(out) == 0 {
		t.Skip("KNOLL_TEST_DOCKER_HOST_A and _B are not set")
	}
	return out
}

// eachRuntime runs fn for every engine and runtime.
func eachRuntime(t *testing.T, fn func(t *testing.T, e cloneEngine, runtime string)) {
	for _, e := range cloneEngines(t) {
		for _, rt := range e.runtimes {
			t.Run(e.name+"/"+rt, func(t *testing.T) { fn(t, e, rt) })
		}
	}
}

// cloneRig creates throwaway containers, images and volumes on one engine
// and removes them when the test ends.
type cloneRig struct {
	t     *testing.T
	be    *Backend
	label string
}

func newCloneRig(t *testing.T, be *Backend) *cloneRig {
	r := &cloneRig{t: t, be: be, label: strings.ToLower(rand.Text()[:10])}
	t.Cleanup(func() {
		ctx := context.Background()
		cs, _ := be.List(ctx, r.labels())
		for _, c := range cs {
			be.Remove(ctx, c.ID)
		}
		imgs, _ := be.ListImages(ctx, "knoll-clone/it-"+r.label)
		for _, img := range imgs {
			for _, tag := range img.Tags {
				be.RemoveImage(ctx, tag)
			}
		}
		be.RemoveVolumes(ctx, r.labels())
	})
	return r
}

func (r *cloneRig) labels() map[string]string { return map[string]string{"knoll.clonetest": r.label} }

func (r *cloneRig) ref() string {
	return "knoll-clone/it-" + r.label + ":" + strings.ToLower(rand.Text()[:12])
}

func (r *cloneRig) volume(name string) string { return "knoll-clonetest-" + r.label + "-" + name }

func (r *cloneRig) create(image, runtime string, vols ...backend.Volume) string {
	r.t.Helper()
	id, err := r.be.Create(context.Background(), backend.Spec{
		Name: "knoll-clonetest-" + r.label + "-" + strings.ToLower(rand.Text()[:6]), Image: image,
		Cmd: []string{"sleep", "infinity"}, Init: true, Runtime: runtime, Helper: true,
		Labels: r.labels(), Env: map[string]string{"KNOLL_VNC_PASSWORD": "secret"}, Volumes: vols,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *cloneRig) start(id string) {
	r.t.Helper()
	if err := r.be.Start(context.Background(), id); err != nil {
		r.t.Fatal(err)
	}
}

func (r *cloneRig) stop(id string) {
	r.t.Helper()
	if err := r.be.Stop(context.Background(), id, 10*time.Second); err != nil {
		r.t.Fatal(err)
	}
}

// sh runs script as root in a running container and returns its output.
func (r *cloneRig) sh(id, script string) string {
	r.t.Helper()
	var out, errb bytes.Buffer
	res, err := r.be.Exec(context.Background(), id, backend.ExecOptions{Cmd: []string{"sh", "-c", script}, User: "0", Stdout: &out, Stderr: &errb, Timeout: time.Minute})
	if err != nil {
		r.t.Fatal(err)
	}
	if res.ExitCode != 0 {
		r.t.Fatalf("%q: exit %d: %s%s", script, res.ExitCode, out.String(), errb.String())
	}
	return strings.TrimSpace(out.String())
}

// fileOf reads one regular file of a container (running or not) with CopyFrom.
func (r *cloneRig) fileOf(id, path string) (string, error) {
	rc, err := r.be.CopyFrom(context.Background(), id, path)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	if _, err := tr.Next(); err != nil {
		return "", err
	}
	b, err := io.ReadAll(tr)
	return string(b), err
}

func TestCloneCommitCapturesDeletes(t *testing.T) {
	eachRuntime(t, func(t *testing.T, e cloneEngine, rt string) {
		ctx := context.Background()
		r := newCloneRig(t, e.be)
		src := r.create(cloneImage(), rt)
		r.start(src)
		r.sh(src, "test -e /etc/legal && rm /etc/legal && mkdir -p /opt/m && echo r > /opt/m/m-root")
		r.stop(src)

		ref := r.ref()
		began := time.Now()
		changes := []string{"ENV KNOLL_VNC_PASSWORD=", "LABEL knoll.link=", "LABEL knoll.clone=" + r.label}
		if _, err := e.be.Commit(ctx, src, ref, changes, false); err != nil {
			t.Fatalf("commit of a stopped %s container: %v", rt, err)
		}
		t.Logf("commit of a stopped container: %s", time.Since(began).Round(time.Millisecond))
		img, err := e.be.InspectImage(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		if img.Arch != e.arch || img.Size <= 0 {
			t.Fatalf("image %+v, engine arch %s", img, e.arch)
		}
		raw, err := e.be.cli.ImageInspect(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		cfg := raw.Config
		if link, ok := cfg.Labels["knoll.link"]; !ok || link != "" || cfg.Labels["knoll.clone"] != r.label {
			t.Fatalf("labels %v", cfg.Labels)
		}
		if !slices.Contains(cfg.Env, "KNOLL_VNC_PASSWORD=") {
			t.Fatalf("env %v", cfg.Env)
		}

		clone := r.create(ref, rt)
		r.start(clone)
		if got := r.sh(clone, "cat /opt/m/m-root; test ! -e /etc/legal && echo no-legal"); got != "r\nno-legal" {
			t.Fatalf("clone sees %q", got)
		}
	})
}

func TestCloneCommitPausesRunning(t *testing.T) {
	eachRuntime(t, func(t *testing.T, e cloneEngine, rt string) {
		ctx := context.Background()
		r := newCloneRig(t, e.be)
		src := r.create(cloneImage(), rt)
		r.start(src)
		r.sh(src, "mkdir -p /opt/m && echo live > /opt/m/m-root")
		ref := r.ref()
		began := time.Now()
		if _, err := e.be.Commit(ctx, src, ref, nil, true); err != nil {
			t.Fatalf("commit with pause of a running %s container: %v", rt, err)
		}
		t.Logf("commit with pause: %s", time.Since(began).Round(time.Millisecond))
		c, err := e.be.Inspect(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		if !c.Running || c.Status != "running" {
			t.Fatalf("source after the commit: %s", c.Status)
		}
		r.sh(src, "true") // still answers after the unpause
		got, err := r.fileOf(r.create(ref, rt), "/opt/m/m-root")
		if err != nil || got != "live\n" {
			t.Fatalf("m-root in the commit: %q, %v", got, err)
		}
	})
}

// TestCloneCopyHomeIntoCreated copies a home volume into the NoCopy volume
// of a created container, from a running source (live) and a stopped one.
func TestCloneCopyHomeIntoCreated(t *testing.T) {
	eachRuntime(t, func(t *testing.T, e cloneEngine, rt string) {
		ctx := context.Background()
		r := newCloneRig(t, e.be)
		const home = "/home/ubuntu"
		src := r.create(cloneImage(), rt, backend.Volume{Name: r.volume("src"), Target: home})
		r.start(src)
		r.sh(src, "set -e; cd "+home+"; test -f .bashrc; rm .bashrc; echo h > m-home; chown 4242:4242 m-home; ln m-home m-link;"+
			" mkdir d; chmod 0700 d; chown 4243:4244 d; ln -s m-home m-sym")

		copyHome := func(name string) string {
			dst := r.create(cloneImage(), rt, backend.Volume{Name: r.volume(name), Target: home, NoCopy: true})
			rc, err := e.be.CopyFrom(ctx, src, home)
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			n := &countReader{r: rc}
			began := time.Now()
			if err := e.be.CopyTo(ctx, dst, "/home", n); err != nil {
				t.Fatalf("copy into the created container: %v", err)
			}
			t.Logf("%s home copy: %d tar bytes in %s", name, n.n, time.Since(began).Round(time.Millisecond))
			return dst
		}
		live := copyHome("live")
		r.stop(src)
		stopped := copyHome("stopped")

		for _, dst := range []string{live, stopped} {
			r.start(dst)
			got := r.sh(dst, "cd "+home+"; stat -c '%u:%g %h' m-home; stat -c '%u:%g %a' d; readlink m-sym; stat -c '%u:%g' .;"+
				" test ! -e .bashrc && echo no-bashrc")
			want := "4242:4242 2\n4243:4244 700\nm-home\n1000:1000\nno-bashrc"
			if got != want {
				t.Fatalf("clone home:\n%s\nwant:\n%s", got, want)
			}
		}
	})
}

func TestCloneSaveLoadAcrossEngines(t *testing.T) {
	engines := cloneEngines(t)
	if len(engines) < 2 {
		t.Skip("needs KNOLL_TEST_DOCKER_HOST_A and _B")
	}
	for i, from := range engines {
		to := engines[1-i]
		t.Run(from.name+"-to-"+to.name, func(t *testing.T) {
			ctx := context.Background()
			rf, rt := newCloneRig(t, from.be), newCloneRig(t, to.be)
			src := rf.create(cloneImage(), "runc")
			rf.start(src)
			rf.sh(src, "rm /etc/legal && mkdir -p /opt/m && echo r > /opt/m/m-root")
			rf.stop(src)
			ref := "knoll-clone/it-" + rt.label + ":" + strings.ToLower(rand.Text()[:12]) // rt's cleanup removes it on the target
			if _, err := from.be.Commit(ctx, src, ref, nil, false); err != nil {
				t.Fatal(err)
			}
			defer from.be.RemoveImage(ctx, ref)
			img, err := from.be.InspectImage(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}

			began := time.Now()
			rc, err := from.be.SaveImage(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			n := &countReader{r: rc}
			err = to.be.LoadImage(ctx, n, nil)
			rc.Close()
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			t.Logf("save→load: image %d bytes, archive %d bytes, %s", img.Size, n.n, time.Since(began).Round(time.Millisecond))
			got, err := to.be.InspectImage(ctx, ref)
			if err != nil || got.Arch != img.Arch {
				t.Fatalf("on the target: %+v, %v", got, err)
			}
			clone := rt.create(ref, "runc")
			if s, err := rt.fileOf(clone, "/opt/m/m-root"); err != nil || s != "r\n" {
				t.Fatalf("m-root: %q, %v", s, err)
			}
			if _, err := rt.fileOf(clone, "/etc/legal"); !errors.Is(err, backend.ErrNotFound) {
				t.Fatalf("/etc/legal on the clone: %v", err)
			}
		})
	}
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

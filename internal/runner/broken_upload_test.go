package runner_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/nodeapi"
	"github.com/mburakdonmez/knoll/internal/relay"
	"github.com/mburakdonmez/knoll/internal/runner"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// uploadNode is the Node API of a runner behind an HTTP client. arrived gets a value when the first bytes of an upload
// are at the node, and ended when the node answered it.
type uploadNode struct {
	c              *apiclient.Client
	node           string
	arrived, ended chan struct{}
}

type arrivingBody struct {
	io.ReadCloser
	arrived chan struct{}
}

func (b *arrivingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 && b.arrived != nil {
		b.arrived <- struct{}{}
		b.arrived = nil
	}
	return n, err
}

func newUploadNode(t *testing.T, api http.Handler, throughRelay bool) *uploadNode {
	t.Helper()
	u := &uploadNode{arrived: make(chan struct{}, 1), ended: make(chan struct{}, 1)}
	node := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			api.ServeHTTP(w, r)
			return
		}
		defer func() { u.ended <- struct{}{} }()
		r.Body = &arrivingBody{r.Body, u.arrived}
		api.ServeHTTP(w, r)
	})
	if throughRelay {
		u.c, u.node = linkToRelay(t, node), "n1"
		return u
	}
	srv := httptest.NewServer(http.StripPrefix("/api/v1/nodes/n1", node))
	t.Cleanup(srv.Close)
	u.c, u.node = apiclient.New(srv.URL, ""), "n1"
	return u
}

// linkToRelay links the node n1 with a real relay through its tunnel, and returns a client of the relay.
func linkToRelay(t *testing.T, node http.Handler) *apiclient.Client {
	t.Helper()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	rl, err := relay.New(relay.Config{Home: t.TempDir(), Logger: quiet, SecretsStore: "file:plain",
		ClockSource: func(context.Context) (string, time.Time, error) {
			return "", time.Time{}, errors.New("no clock source")
		}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rl.Handler())
	t.Cleanup(func() { rl.Close(); srv.Close() })
	ctx := t.Context()
	api, err := tunnel.NewAPI(srv.URL, "", false)
	if err != nil {
		t.Fatal(err)
	}
	s, err := api.Signup(ctx, model.Credentials{Email: "ann@example.com", Password: "password123", SetupCode: rl.SetupCode()})
	if err != nil {
		t.Fatal(err)
	}
	c := apiclient.New(srv.URL, s.Token)
	me, err := c.Me(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if api, err = tunnel.NewAPI(srv.URL, s.Token, false); err != nil {
		t.Fatal(err)
	}
	reg, err := api.Register(ctx, model.RegisterNodeRequest{NodeID: "n1", Name: "box", TeamID: me.Team.ID})
	if err != nil {
		t.Fatal(err)
	}
	tc, err := tunnel.New(tunnel.Config{RelayURL: srv.URL, NodeToken: reg.NodeToken, Handler: node, Logger: quiet, MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	run, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); tc.Run(run) }()
	t.Cleanup(func() { stop(); <-done })
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := c.NodeInfo(ctx, "n1"); err == nil {
			return c
		} else if time.Now().After(end) {
			t.Fatal("the node is not online: ", err)
		}
	}
}

// brokenInput gives a part, waits until the node has bytes of it, and then ends with an error, as the input of a command
// does at Ctrl-C.
func (u *uploadNode) brokenInput(part []byte, atNode func()) io.Reader {
	return io.MultiReader(bytes.NewReader(part), readerFunc(func([]byte) (int, error) {
		<-u.arrived
		atNode()
		return 0, errors.New("canceled")
	}))
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// answered waits until the node answered the upload.
func (u *uploadNode) answered(t *testing.T) {
	t.Helper()
	select {
	case <-u.ended:
	case <-time.After(20 * time.Second):
		t.Fatal("the node still works on the upload")
	}
	select {
	case <-u.arrived:
	default:
	}
}

// tree is the mode and the content of each file below root.
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := strings.TrimPrefix(p, root)
		st, err := d.Info()
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		out[name] = st.Mode().String() + " " + string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func eachWay(t *testing.T, f func(t *testing.T, throughRelay bool)) {
	t.Run("direct", func(t *testing.T) { f(t, false) })
	t.Run("through a relay", func(t *testing.T) { f(t, true) })
}

// An upload that breaks off leaves the files of the den as they were: no new file, no part of one, and no change of an old
// file. A complete upload then works.
func TestBrokenUploadChangesNoFile(t *testing.T) {
	eachWay(t, func(t *testing.T, throughRelay bool) {
		r, id, root := runner.NewFilesRunner(t)
		u := newUploadNode(t, nodeapi.New(r), throughRelay)
		home := filepath.Join(root, "home/knoll")
		if err := errors.Join(os.MkdirAll(home, 0o755), os.WriteFile(filepath.Join(home, "old.txt"), []byte("old"), 0o644)); err != nil {
			t.Fatal(err)
		}
		before := tree(t, root)
		written := func() { // the den has the part in a file
			for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
				files, _ := filepath.Glob(filepath.Join(home, "*"))
				hidden, _ := filepath.Glob(filepath.Join(home, ".*"))
				for _, f := range append(files, hidden...) {
					if b, _ := os.ReadFile(f); string(b) == "half" {
						return
					}
				}
			}
			t.Error("no file of the den has the part")
		}
		for _, name := range []string{"new.txt", "old.txt"} {
			if err := u.c.WriteFile(t.Context(), u.node, id, "/home/knoll/"+name, u.brokenInput([]byte("half"), written), -1, false); err == nil {
				t.Errorf("%s: the broken upload gave no error", name)
			}
			u.answered(t)
			if after := tree(t, root); !reflect.DeepEqual(after, before) {
				t.Errorf("%s: the files are %q, want %q", name, after, before)
			}
		}
		for _, name := range []string{"new.txt", "old.txt"} {
			if err := u.c.WriteFile(t.Context(), u.node, id, "/home/knoll/"+name, strings.NewReader("new "+name), -1, false); err != nil {
				t.Fatal(name, err)
			}
			u.answered(t)
		}
		want := map[string]string{"/home/knoll/new.txt": "-rw-r--r-- new new.txt", "/home/knoll/old.txt": "-rw-r--r-- new old.txt"}
		if after := tree(t, root); !reflect.DeepEqual(after, want) {
			t.Errorf("after the complete uploads, the files are %q, want %q", after, want)
		}
	})
}

// An import that breaks off leaves no den, no image and no file. A complete import then works.
func TestBrokenImportLeavesNoDen(t *testing.T) {
	eachWay(t, func(t *testing.T, throughRelay bool) {
		r, archive, nothingNew := runner.NewArchiveRunner(t)
		u := newUploadNode(t, nodeapi.New(r), throughRelay)
		for _, n := range []int{10, len(archive) / 2, len(archive) - 1, len(archive)} {
			if _, err := u.c.ImportDen(t.Context(), u.node, u.brokenInput(archive[:n], func() {}), 0, model.ImportDenRequest{}); err == nil {
				t.Errorf("%d of %d bytes: the broken import gave no error", n, len(archive))
			}
			u.answered(t)
			nothingNew()
		}
		b, err := u.c.ImportDen(t.Context(), u.node, bytes.NewReader(archive), 0, model.ImportDenRequest{})
		if err != nil || b.Name != "dev-copy" {
			t.Fatalf("a complete import: %+v %v", b, err)
		}
	})
}

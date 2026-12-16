package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// hubFiles serves the files of a fake release like the hub does; change edits a file first.
type hubFiles struct {
	mu     sync.Mutex
	asked  []string
	rel    *fakeRelease
	repo   *fakeRepo
	change func(name string, b []byte) []byte
}

func (h *hubFiles) open(_ context.Context, name string) (io.ReadCloser, int64, error) {
	h.mu.Lock()
	h.asked = append(h.asked, name)
	h.mu.Unlock()
	b, ok := h.repo.file(h.rel, name)
	if !ok {
		return nil, 0, fmt.Errorf("no %s", name)
	}
	if h.change != nil {
		b = h.change(name, b)
	}
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}

func (h *hubFiles) names() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.asked)
}

// hubSetup is a node without a token for a private repository.
func hubSetup(t *testing.T) (*cliSetup, *Manager, *jobs.Queue, *hubFiles) {
	s := newCLISetup(t)
	s.repo.token = "ghp_private"
	q := jobs.New("n1")
	t.Cleanup(q.Close)
	cfg := s.config()
	cfg.FirstCheck, cfg.Jobs = time.Hour, q
	m := New(cfg)
	t.Cleanup(m.Close)
	return s, m, q, &hubFiles{repo: s.repo, rel: s.repo.find("v0.2.91")}
}

var v0291 = Version{Minor: 2, Patch: 91}

// A node that cannot read the private repository upgrades with the files of
// the hub, and checks them with its own key.
func TestUpgradeFromHubFiles(t *testing.T) {
	s, m, q, hub := hubSetup(t)
	res, err := m.Upgrade(context.Background(), Request{By: ByNode, Version: v0291, Files: hub.open})
	asset := s.plan.Asset(v0291)
	if err != nil || res.Job == nil || !slices.Equal(res.HubFiles, []string{"SHA256SUMS", "SHA256SUMS.sig", asset}) || res.Status.Latest != "0.2.91" {
		t.Fatalf("upgrade from the hub: %+v, %v", res, err)
	}
	waitFor(t, "the install", func() bool {
		j, _ := q.Get(res.Job.ID)
		return j.State == model.JobDone
	})
	if v := s.installedVersion(t); v != "knoll version v0.2.91" {
		t.Fatalf("installed %s", v)
	}
	if got := hub.names(); !slices.Equal(got, res.HubFiles) {
		t.Fatalf("the job read %v", got)
	}
	if st := m.Status(); st.Error != "" || st.AuthRequired {
		t.Fatalf("status after the upgrade %+v", st)
	}
}

// A node that reads the releases itself ignores the hub's offer.
func TestUpgradeFromHubFilesNotNeeded(t *testing.T) {
	s, m, q, hub := hubSetup(t)
	s.repo.token = ""
	res, err := m.Upgrade(context.Background(), Request{By: ByNode, Version: v0291, Files: hub.open})
	if err != nil || res.Job == nil || len(res.HubFiles) != 0 {
		t.Fatalf("upgrade: %+v, %v", res, err)
	}
	waitFor(t, "the install", func() bool {
		j, _ := q.Get(res.Job.ID)
		return j.State == model.JobDone
	})
	if got := hub.names(); len(got) != 0 {
		t.Fatalf("the job read %v from the hub", got)
	}
	// Not newer than this version: no offer either.
	_, m2, _, hub2 := hubSetup(t)
	if res, _ := m2.Upgrade(context.Background(), Request{By: ByNode, Version: Version{Minor: 2, Patch: 90}, Files: hub2.open}); len(res.HubFiles) != 0 || len(hub2.names()) != 0 {
		t.Fatalf("offer of the current version: %+v", res)
	}
}

// Trust never depends on the hub: a changed file or a foreign signature fails the job.
func TestUpgradeFromHubFilesVerifies(t *testing.T) {
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	for name, change := range map[string]func(string, []byte) []byte{
		"checksum": func(n string, b []byte) []byte {
			if strings.HasPrefix(n, "knoll_") {
				return append(slices.Clone(b), 'x')
			}
			return b
		},
		"signature": func(n string, b []byte) []byte {
			if n == "SHA256SUMS.sig" {
				return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(other, []byte("x"))))
			}
			return b
		},
	} {
		s, m, q, hub := hubSetup(t)
		hub.change = change
		res, err := m.Upgrade(context.Background(), Request{By: ByNode, Version: v0291, Files: hub.open})
		if err != nil || res.Job == nil {
			t.Fatalf("%s: %+v, %v", name, res, err)
		}
		waitFor(t, name+" failure", func() bool {
			j, _ := q.Get(res.Job.ID)
			return j.State == model.JobFailed
		})
		if j, _ := q.Get(res.Job.ID); !strings.Contains(j.Error, name) {
			t.Errorf("%s: job error %q", name, j.Error)
		}
		if v := s.installedVersion(t); v != "knoll version v0.2.90" {
			t.Errorf("%s: installed %s", name, v)
		}
	}
}

// A release of the hub that the job cannot read again names the hub, not GitHub.
func TestFilesReleaseWithoutFiles(t *testing.T) {
	src := &Source{}
	_, err := src.SignedSums(context.Background(), FilesRelease(v0291))
	if err == nil || !strings.Contains(err.Error(), "from the hub") {
		t.Fatalf("SignedSums without Files: %v", err)
	}
}

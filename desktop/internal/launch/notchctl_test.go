package launch

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

type fakeSurface struct {
	mu      sync.Mutex
	created string
	visible bool
	frames  []NotchFrame
	evals   []string
	key     []bool
}

func (s *fakeSurface) Screen() (Screen, bool) { return macBookPro14, true }
func (s *fakeSurface) Create(u string)        { s.mu.Lock(); s.created = u; s.mu.Unlock() }
func (s *fakeSurface) Apply(f NotchFrame, _, _ bool) {
	s.mu.Lock()
	s.visible, s.frames = true, append(s.frames, f)
	s.mu.Unlock()
}
func (s *fakeSurface) Hide()          { s.mu.Lock(); s.visible = false; s.mu.Unlock() }
func (s *fakeSurface) OnScreen() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.visible }
func (s *fakeSurface) Eval(js string) { s.mu.Lock(); s.evals = append(s.evals, js); s.mu.Unlock() }
func (s *fakeSurface) SetKey(on bool) { s.mu.Lock(); s.key = append(s.key, on); s.mu.Unlock() }

func (s *fakeSurface) last() (NotchFrame, NotchState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastLocked()
}

func (s *fakeSurface) lastLocked() (NotchFrame, NotchState) {
	var st NotchState
	js := s.evals[len(s.evals)-1]
	_ = json.Unmarshal([]byte(strings.TrimSuffix(strings.TrimPrefix(js, "window.knollNotch&&window.knollNotch.set("), ")")), &st)
	return s.frames[len(s.frames)-1], st
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func sevenDens() []NodeDen {
	t0 := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	var bs []NodeDen
	for i := range 7 {
		kind := model.KindShell
		if i < 3 {
			kind = model.KindDesktop
		}
		at := t0.Add(time.Duration(i) * time.Minute)
		bs = append(bs, NodeDen{Den: model.Den{ID: string(rune('a' + i)), Name: string(rune('a' + i)), Kind: kind, State: model.StateRunning, LastActiveAt: &at}})
	}
	return bs
}

func TestNotchControllerShowsAndHidesWithoutPointerEvents(t *testing.T) {
	s := &fakeSurface{}
	c := NewNotchController(s, func(context.Context) ([]NodeDen, NotchJobs, error) { return nil, NotchJobs{}, nil }, func(string) {}, "http://h/notch.html#token=t", slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.Update(NotchConfig{Enabled: true, MaxItems: 5, Previews: true}, 3)
	if !s.OnScreen() || s.created != "http://h/notch.html#token=t" {
		t.Fatalf("not shown by Update: visible %v created %q", s.OnScreen(), s.created)
	}
	if f, _ := s.last(); f.Panel.H != 32 || f.CountText != "3" {
		t.Fatalf("collapsed frame %+v", f)
	}
	c.Update(NotchConfig{Enabled: false}, 3)
	if s.OnScreen() {
		t.Fatal("not hidden by Update")
	}
	c.Update(NotchConfig{Enabled: true, MaxItems: 5}, 4)
	if !s.OnScreen() {
		t.Fatal("not shown again by Update")
	}
}

func TestNotchControllerHoverListAndMessages(t *testing.T) {
	s := &fakeSurface{}
	var fetches atomic.Int32
	opened := make(chan string, 4)
	c := NewNotchController(s, func(context.Context) ([]NodeDen, NotchJobs, error) {
		fetches.Add(1)
		return sevenDens(), NotchJobs{Running: 1}, nil
	}, func(p string) { opened <- p }, "u", slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.hover.EnterDelay, c.hover.LeaveDelay = 5*time.Millisecond, 20*time.Millisecond
	c.Update(NotchConfig{Enabled: true, MaxItems: 5, Previews: true}, 7)
	time.Sleep(20 * time.Millisecond)
	if fetches.Load() != 0 {
		t.Fatal("the list loads while collapsed")
	}

	c.Mouse(true)
	// The controller applies the frame before it sends the state to the page:
	// wait for both, or a busy machine reads the new frame with the old state.
	waitFor(t, "the expanded list", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.frames) == 0 || len(s.evals) == 0 {
			return false
		}
		f, st := s.lastLocked()
		return f.Panel.H > 32+100 && st.Expanded
	})
	f, st := s.last()
	if !st.Expanded || len(st.Items) != 5 || st.More != 2 || st.Running != 7 || st.Jobs != (NotchJobs{Running: 1}) || st.Items[0].Name != "g" {
		t.Fatalf("expanded state %+v", st)
	}
	if f.Panel.H != 32+st.Height || f.Panel.W != NotchWidth {
		t.Fatalf("expanded frame %+v for list height %v", f.Panel, st.Height)
	}

	// Delete confirm: the panel takes the keyboard and stays open longer.
	c.Message([]byte(`{"type":"focus","on":true}`))
	c.Mouse(false)
	time.Sleep(60 * time.Millisecond)
	if _, st := s.last(); !st.Expanded {
		t.Fatal("pinned panel collapsed after the normal leave delay")
	}
	c.Message([]byte(`{"type":"focus","on":false}`))
	waitFor(t, "collapse after unpin", func() bool { _, st := s.last(); return !st.Expanded })
	s.mu.Lock()
	keys := append([]bool(nil), s.key...)
	s.mu.Unlock()
	if len(keys) != 2 || !keys[0] || keys[1] {
		t.Fatalf("SetKey calls %v, want [true false]", keys)
	}
	if f, _ := s.last(); f.Panel.H != 32 {
		t.Fatalf("collapsed frame %+v", f.Panel)
	}
	n := fetches.Load()
	time.Sleep(NotchRefresh + 200*time.Millisecond)
	if fetches.Load() != n {
		t.Fatal("the list reloads while collapsed")
	}

	// Open collapses at once and opens the path in the app window.
	c.Mouse(true)
	waitFor(t, "expanded again", func() bool { _, st := s.last(); return st.Expanded })
	c.Message([]byte(`{"type":"open","path":"/dens"}`))
	if p := <-opened; p != "/dens" {
		t.Fatalf("opened %q", p)
	}
	if _, st := s.last(); st.Expanded {
		t.Fatal("still expanded after open")
	}
	c.Message([]byte(`{"type":"open","path":"https://example.com"}`))
	c.BandClicked()
	if p := <-opened; p != "" {
		t.Fatalf("band click opened %q, want the window as it is", p)
	}
}

func TestNotchURL(t *testing.T) {
	if got := NotchURL("http://127.0.0.1:7777/", "a+b"); got != "http://127.0.0.1:7777/notch.html#token=a%2Bb" {
		t.Errorf("NotchURL = %s", got)
	}
}

func TestHubNotchData(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes":
			json.NewEncoder(w).Encode([]model.NodeSummary{
				{ID: "n1", Ref: "work:n1", Name: "mac", Online: true},
				{ID: "n2", Name: "box", Online: true},
				{ID: "n3", Name: "off", Online: false},
			})
		case "/api/v1/nodes/work:n1/api/v1/dens":
			json.NewEncoder(w).Encode([]model.Den{{ID: "a", Name: "a", State: model.StateRunning}})
		case "/api/v1/nodes/work:n1/api/v1/jobs":
			json.NewEncoder(w).Encode([]model.Job{{ID: "j1", State: model.JobRunning}, {ID: "j2", State: model.JobQueued}, {ID: "j3", State: "succeeded"}})
		case "/api/v1/nodes/n2/api/v1/dens":
			json.NewEncoder(w).Encode([]model.Den{{ID: "b", Name: "b", State: model.StateRunning}})
		case "/api/v1/nodes/n3/api/v1/dens":
			t.Error("listed an offline node")
		default:
			http.Error(w, "down", http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	bs, jobs, err := NewHub(srv.URL, "t").NotchData(context.Background())
	if err != nil || len(bs) != 2 || jobs != (NotchJobs{Running: 1, Queued: 1}) {
		t.Fatalf("NotchData = %d dens, %+v jobs, %v", len(bs), jobs, err)
	}
	for _, b := range bs {
		if (b.ID == "a") != (b.NodeRef == "work:n1" && b.NodeName == "mac") {
			t.Errorf("den %s on %s (%s)", b.ID, b.NodeRef, b.NodeName)
		}
	}
}

// 8 Nov: this Mac as the local node and through its team relay ("self") gave
// ui-check twice. A team node through two profiles is the same case.
func TestHubNotchDataOneNodeTwice(t *testing.T) {
	running := func(id string) model.Den { return model.Den{ID: id, Name: id, State: model.StateRunning} }
	views := map[string][]model.Den{
		"mac":         {running("e6"), running("mine")}, // the local list has every den of this node
		"p:t1:mac":    {running("e6")},
		"p:t1:wsl":    {running("vpn"), running("dev")},
		"q:t2:wsl":    {running("vpn"), running("other-team")},
		"p:t1:remote": {running("e6")}, // another node: the same den id is another den
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/nodes" {
			json.NewEncoder(w).Encode([]model.NodeSummary{
				{ID: "mac", Ref: "p:t1:mac", Name: "studio", Online: true, Via: "self"},
				{ID: "mac", Ref: "mac", Name: "studio", Online: true, Local: true, Via: "local"},
				{ID: "wsl", Ref: "p:t1:wsl", Name: "wsl", Online: true, Via: "relay"},
				{ID: "wsl", Ref: "q:t2:wsl", Name: "wsl", Online: true, Via: "relay"},
				{ID: "remote", Ref: "p:t1:remote", Name: "remote", Online: true, Via: "relay"},
			})
			return
		}
		ref, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/nodes/"), "/")
		switch rest {
		case "api/v1/dens":
			json.NewEncoder(w).Encode(views[ref])
		case "api/v1/jobs": // one job on each node, the same id everywhere
			json.NewEncoder(w).Encode([]model.Job{{ID: "pull", State: model.JobRunning}})
		}
	}))
	defer srv.Close()
	bs, jobs, err := NewHub(srv.URL, "t").NotchData(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range bs {
		got = append(got, b.NodeRef+"/"+b.ID)
	}
	slices.Sort(got)
	want := []string{"mac/e6", "mac/mine", "p:t1:remote/e6", "p:t1:wsl/dev", "p:t1:wsl/vpn", "q:t2:wsl/other-team"}
	if !slices.Equal(got, want) || jobs != (NotchJobs{Running: 3}) {
		t.Fatalf("NotchData = %v, %+v jobs; want %v and 3 running jobs (one for each node)", got, jobs, want)
	}
	if st := NotchList(bs, NotchConfig{MaxItems: 10}, jobs); len(st.Items) != 6 || st.Running != 6 || st.Height != NotchContentHeight(st.Items, 0) {
		t.Fatalf("NotchList: %d items, running %d, height %v", len(st.Items), st.Running, st.Height)
	}
}

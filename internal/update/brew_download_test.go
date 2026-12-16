package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// caskTap is a cask in a fake tap: brew info names the URL of srv, brew --cache a path in a temp folder.
type caskTap struct {
	t       *testing.T
	data    []byte
	sum     string
	cache   string
	srv     *httptest.Server
	version string   // the version in the tap
	info    []string // the output of brew info; nil: the JSON of the cask
	tapSum  string   // the sha256 in the tap
	serve   func(w http.ResponseWriter, r *http.Request)

	mu       sync.Mutex
	requests []*http.Request
}

func newCaskTap(t *testing.T) *caskTap {
	data := bytes.Repeat([]byte("knoll .dmg "), 200_000) // 2.2 MB: several reads of 256 KiB
	h := sha256.Sum256(data)
	c := &caskTap{t: t, data: data, sum: hex.EncodeToString(h[:]), version: "0.2.91",
		cache: filepath.Join(t.TempDir(), "Homebrew", "downloads", "0123abcd--Knoll-0.2.91-macos-universal.dmg")}
	c.tapSum = c.sum
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.requests = append(c.requests, r.Clone(context.Background()))
		serve := c.serve
		c.mu.Unlock()
		if serve != nil {
			serve(w, r)
			return
		}
		http.ServeContent(w, r, "Knoll.dmg", time.Time{}, bytes.NewReader(c.data))
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *caskTap) answer(cmd Command) ([]string, error) {
	switch {
	case slices.Contains(cmd.Args, "info") && c.info != nil:
		return c.info, nil
	case slices.Contains(cmd.Args, "info"):
		return []string{
			"Warning: a tap warning before the JSON",
			fmt.Sprintf(`{"formulae":[],"casks":[{"token":"knoll","version":%q,"url":%q,"sha256":%q}]}`, c.version, c.srv.URL+"/assets/42", c.tapSum),
		}, nil
	case slices.Contains(cmd.Args, "--cache"):
		return []string{c.cache}, nil
	case slices.Equal(cmd.Args, []string{"upgrade", "--help"}):
		return []string{"Usage: brew upgrade"}, nil
	case slices.Contains(cmd.Args, "upgrade"):
		return []string{"==> Fetching downloads for: knoll", "==> Upgrading knoll-test/knoll/knoll", "==> Moving App 'Knoll.app' to '/A/Knoll.app'"}, nil
	case cmd.Path == "/usr/bin/plutil" && cmd.Args[1] == "CFBundleShortVersionString":
		return []string{"0.2.91"}, nil
	case cmd.Path == "/usr/bin/plutil":
		return []string{"Knoll v0.2.91"}, nil
	}
	return nil, nil
}

func (c *caskTap) requestCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

type pkgEvents struct {
	mu    sync.Mutex
	lines []string
	bytes [][2]int64
}

func (e *pkgEvents) run(fr *fakeRunner, sum string) PkgRun {
	return PkgRun{
		Run: fr.run, Environ: []string{"HOMEBREW_GITHUB_API_TOKEN=secret"}, Token: "secret", Sum: sum,
		Line: func(s string) { e.mu.Lock(); e.lines = append(e.lines, s); e.mu.Unlock() },
		Bytes: func(id string, done, total int64) {
			if id != StepDownload {
				panic("bytes of step " + id)
			}
			e.mu.Lock()
			e.bytes = append(e.bytes, [2]int64{done, total})
			e.mu.Unlock()
		},
	}
}

func (e *pkgEvents) log() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.lines, "\n")
}

var caskTestPlan = Plan{Method: model.UpdateMethodHomebrew, Kind: KindBrewCask, Target: "/A/Knoll.app",
	Brew: BrewInstall{Prefix: "/p", Brew: "/p/bin/brew", Tap: "knoll-test/knoll"}}

// Knoll downloads the cask file into the exact path of the Homebrew cache, with sizes, and checks
// it against the signed SHA256SUMS. Then brew upgrade runs and finds the file there.
func TestBrewPredownload(t *testing.T) {
	c := newCaskTap(t)
	v := Version{Minor: 2, Patch: 91}
	fr := &fakeRunner{answer: c.answer}
	ev := &pkgEvents{}
	if _, err := ev.run(fr, c.sum).Brew(context.Background(), caskTestPlan, v); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/p/bin/brew upgrade --help",
		"/p/bin/brew update --quiet",
		"/p/bin/brew info --json=v2 --cask knoll-test/knoll/knoll",
		"/p/bin/brew --cache --cask knoll-test/knoll/knoll",
		"/p/bin/brew upgrade --cask knoll-test/knoll/knoll",
		"/p/bin/brew --cache --cask knoll-test/knoll/knoll",
	}
	if got := fr.commands(); len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Fatalf("commands\n%s", strings.Join(got, "\n"))
	}
	if got, err := os.ReadFile(c.cache); err != nil || !bytes.Equal(got, c.data) {
		t.Fatalf("the cache file: %v", err)
	}
	if exists(c.cache + ".part") {
		t.Fatal("the .part file stayed")
	}
	size := int64(len(c.data))
	if len(ev.bytes) < 3 || ev.bytes[len(ev.bytes)-1] != [2]int64{size, size} {
		t.Fatalf("bytes %v", ev.bytes)
	}
	for i := 1; i < len(ev.bytes); i++ {
		if ev.bytes[i][0] < ev.bytes[i-1][0] || ev.bytes[i][1] != size {
			t.Fatalf("bytes go back or lose the size: %v", ev.bytes)
		}
	}
	if !strings.Contains(ev.log(), "Downloaded Knoll-0.2.91-macos-universal.dmg (2.2 MB), SHA-256 OK") {
		t.Fatalf("log:\n%s", ev.log())
	}
	r := c.requests[0]
	if r.URL.Path != "/assets/42" || r.Header.Get("Accept") != "application/octet-stream" || r.Header.Get("Authorization") != "" {
		t.Fatalf("request %s %v: the token goes only to GitHub", r.URL, r.Header)
	}

	// The next run finds the file in the cache: no download.
	n := c.requestCount()
	ev = &pkgEvents{}
	fr = &fakeRunner{answer: c.answer}
	if _, err := ev.run(fr, c.sum).Brew(context.Background(), caskTestPlan, v); err != nil {
		t.Fatal(err)
	}
	if c.requestCount() != n || !strings.Contains(ev.log(), "is in the Homebrew cache already") || !slices.Equal(ev.bytes, [][2]int64{{size, size}}) {
		t.Fatalf("cached: %d requests, bytes %v, log:\n%s", c.requestCount()-n, ev.bytes, ev.log())
	}
}

// When Knoll cannot download, brew downloads the file itself; a tap that disagrees with the signed SHA256SUMS stops the run.
func TestBrewPredownloadFallback(t *testing.T) {
	v := Version{Minor: 2, Patch: 91}
	upgraded := func(fr *fakeRunner) bool {
		return slices.Contains(fr.commands(), "/p/bin/brew upgrade --cask knoll-test/knoll/knoll")
	}
	for _, tc := range []struct {
		name  string
		setup func(c *caskTap)
		log   string
	}{
		{"refused", func(c *caskTap) {
			c.serve = func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusForbidden) }
		}, "Knoll could not download Knoll-0.2.91-macos-universal.dmg"},
		{"other bytes", func(c *caskTap) {
			c.serve = func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("not the dmg")) }
		}, "checksum"},
		{"stall", func(c *caskTap) {
			c.serve = func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", fmt.Sprint(len(c.data)))
				w.Write(c.data[:1000])
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}
		}, "no data for 200ms"},
		{"old tap", func(c *caskTap) { c.version = "0.2.90" }, ""},
		{"no JSON", func(c *caskTap) { c.info = []string{"Error: no tap"} }, "Homebrew downloads v0.2.91: brew info: no JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := stallTimeout
			stallTimeout = 200 * time.Millisecond
			defer func() { stallTimeout = old }()
			c := newCaskTap(t)
			tc.setup(c)
			fr := &fakeRunner{answer: c.answer}
			ev := &pkgEvents{}
			_, err := ev.run(fr, c.sum).Brew(context.Background(), caskTestPlan, v)
			// The fake brew downloads nothing, so the check after the upgrade fails: the upgrade ran.
			if err == nil || !upgraded(fr) || !strings.Contains(ev.log(), tc.log) || exists(c.cache+".part") || exists(c.cache) {
				t.Fatalf("err %v, upgraded %v, log:\n%s", err, upgraded(fr), ev.log())
			}
			if tc.name == "old tap" && c.requestCount() != 0 {
				t.Fatalf("an old tap: %d requests, commands %q", c.requestCount(), fr.commands())
			}
		})
	}

	c := newCaskTap(t)
	c.tapSum = strings.Repeat("ab", 32)
	fr := &fakeRunner{answer: c.answer}
	_, err := (&pkgEvents{}).run(fr, c.sum).Brew(context.Background(), caskTestPlan, v)
	if err == nil || !strings.Contains(err.Error(), "does not match the signed SHA256SUMS") || upgraded(fr) || c.requestCount() != 0 {
		t.Fatalf("a tap with another SHA-256: %v, commands %q", err, fr.commands())
	}
}

// The formula: brew info --formula names the archive of this OS and CPU.
func TestBrewInfoFormula(t *testing.T) {
	fr := &fakeRunner{answer: func(c Command) ([]string, error) {
		if slices.Contains(c.Args, "info") {
			return []string{`{"formulae":[{"name":"knoll","versions":{"stable":"0.2.91","head":null,"bottle":false},` +
				`"urls":{"stable":{"url":"https://api.github.com/repos/o/r/releases/assets/7","using":"GitHubPrivateReleaseDownloadStrategy","checksum":"c0ffee"}}}],"casks":[]}`}, nil
		}
		return []string{"/c/downloads/99--knoll_0.2.91_darwin_arm64.tar.gz"}, nil
	}}
	f, err := brewInfo(context.Background(), fr.run, formulaPlan, nil)
	want := brewFile{Version: "0.2.91", URL: "https://api.github.com/repos/o/r/releases/assets/7", Sum: "c0ffee", Cache: "/c/downloads/99--knoll_0.2.91_darwin_arm64.tar.gz"}
	if err != nil || f != want {
		t.Fatalf("%+v %v", f, err)
	}
	if got := fr.commands(); !slices.Equal(got, []string{"/p/bin/brew info --json=v2 --formula knoll-test/knoll/knoll", "/p/bin/brew --cache --formula knoll-test/knoll/knoll"}) {
		t.Fatalf("commands %q", got)
	}
}

func TestGitHubToken(t *testing.T) {
	for url, want := range map[string]string{
		"https://api.github.com/repos/o/r/releases/assets/7": "tok",
		"https://github.com/o/r/releases/download/v1/x.dmg":  "tok",
		"http://api.github.com/repos/o/r/releases/assets/7":  "",
		"https://api.github.com.evil.example/x":              "",
		"https://mirror.example/x.dmg":                       "",
		"::bad":                                              "",
	} {
		if got := githubToken(url, "tok"); got != want {
			t.Errorf("%s: %q, want %q", url, got, want)
		}
	}
}

// The speed is measured over one second or more, and a new try from the start resets it.
func TestRate(t *testing.T) {
	t0 := time.Unix(1000, 0)
	var r rate
	for _, c := range []struct {
		at   time.Duration
		done int64
		want int64
	}{
		{0, 0, 0}, {500 * time.Millisecond, 4e6, 0}, {time.Second, 6e6, 6e6}, {1500 * time.Millisecond, 9e6, 6e6},
		{2500 * time.Millisecond, 19_500_000, 9e6}, {3 * time.Second, 1e6, 0}, {4 * time.Second, 3e6, 2e6},
	} {
		if got := r.add(t0.Add(c.at), c.done); got != c.want {
			t.Fatalf("at %v with %d bytes: %d B/s, want %d", c.at, c.done, got, c.want)
		}
	}
	for _, c := range [][4]int64{{0, 100, 10, 10}, {95, 100, 10, 1}, {100, 100, 10, 0}, {0, 100, 0, 0}, {0, 0, 10, 0}} {
		if got := etaSec(c[0], c[1], c[2]); got != c[3] {
			t.Errorf("etaSec%v = %d", c[:3], got)
		}
	}
}

// The run file has the sizes, the speed and the time left of the download step, for the
// window, the Updates card and the Jobs panel.
func TestUpdaterDownloadProgress(t *testing.T) {
	home := t.TempDir()
	now := time.Unix(1000, 0)
	req := NewRequest(caskTestPlan, home, NewRunID(), Version{Minor: 2, Patch: 90}, Version{Minor: 2, Patch: 91})
	req.Start, req.PID = StartApp, 42
	u := &Updater{Home: home, Req: req, Log: slog.New(slog.DiscardHandler), Sys: UpdaterSys{Now: func() time.Time { return now }}}
	u.f = *NewRunFile(req, now)
	weight := map[string]float64{}
	for _, s := range u.f.Run.Progress.Steps {
		weight[s.ID] = s.Weight
	}
	for _, id := range []string{StepWait, StepBackup, StepBrewUpdate} {
		u.begin(id, -1)
		u.end(id, model.StepDone)
	}
	u.begin(StepDownload, -1)
	u.bytes(StepDownload, 0, 52_200_000)
	now = now.Add(2 * time.Second)
	u.bytes(StepDownload, 12_200_000, 52_200_000)
	f, err := ReadRun(home, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	p := f.Run.Progress
	dl := p.Steps[3]
	before := weight[StepWait] + weight[StepBackup] + weight[StepBrewUpdate]
	if p.Step != "Download v0.2.91" || dl.ID != StepDownload || dl.State != model.StepActive || dl.BytesDone != 12_200_000 || dl.BytesTotal != 52_200_000 ||
		p.BytesDone != 12_200_000 || p.BytesTotal != 52_200_000 || p.BytesPerSec != 6_100_000 || p.EtaSec != 7 ||
		fmt.Sprintf("%.3f", p.Percent) != fmt.Sprintf("%.3f", before+weight[StepDownload]*12.2/52.2) {
		t.Fatalf("progress %+v", p)
	}
	now = now.Add(time.Second)
	u.bytes(StepDownload, 52_200_000, 52_200_000)
	u.begin(StepInstall, -1)
	f, _ = ReadRun(home, req.ID)
	p = f.Run.Progress
	if p.Step != "Install v0.2.91 with Homebrew" || p.BytesPerSec != 0 || p.EtaSec != 0 || p.Steps[3].State != model.StepDone || p.Steps[3].BytesDone != 52_200_000 ||
		fmt.Sprintf("%.3f", p.Percent) != fmt.Sprintf("%.3f", before+weight[StepDownload]) {
		t.Fatalf("after the download %+v", p)
	}
	// A percent from brew output (no sizes) stays in the step text.
	u.begin(StepInstall, 40)
	if s := u.RunFile().Run.Progress.Step; s != "Install v0.2.91 with Homebrew 40%" {
		t.Fatalf("step %q", s)
	}
}

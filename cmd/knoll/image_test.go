package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

// runTree executes a fresh command tree (imageCommand, nodeCommand, ...) against hub.
func runTree(t *testing.T, hub *apiclienttest.Hub, tree func() *cobra.Command, args ...string) result {
	t.Helper()
	t.Setenv("KNOLL_HOME", tempDir(t))
	t.Setenv("KNOLL_TOKEN", "")
	cli = clientFlags{}
	root := &cobra.Command{Use: "knoll", SilenceUsage: true, SilenceErrors: true}
	sub := tree()
	root.AddCommand(sub)
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader(""))
	root.SetArgs(append([]string{sub.Name(), "--url", hub.URL(), "--token", hub.Token}, args...))
	err := root.Execute()
	res := result{stdout: out.String(), stderr: errOut.String(), err: err}
	if ee, ok := errors.AsType[*exitError](err); ok {
		res.code = ee.code
	}
	return res
}

// fakeInterrupt makes the next follow see Ctrl-C at once.
func fakeInterrupt(t *testing.T) {
	t.Helper()
	sig := make(chan os.Signal, 1)
	sig <- os.Interrupt
	oldInt, oldPoll := interrupts, pollInterval
	t.Cleanup(func() { interrupts, pollInterval = oldInt, oldPoll })
	pollInterval = time.Second // Ctrl-C comes before the next poll
	interrupts = func() (<-chan os.Signal, func()) { return sig, func() {} }
}

// answerDownload replaces the download question: it records the questions and answers with err.
func answerDownload(t *testing.T, err error) *[]string {
	t.Helper()
	old := askDownload
	t.Cleanup(func() { askDownload = old })
	asked := new([]string)
	askDownload = func(_ *cobra.Command, q string) error { *asked = append(*asked, q); return err }
	return asked
}

var bothSources = []string{model.ImageSourceRelease, model.ImageSourceBuild}

func fastPolls(t *testing.T) {
	old := pollInterval
	t.Cleanup(func() { pollInterval = old })
	pollInterval = 5 * time.Millisecond
}

func imageHub(t *testing.T) *apiclienttest.Hub {
	fastPolls(t)
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true, DefaultEngine: model.EngineDocker,
		Engines: []model.NodeEngine{{ID: model.EngineDocker, Default: true, Ready: true}, {ID: model.EngineBuiltin}}})
	hub.SetImages("n1", model.EngineDocker, []model.ImageStatus{
		{Kind: model.KindDesktop, Status: model.ImageMissing, DownloadBytes: 200 << 20, AvailableSources: bothSources},
		{Kind: model.KindShell, Status: model.ImageReady, SizeBytes: 3 << 29, UsedBy: []string{"dev"}, AvailableSources: bothSources},
	})
	return hub
}

func TestImageCommands(t *testing.T) {
	hub := imageHub(t)
	asked := answerDownload(t, nil)

	r := runTree(t, hub, imageCommand, "ls")
	if r.err != nil || !strings.Contains(r.stdout, "200 MB download") || !strings.Contains(r.stdout, "1.5 GB") || !strings.Contains(r.stdout, "dev") {
		t.Fatalf("ls: %+v", r)
	}
	r = runTree(t, hub, imageCommand, "prepare", "desktop")
	if r.err != nil || len(*asked) != 1 || !strings.Contains((*asked)[0], "Download the desktop image (200 MB) to runtime docker of node laptop?") {
		t.Fatalf("prepare asks first: %q %+v", *asked, r)
	}
	for _, want := range []string{"job0001  Download Desktop image: done", "job0002  Load Desktop image: done", "Images desktop on runtime docker of node laptop: ready."} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("prepare: want %q in %+v", want, r)
		}
	}
	if !strings.Contains(r.stderr, "job0001  Download Desktop image: running - 40% · 80/200 MB · 20.0 MB/s · 0:06 left") || !strings.Contains(r.stderr, "job0002  Load Desktop image: queued") {
		t.Fatalf("progress lines: %+v", r)
	}
	if reqs := hub.PrepareRequests(); len(reqs) != 1 || reqs[0].Source != "" || reqs[0].Engine != nil || len(reqs[0].Images) != 1 {
		t.Fatalf("requests %+v", reqs)
	}
	r = runTree(t, hub, imageCommand, "prepare")
	if r.err != nil || !strings.Contains(r.stdout, "Images desktop, shell on runtime docker of node laptop: ready.") || len(*asked) != 1 {
		t.Fatalf("ready images queue nothing: %+v", r)
	}
	if r = runTree(t, hub, imageCommand, "rm", "shell", "-y"); r.err == nil || !strings.Contains(r.err.Error(), "used by dev") {
		t.Fatalf("rm in use: %+v", r)
	}
	if r = runTree(t, hub, imageCommand, "rm", "desktop"); r.err == nil || !strings.Contains(r.err.Error(), "--yes") {
		t.Fatalf("rm without a terminal needs --yes: %+v", r)
	}
	r = runTree(t, hub, imageCommand, "rm", "-y")
	if r.err != nil || !strings.Contains(r.stdout, "Removed the desktop image from runtime docker.") || !strings.Contains(r.stderr, "shell: used by dev") {
		t.Fatalf("rm all: %+v", r)
	}
	if r = runTree(t, hub, imageCommand, "prepare", "vm"); r.err == nil {
		t.Fatal("unknown kind must fail")
	}
	if r = runTree(t, hub, imageCommand, "prepare", "--runtime", "qemu"); r.err == nil {
		t.Fatal("unknown runtime must fail")
	}
}

func TestImageLsOutdated(t *testing.T) {
	hub := imageHub(t)
	hub.SetImages("n1", model.EngineDocker, []model.ImageStatus{
		{Kind: model.KindDesktop, Status: model.ImageOutdated, SizeBytes: 1 << 30, AvailableSources: bothSources, OldVersions: []string{"0.2.0"}},
	})
	r := runTree(t, hub, imageCommand, "ls")
	if r.err != nil || !regexp.MustCompile(`desktop\s+docker\s+outdated \(update available\)\s+1 GB`).MatchString(r.stdout) {
		t.Fatalf("ls: %+v", r)
	}
}

func TestImagePrepareAsks(t *testing.T) {
	hub := imageHub(t)
	asked := answerDownload(t, errors.New("canceled"))
	r := runTree(t, hub, imageCommand, "prepare", "desktop")
	if r.err == nil || len(*asked) != 1 || len(hub.PrepareRequests()) != 0 {
		t.Fatalf("no: nothing is queued: %+v", r)
	}
	r = runTree(t, hub, imageCommand, "prepare", "desktop", "--yes")
	if r.err != nil || len(*asked) != 1 || !strings.Contains(r.stdout, "Load Desktop image: done") {
		t.Fatalf("--yes does not ask: %+v", r)
	}
	r = runTree(t, hub, imageCommand, "prepare", "desktop", "--source", "build")
	if r.err != nil || len(*asked) != 1 {
		t.Fatalf("build downloads nothing: %+v", r)
	}
}

func TestImagePrepareSourceSetting(t *testing.T) {
	hub := imageHub(t)
	asked := answerDownload(t, nil)
	hub.SetSettings(model.Settings{ImageSource: model.ImageSourceBuild})
	r := runTree(t, hub, imageCommand, "prepare", "desktop")
	if r.err != nil || len(*asked) != 0 || !strings.Contains(r.stdout, "job0001  Build Desktop image: done") {
		t.Fatalf("the image_source setting builds without a question: %+v", r)
	}
}

func TestImagePrepareReleaseMissing(t *testing.T) {
	hub := imageHub(t)
	answerDownload(t, nil)
	offline := []model.ImageStatus{{Kind: model.KindShell, Status: model.ImageMissing, AvailableSources: []string{model.ImageSourceBuild}, ReleaseDetail: "offline"}}
	hub.SetImages("n1", model.EngineDocker, offline)
	hub.SetImages("n1", model.EngineBuiltin, offline)

	r := runTree(t, hub, imageCommand, "prepare", "shell")
	if r.err == nil || !strings.Contains(r.err.Error(), "offline") || !strings.Contains(r.err.Error(), "knoll image prepare shell --source build") {
		t.Fatalf("ready runtime: the CLI checks first: %+v", r)
	}
	r = runTree(t, hub, imageCommand, "prepare", "shell", "--runtime", "builtin")
	if r.err == nil || !strings.Contains(r.err.Error(), "offline") || !strings.Contains(r.err.Error(), "knoll image prepare shell --runtime builtin --source build") {
		t.Fatalf("runtime not ready: the API refuses and the CLI adds the command: %+v", r)
	}
	if len(hub.PrepareRequests()) != 0 {
		t.Fatal("nothing may be queued")
	}
	r = runTree(t, hub, imageCommand, "prepare", "shell", "--runtime", "builtin", "--source", "build")
	if r.err != nil || !strings.Contains(r.stdout, "Build Shell image: done") {
		t.Fatalf("build: %+v", r)
	}
	if reqs := hub.PrepareRequests(); len(reqs) != 1 || reqs[0].Source != model.ImageSourceBuild || reqs[0].Engine.ID != model.EngineBuiltin || reqs[0].Engine.MakeDefault {
		t.Fatalf("requests %+v", reqs)
	}
}

func TestImagePrepareFails(t *testing.T) {
	hub := imageHub(t)
	hub.FailNextJob(model.JobImageLoad, "disk full")
	r := runTree(t, hub, imageCommand, "prepare", "desktop", "--yes")
	if r.err == nil || r.code != exitJobFailed || !strings.Contains(r.stdout, "job0002  Load Desktop image: failed - disk full") ||
		!strings.Contains(r.err.Error(), "failed: Load Desktop image") || strings.Contains(r.stdout, "ready.") {
		t.Fatalf("failed job: %+v", r)
	}
}

func TestJobsExitCode(t *testing.T) {
	done, failed, canceled := model.Job{Title: "a", State: model.JobDone}, model.Job{Title: "b", State: model.JobFailed}, model.Job{Title: "c", State: model.JobCanceled}
	if err := jobsError([]model.Job{done, done}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		jobs []model.Job
		code int
	}{{[]model.Job{done, canceled}, exitJobCanceled}, {[]model.Job{canceled, failed}, exitJobFailed}} {
		if ee, ok := errors.AsType[*exitError](jobsError(tc.jobs)); !ok || ee.code != tc.code {
			t.Fatalf("%+v: %v", tc.jobs, ee)
		}
	}
}

func TestImagePrepareNoWait(t *testing.T) {
	hub := imageHub(t)
	r := runTree(t, hub, imageCommand, "prepare", "desktop", "--yes", "--no-wait")
	if r.err != nil || !strings.Contains(r.stdout, "Queued job job0001: Download Desktop image") || !strings.Contains(r.stdout, "Queued job job0002: Load Desktop image") {
		t.Fatalf("no wait: %+v", r)
	}
	if jobs := hub.Jobs("n1"); len(jobs) != 2 || jobs[1].State != model.JobQueued {
		t.Fatalf("jobs %+v", jobs)
	}
}

func TestImagePrepareCtrlC(t *testing.T) {
	hub := imageHub(t)
	fakeInterrupt(t)
	r := runTree(t, hub, imageCommand, "prepare", "desktop", "--yes")
	if r.err != nil || !strings.Contains(r.stderr, "The jobs go on in the background") || !strings.Contains(r.stderr, "  knoll job cancel job0002\n") {
		t.Fatalf("Ctrl-C detaches: %+v", r)
	}
	for _, j := range hub.Jobs("n1") {
		if j.State == model.JobCanceled {
			t.Fatalf("Ctrl-C cancels nothing: %+v", j)
		}
	}
}

func TestNodePrepare(t *testing.T) {
	fastPolls(t)
	answerDownload(t, nil)
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true,
		Engines: []model.NodeEngine{{ID: model.EngineDocker}, {ID: model.EngineBuiltin}}})
	hub.AddNode(model.NodeSummary{ID: "n2", Name: "away"})
	hub.AddNode(model.NodeSummary{ID: "n3", Name: "server", Online: true, DefaultEngine: model.EngineDocker})
	hub.SetEngines("n1", []model.Engine{{ID: model.EngineDocker, Status: model.EngineNotFound}, {ID: model.EngineBuiltin, Status: model.EngineNotInstalled}})

	if r := runTree(t, hub, nodeCommand, "prepare", "--node", "laptop"); r.err == nil || !strings.Contains(r.err.Error(), "no default runtime") {
		t.Fatalf("no default: %+v", r)
	}
	r := runTree(t, hub, nodeCommand, "prepare", "--node", "laptop", "--runtime", "builtin", "--images", "desktop,shell", "--cpus", "2", "--memory", "4g")
	if r.err != nil || !strings.Contains(r.stdout, "Node laptop is prepared: runtime builtin, images desktop, shell.") {
		t.Fatalf("prepare builtin: %+v", r)
	}
	for _, want := range []string{"Set up Built-in runtime: done", "Download Desktop image: done", "Load Desktop image: done", "Download Shell image: done", "Load Shell image: done"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("want %q in %+v", want, r)
		}
	}
	if !strings.Contains(r.stderr, "Set up Built-in runtime: running") || !strings.Contains(r.stderr, "Load Shell image: running") {
		t.Fatalf("plain progress lines: %+v", r)
	}
	reqs := hub.PrepareRequests()
	if len(reqs) != 1 || reqs[0].Engine == nil || reqs[0].Engine.ID != model.EngineBuiltin || !reqs[0].Engine.MakeDefault ||
		*reqs[0].Engine.Resources != (model.EngineResources{CPUs: 2, MemoryMB: 4096}) || len(reqs[0].Images) != 2 {
		t.Fatalf("a node without a default runtime gets one: %+v", reqs)
	}
	r = runTree(t, hub, nodeCommand, "prepare", "--node", "laptop", "--images", "")
	if r.err != nil || !strings.Contains(r.stdout, "Node laptop is prepared: nothing to do.") || hub.PrepareRequests()[1].Engine != nil {
		t.Fatalf("default runtime only: %+v", r)
	}
	r = runTree(t, hub, nodeCommand, "--json", "prepare", "--node", "laptop", "--runtime", "docker", "--default", "--images", "shell", "--no-wait")
	if r.err != nil || !strings.Contains(r.stdout, `"title": "Set up Docker runtime"`) || !hub.PrepareRequests()[2].Engine.MakeDefault {
		t.Fatalf("--default --no-wait --json: %+v", r)
	}
	if r = runTree(t, hub, nodeCommand, "prepare", "--node", "laptop", "--runtime", "docker", "--cpus", "2"); r.err == nil {
		t.Fatal("resources on docker must fail")
	}
	if r = runTree(t, hub, nodeCommand, "prepare", "--node", "laptop", "--images", "vm"); r.err == nil {
		t.Fatal("unknown image must fail")
	}

	r = runTree(t, hub, nodeCommand, "ls")
	if r.err != nil {
		t.Fatal(r.err)
	}
	for name, want := range map[string]string{"laptop": "builtin  yes", "away": "-  -", "server": "docker  not  prepared"} {
		var line string
		for _, l := range strings.Split(r.stdout, "\n") {
			if strings.Contains(l, " "+name+" ") {
				line = strings.Join(strings.Fields(l), "  ")
			}
		}
		if !strings.Contains(line, want) {
			t.Errorf("node ls %s: want %q in %q", name, want, line)
		}
	}
}

func TestNodePrepareRuntimeFails(t *testing.T) {
	fastPolls(t)
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	hub.SetEngines("n1", []model.Engine{{ID: model.EngineBuiltin, Status: model.EngineNotInstalled}})
	hub.FailNextJob(model.JobRuntime, "no KVM")
	r := runTree(t, hub, nodeCommand, "prepare", "--runtime", "builtin", "--images", "shell", "--source", "build")
	if r.code != exitJobFailed || !strings.Contains(r.stdout, "Set up Built-in runtime: failed - no KVM") ||
		!strings.Contains(r.stdout, "Build Shell image: failed - Set up Built-in runtime failed") {
		t.Fatalf("a failed runtime fails the images: %+v", r)
	}
}

func TestNodePrepareReleaseMissing(t *testing.T) {
	hub := imageHub(t)
	missing := []model.ImageStatus{{Kind: model.KindDesktop, Status: model.ImageMissing, AvailableSources: []string{model.ImageSourceBuild}, ReleaseDetail: "no GitHub token"}}
	hub.SetImages("n1", model.EngineDocker, missing)
	hub.SetImages("n1", model.EngineBuiltin, missing)

	r := runTree(t, hub, nodeCommand, "prepare", "--images", "desktop")
	if r.err == nil || !strings.Contains(r.err.Error(), "no GitHub token") || !strings.Contains(r.err.Error(), "knoll node prepare --images desktop --source build") {
		t.Fatalf("ready engine, no release: %+v", r)
	}
	r = runTree(t, hub, nodeCommand, "prepare", "--runtime", "builtin", "--images", "desktop")
	if r.err == nil || !strings.Contains(r.err.Error(), "knoll node prepare --runtime builtin --images desktop --source build") {
		t.Fatalf("engine not ready: the API answers and the CLI adds the command: %+v", r)
	}
	if len(hub.PrepareRequests()) != 0 {
		t.Fatal("no prepare may start")
	}
}

func TestJobCommands(t *testing.T) {
	fastPolls(t)
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	now := time.Now().UTC()
	hub.SetJobs("n1", []model.Job{
		{ID: "job0001", Kind: model.JobImageBuild, Title: "Build Desktop image", State: model.JobRunning, CreatedAt: now.Add(-2 * time.Minute),
			Progress: &model.Progress{Step: "Step 3/12 · RUN apt-get install -y xfce4", Percent: 25, EtaSec: 180}},
		{ID: "job0002", Kind: model.JobImageDownload, Title: "Download Shell image", State: model.JobRunning, CreatedAt: now,
			Progress: &model.Progress{Percent: 40, BytesDone: 80 << 20, BytesTotal: 200 << 20, BytesPerSec: 20 << 20, EtaSec: 6}},
		{ID: "job0003", Kind: model.JobImageLoad, Title: "Load Shell image", State: model.JobQueued, CreatedAt: now},
		{ID: "job0004", Kind: model.JobAppUpdate, Title: "Download Knoll 0.3.0", State: model.JobFailed, Error: "disk full", CreatedAt: now},
	})

	r := runTree(t, hub, jobCommand, "ls")
	if r.err != nil || !regexp.MustCompile(`ID\s+STATE\s+TITLE\s+PROGRESS\s+AGE`).MatchString(r.stdout) ||
		!regexp.MustCompile(`job0001\s+running\s+Build Desktop image\s+25% · Step 3/12 · 3:00 left\s+2m`).MatchString(r.stdout) ||
		!strings.Contains(r.stdout, "40% · 80/200 MB · 20.0 MB/s · 0:06 left") ||
		!regexp.MustCompile(`job0003\s+queued\s+Load Shell image\s+-`).MatchString(r.stdout) ||
		!regexp.MustCompile(`job0004\s+failed\s+Download Knoll 0.3.0\s+disk full`).MatchString(r.stdout) {
		t.Fatalf("ls: %+v", r)
	}
	r = runTree(t, hub, jobCommand, "ls", "--json")
	var jobs []model.Job
	if r.err != nil || json.Unmarshal([]byte(r.stdout), &jobs) != nil || len(jobs) != 4 || jobs[0].Progress.Step == "" {
		t.Fatalf("ls --json: %+v", r)
	}
	r = runTree(t, hub, jobCommand, "cancel", "job0002")
	if r.err != nil || !strings.Contains(r.stdout, "Canceled: job job0002 (Download Shell image) on node laptop.") {
		t.Fatalf("cancel: %+v", r)
	}
	if r = runTree(t, hub, jobCommand, "cancel", "job0002"); r.err == nil || !strings.Contains(r.err.Error(), "canceled") {
		t.Fatalf("cancel twice: %+v", r)
	}
	if r = runTree(t, hub, jobCommand, "retry", "job0004"); r.err == nil || !strings.Contains(r.err.Error(), "failed") {
		t.Fatalf("retry of an update: %+v", r)
	}
	r = runTree(t, hub, jobCommand, "retry", "job0002", "--json")
	var j model.Job
	if r.err != nil || json.Unmarshal([]byte(r.stdout), &j) != nil || j.State != model.JobQueued || j.Error != "" {
		t.Fatalf("retry: %+v", r)
	}
	if r = runTree(t, hub, jobCommand, "retry", "nope"); r.err == nil || !strings.Contains(r.err.Error(), "not found") {
		t.Fatalf("unknown job: %+v", r)
	}
	hub.SetJobs("n1", nil)
	if r = runTree(t, hub, jobCommand, "ls"); r.err != nil || !strings.Contains(r.stdout, "Node laptop has no jobs.") {
		t.Fatalf("no jobs: %+v", r)
	}
}

func TestCreateImageMissing(t *testing.T) {
	hub := imageHub(t)
	hub.SetImages("n1", model.EngineBuiltin, []model.ImageStatus{{Kind: model.KindDesktop, Status: model.ImageMissing, AvailableSources: bothSources}})

	r := run(t, hub, "", "create", "--kind", "desktop")
	for _, want := range []string{
		"Download (200 MB):       knoll image prepare desktop --node n1 --source release\n",
		"Build locally:           knoll image prepare desktop --node n1 --source build\n",
		"Or add --prepare --source release|build",
	} {
		if r.err == nil || !strings.Contains(r.err.Error(), want) {
			t.Fatalf("image missing, want %q: %v", want, r.err)
		}
	}
	r = run(t, hub, "", "create", "--kind", "desktop", "--runtime", "builtin", "--node", "laptop")
	if r.err == nil || !strings.Contains(r.err.Error(), "knoll image prepare desktop --runtime builtin --node n1 --source build") {
		t.Fatalf("image missing on another runtime: %+v", r)
	}
	if len(hub.PrepareRequests()) != 0 {
		t.Fatal("create without --prepare must not prepare")
	}
	r = run(t, hub, "", "create", "--kind", "desktop", "--name", "desk", "--prepare", "--source", "release")
	if r.err != nil || !strings.Contains(r.stderr, "Preparing the desktop image on runtime docker of node laptop first") ||
		!strings.Contains(r.stderr, "Load Desktop image: running") || !strings.Contains(r.stdout, "is running") {
		t.Fatalf("--prepare: %+v", r)
	}
	r = run(t, hub, "", "--json", "create", "--kind", "shell", "--runtime", "docker", "--isolation", "runc")
	if r.err != nil || !strings.Contains(r.stdout, `"isolation": "runc"`) || !strings.Contains(r.stdout, `"engine": "docker"`) {
		t.Fatalf("runtime and isolation: %+v", r)
	}
	if r = run(t, hub, "", "create", "--isolation", "kata"); r.err == nil {
		t.Fatal("unknown isolation must fail")
	}
	if r = run(t, hub, "", "create", "--runtime", "runsc"); r.err == nil {
		t.Fatal("--runtime takes docker or builtin")
	}
	if reqs := hub.PrepareRequests(); len(reqs) != 1 || reqs[0].Source != model.ImageSourceRelease {
		t.Fatalf("prepare requests %+v", reqs)
	}
	if r = run(t, hub, "", "create", "--source", "build"); r.err == nil || !strings.Contains(r.err.Error(), "--source works with --prepare") {
		t.Fatalf("--source without --prepare: %+v", r)
	}
	r = run(t, hub, "", "ls")
	if r.err != nil || !regexp.MustCompile(`desk\s+laptop\s+local\s+running\s+desktop\s+docker`).MatchString(r.stdout) {
		t.Fatalf("ls: %+v", r)
	}
}

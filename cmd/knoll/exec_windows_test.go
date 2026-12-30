package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

const (
	oldVersion     = "0.2.90"
	hangingVersion = "0.2.91"
)

// hangsFile is where a server of hangingVersion writes its process id when it has the port.
func hangsFile() string { return filepath.Join(os.Getenv("KNOLL_HOME"), "hangs") }

// testServer is the `knoll serve` of the version in the release mark of its own file. The old version answers on addr,
// and restarts as `knoll serve` does when the updater asks for it. The new version takes the port and never answers.
func testServer(addr string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "test server:", err)
		return 1
	}
	exe, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	version, err := update.BinaryVersion(exe)
	if err != nil {
		return fail(err)
	}
	if os.Args[1] == "--version" {
		fmt.Println("knoll version " + version)
		return 0
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return fail(err)
	}
	if version == "v"+hangingVersion {
		if err := os.WriteFile(hangsFile(), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			return fail(err)
		}
		select {}
	}
	s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(model.Me{Version: version, PID: os.Getpid()})
	})}
	go func() { _ = s.Serve(l) }()
	for {
		time.Sleep(20 * time.Millisecond)
		for _, f := range update.ListRuns(os.Getenv("KNOLL_HOME")) {
			if f.RestartAt != nil && f.Request.PID == os.Getpid() {
				_ = s.Close()
				return fail(execLaunch(update.Launch{Path: f.Request.Target, Args: os.Args[1:]}))
			}
		}
	}
}

// putKnoll puts this test binary at path, with the release mark of version.
func putKnoll(t *testing.T, path, version string) {
	t.Helper()
	b, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, "knoll-release-version:v"+version+";"...), 0o755); err != nil {
		t.Fatal(err)
	}
}

// An update of a `knoll serve` in a terminal to a version that hangs with the port: the updater ends the new process,
// and the old version answers on the port again. The processes and the port are real.
func TestNewVersionThatHangsOnWindows(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	_ = free.Close()
	t.Setenv("KNOLL_HOME", home)
	t.Setenv(asServer, addr)
	target, staged := filepath.Join(dir, "knoll.exe"), filepath.Join(dir, ".knoll.new.exe")
	putKnoll(t, target, oldVersion)
	putKnoll(t, staged, hangingVersion)

	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	health := func() (me model.Me, err error) {
		resp, err := client.Get("http://" + addr + "/api/v1/me")
		if err != nil {
			return me, err
		}
		defer resp.Body.Close()
		return me, json.NewDecoder(resp.Body).Decode(&me)
	}
	// answers waits for the old version, or gives the last error.
	answers := func() (me model.Me, err error) {
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if me, err = health(); err == nil {
				return me, nil
			}
		}
		return me, err
	}

	server := exec.Command(target, "serve")
	server.Stderr = os.Stderr
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	serverEnded := make(chan struct{})
	go func() { _ = server.Wait(); close(serverEnded) }()
	t.Cleanup(func() { _ = server.Process.Kill(); <-serverEnded })
	if me, err := answers(); err != nil || me.PID != server.Process.Pid {
		t.Fatalf("the old server: %+v, %v", me, err)
	}

	hanging, background := 0, 0
	t.Cleanup(func() { // the processes of this test: the update ends the first one
		for _, pid := range []int{hanging, background} {
			if pid > 0 && update.ProcessAlive(pid) {
				_ = update.KillProcess(pid)
				update.WaitPID(pid, 10*time.Second)
			}
		}
	})
	sys := update.UpdaterSys{Poll: 50 * time.Millisecond}
	sys.Start = func(l update.Launch) (pid int, err error) {
		background, err = update.StartDetached(l)
		return background, err
	}
	// The limit of the updater is short. So the first look waits until the new version hangs, and the looks after the
	// start of the old version wait until it runs.
	sys.Health = func(context.Context) (model.Me, error) {
		for end := time.Now().Add(waitLimit); hanging == 0; time.Sleep(20 * time.Millisecond) {
			if b, err := os.ReadFile(hangsFile()); err == nil && len(b) > 0 {
				hanging, _ = strconv.Atoi(string(b))
			} else if time.Now().After(end) {
				return model.Me{}, errors.New("the new version did not start")
			}
		}
		if background > 0 {
			return answers()
		}
		return health()
	}
	from, _ := update.ParseVersion(oldVersion)
	to, _ := update.ParseVersion(hangingVersion)
	r := update.NewRequest(update.Plan{Method: model.UpdateMethodSelf, Kind: update.KindCLI, Target: target, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH},
		home, update.NewRunID(), from, to)
	r.StagedItem, r.Start, r.PID, r.Args, r.HealthTimeout = staged, update.StartServer, server.Process.Pid, []string{"serve"}, time.Second
	if err := update.WriteRun(home, update.NewRunFile(r, time.Now())); err != nil { // as the server does before the updater starts
		t.Fatal(err)
	}
	u := &update.Updater{Home: home, Req: r, Sys: sys}
	runErr := u.Run(t.Context())
	f := u.RunFile()
	if hanging == 0 {
		t.Fatalf("the new version never had the port: %v, %q, log %q", runErr, f.Run.Result, f.Run.Log)
	}
	if update.ProcessAlive(hanging) {
		t.Errorf("the new version that hangs (process %d) still runs", hanging)
	}
	me, err := health()
	if err != nil || me.Version != "v"+oldVersion || me.PID == server.Process.Pid {
		t.Errorf("on the port of the server: %+v, %v", me, err)
	}
	if f.Run.State != model.UpdateRunRolledBack || !strings.HasPrefix(f.Run.Result, "Update failed, back on v"+oldVersion+": ") {
		t.Errorf("%s: %q, log %q", f.Run.State, f.Run.Result, f.Run.Log)
	}
}

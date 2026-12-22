package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

// The update token is write only: GET and PUT answers never contain it.
func TestUpdateSettingsAndAPI(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	cfg.Updates = &update.Config{
		Version: "v0.2.90",
		Plan:    update.Plan{Method: model.UpdateMethodHomebrew, Kind: update.KindBrewFormula, Detail: "Installed with Homebrew"},
		// No network in this test: the source points nowhere and checks are manual.
		NewSource: func(update.Settings) *update.Source { return &update.Source{Mirror: "http://127.0.0.1:1"} },
	}
	s := start(t, cfg)
	u, tok := s.LocalURL(), s.LocalToken()

	var st model.Settings
	do(t, "GET", u+"/api/v1/settings", tok, nil, &st)
	if st.UpdateMode != model.UpdateModeAsk || st.UpdateChannel != model.UpdateChannelStable || st.UpdateTokenSet == nil || *st.UpdateTokenSet {
		t.Fatalf("defaults: %+v", st)
	}
	secret := "ghp_never_shown_0123456789"
	code, body := doHdr(t, "PUT", u+"/api/v1/settings", tok, nil, map[string]any{"update_mode": "off", "update_channel": "beta", "update_token": secret}, &st)
	if code != 200 || strings.Contains(body, secret) || !*st.UpdateTokenSet || st.UpdateMode != "off" || st.UpdateChannel != "beta" {
		t.Fatalf("put: %d %s", code, body)
	}
	if _, body := doHdr(t, "GET", u+"/api/v1/settings", tok, nil, nil, nil); strings.Contains(body, secret) || !strings.Contains(body, `"update_token_set":true`) {
		t.Fatalf("get settings shows the token or not its state: %s", body)
	}
	raw, _ := os.ReadFile(filepath.Join(cfg.Home, "config.json"))
	var file map[string]any
	json.Unmarshal(raw, &file)
	if file["update_token"] != secret || file["update_mode"] != "off" {
		t.Fatalf("config.json: %s", raw)
	}
	if code := do(t, "PUT", u+"/api/v1/settings", tok, map[string]any{"update_mode": "sometimes"}, nil); code != 400 {
		t.Fatalf("bad mode = %d", code)
	}
	// Other settings keep the update keys.
	do(t, "PUT", u+"/api/v1/settings", tok, map[string]any{"node_name": "renamed"}, &st)
	if !*st.UpdateTokenSet || st.UpdateMode != "off" {
		t.Fatalf("after another change: %+v", st)
	}
	do(t, "PUT", u+"/api/v1/settings", tok, map[string]any{"update_token": ""}, &st)
	if *st.UpdateTokenSet {
		t.Fatal("token not removed")
	}

	var us model.UpdateStatus
	if code, body := doHdr(t, "GET", u+"/api/v1/updates", tok, nil, nil, &us); code != 200 || strings.Contains(body, secret) {
		t.Fatalf("status: %d %s", code, body)
	}
	if us.Current != "0.2.90" || us.Method != model.UpdateMethodHomebrew || us.MethodLabel != "Homebrew" || us.Command != "brew upgrade --formula mburakdonmez/knoll/knoll" || us.Mode != "off" || us.Channel != "beta" || us.State != model.UpdateIdle {
		t.Fatalf("status %+v", us)
	}
	if code := do(t, "GET", u+"/api/v1/updates", "", nil, nil); code != 401 {
		t.Fatalf("without the local token = %d", code)
	}
	if code := do(t, "POST", u+"/api/v1/updates/check", tok, nil, &us); code != 200 || us.State != model.UpdateError || us.Error == "" || us.LastCheckAt == nil {
		t.Fatalf("failed check = %d %+v", code, us)
	}
	// Homebrew applies like self: without a reachable release the answer is 409 with the failed check.
	if code, body := doHdr(t, "POST", u+"/api/v1/updates/apply", tok, nil, nil, nil); code != 409 || !strings.Contains(body, "Knoll cannot check for updates") {
		t.Fatalf("apply on Homebrew without a release = %d %s", code, body)
	}
}

// image_update_mode and image_source: defaults, validation and config.json.
func TestImageSettings(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	s := start(t, cfg)
	u, tok := s.LocalURL(), s.LocalToken()

	var st model.Settings
	do(t, "GET", u+"/api/v1/settings", tok, nil, &st)
	if st.ImageUpdateMode != model.UpdateModeAsk || st.ImageSource != model.ImageSourceRelease {
		t.Fatalf("defaults: %+v", st)
	}
	if code := do(t, "PUT", u+"/api/v1/settings", tok, map[string]any{"image_update_mode": "auto", "image_source": "build"}, &st); code != 200 ||
		st.ImageUpdateMode != model.UpdateModeAuto || st.ImageSource != model.ImageSourceBuild {
		t.Fatalf("put: %d %+v", code, st)
	}
	raw, _ := os.ReadFile(filepath.Join(cfg.Home, "config.json"))
	var file map[string]any
	json.Unmarshal(raw, &file)
	if file["image_update_mode"] != "auto" || file["image_source"] != "build" {
		t.Fatalf("config.json: %s", raw)
	}
	for _, bad := range []map[string]any{{"image_update_mode": "sometimes"}, {"image_source": "pull"}} {
		if code := do(t, "PUT", u+"/api/v1/settings", tok, bad, nil); code != 400 {
			t.Fatalf("%v = %d, want 400", bad, code)
		}
	}
	// Other settings keep the image keys.
	do(t, "PUT", u+"/api/v1/settings", tok, map[string]any{"node_name": "renamed", "image_update_mode": "off"}, &st)
	if st.ImageUpdateMode != model.UpdateModeOff || st.ImageSource != model.ImageSourceBuild {
		t.Fatalf("after another change: %+v", st)
	}
}

// One queue per process: the runner gets it, a runtime job makes updates
// wait, and Close cancels the jobs.
func TestJobQueue(t *testing.T) {
	nodes := fakeNodes(t)
	s := start(t, testConfig(t))
	q := nodes.last().jobs
	if q == nil || q != s.jobs {
		t.Fatal("the runner did not get the server's queue")
	}
	ctx := context.Background()
	if by, ok := s.jobs.RestartBlocker(); ok || s.engineBusy(ctx) != "" {
		t.Fatalf("busy without jobs: %+v", by)
	}
	j, _ := q.Enqueue(jobs.Spec{Kind: model.JobRuntime, Engine: "builtin", Target: "install", Heavy: true,
		Run: func(ctx context.Context, _ func(*model.Progress)) error { <-ctx.Done(); return ctx.Err() }})
	if by, ok := s.jobs.RestartBlocker(); !ok || by.ID != j.ID {
		t.Fatal("a runtime job does not make updates wait")
	}
	s.Close()
	if got, _ := q.Get(j.ID); got.State != model.JobCanceled {
		t.Fatalf("after Close: %+v", got)
	}
}

func TestNoUpdaterAndRelayHost(t *testing.T) {
	fakeNodes(t)
	s := start(t, testConfig(t))
	if code := do(t, "GET", s.LocalURL()+"/api/v1/updates", s.LocalToken(), nil, nil); code != 404 {
		t.Fatalf("without an updater = %d, want 404", code)
	}

	cfg := testConfig(t)
	cfg.RelayHost, cfg.RelayListen = true, anyPort
	cfg.Updates = &update.Config{Version: "v0.2.90", Plan: update.Plan{Method: model.UpdateMethodSelf, Kind: update.KindCLI}}
	h := start(t, cfg)
	var us model.UpdateStatus
	do(t, "GET", h.LocalURL()+"/api/v1/updates", h.LocalToken(), nil, &us)
	if us.State != model.UpdateIdle || us.Method != model.UpdateMethodSelf || us.Detail != update.RelayHostDetail {
		t.Fatalf("relay host status %+v", us)
	}
	if code := do(t, "POST", h.LocalURL()+"/api/v1/updates/apply", h.LocalToken(), nil, nil); code != 409 {
		t.Fatalf("relay host apply = %d", code)
	}
	// The relay listener does not serve the update endpoints.
	if code := do(t, "GET", "http://"+h.RelayAddr()+"/api/v1/updates", h.LocalToken(), nil, nil); code == 200 {
		t.Fatal("the relay listener serves /api/v1/updates")
	}
}

package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

// privateRepo is a GitHub repository with one release that answers 404 without its token.
type privateRepo struct {
	srv   *httptest.Server
	pub   ed25519.PublicKey
	token string
	files map[string][]byte // with SHA256SUMS and SHA256SUMS.sig

	mu      sync.Mutex
	refused []string // paths asked without the token
	auths   []string // Authorization headers seen
}

func newPrivateRepo(t *testing.T, version, asset string, archive []byte) *privateRepo {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive)
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + asset + "\n")
	sig := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sums)) + "\n")
	r := &privateRepo{pub: pub, token: "ghp_hub_only", files: map[string][]byte{asset: archive, "SHA256SUMS": sums, "SHA256SUMS.sig": sig}}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		auth := req.Header.Get("Authorization")
		r.mu.Lock()
		if auth != "" {
			r.auths = append(r.auths, auth)
		}
		if auth != "Bearer "+r.token {
			r.refused = append(r.refused, req.URL.Path)
		}
		r.mu.Unlock()
		if auth != "Bearer "+r.token {
			http.NotFound(w, req)
			return
		}
		var assets []map[string]string
		for name := range r.files {
			assets = append(assets, map[string]string{"name": name, "url": r.srv.URL + "/assets/" + name})
		}
		rel := map[string]any{"tag_name": "v" + version, "published_at": "2026-10-31T10:00:00Z", "assets": assets}
		switch p := req.URL.Path; {
		case p == "/repos/o/w/releases":
			json.NewEncoder(w).Encode([]any{rel})
		case p == "/repos/o/w/releases/tags/v"+version:
			json.NewEncoder(w).Encode(rel)
		case strings.HasPrefix(p, "/assets/"):
			b, ok := r.files[strings.TrimPrefix(p, "/assets/")]
			if !ok {
				http.NotFound(w, req)
				return
			}
			http.ServeContent(w, req, "", time.Time{}, bytes.NewReader(b))
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *privateRepo) source(st update.Settings) *update.Source {
	return &update.Source{API: r.srv.URL + "/repos/o/w", Token: st.Token, Keys: []ed25519.PublicKey{r.pub}}
}

// cliArchive is a release archive with a knoll script that prints its version.
func cliArchive(t *testing.T, version string) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	script := []byte("#!/bin/sh\necho 'knoll version v" + version + "'\n")
	if err := tw.WriteHeader(&tar.Header{Name: "knoll_" + version + "_test/knoll", Mode: 0o755, Size: int64(len(script)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	tw.Write(script)
	tw.Close()
	gz.Close()
	return b.Bytes()
}

// upgradableNodes are fake nodes whose Node API also has the update state
// and POST /api/v1/upgrade through the runner's Updater, as in nodeapi.
func upgradableNodes(t *testing.T) {
	fakeNodes(t)
	prev := startNode
	startNode = func(ctx context.Context, cfg NodeConfig) (http.Handler, io.Closer, error) {
		h, c, err := prev(ctx, cfg)
		if err != nil || cfg.Updater == nil {
			return h, c, err
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/upgrade":
				var req model.UpgradeRequest
				if r.ContentLength != 0 {
					json.NewDecoder(r.Body).Decode(&req)
				}
				res, err := cfg.Updater.Upgrade(r.Context(), req)
				var me *update.ManualError
				if errors.As(err, &me) {
					// As nodeapi: the refusal keeps manual_update and needs_token.
					writeNodeJSON(w, me.HTTPStatus(), model.ErrorBody{Error: me.ErrorDetail()})
					return
				}
				if err != nil {
					writeNodeError(w, err)
					return
				}
				writeNodeJSON(w, http.StatusAccepted, res)
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/node":
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)
				var info model.NodeInfo
				json.Unmarshal(rec.Body.Bytes(), &info)
				info.Version, info.Update = "0.2.90", cfg.Updater.NodeUpdate()
				writeNodeJSON(w, http.StatusOK, info)
			default:
				h.ServeHTTP(w, r)
			}
		}), c, nil
	}
	t.Cleanup(func() { startNode = prev })
}

func loginProfile(t *testing.T, s *Server, relayURL string) string {
	t.Helper()
	var lr model.ProfileLoginResponse
	if code, body := doHdr(t, "POST", s.LocalURL()+"/api/v1/profiles/login", s.LocalToken(), nil,
		model.ProfileLoginRequest{RelayURL: relayURL, Method: "password", Email: "owner@example.com", Password: "password123"}, &lr); code != 200 || lr.Profile == nil {
		t.Fatalf("profile login = %d %s", code, body)
	}
	return lr.Profile.Name
}

// A hub, a relay and a node in one process. The repository is private. Without
// any token the node refuses with needs_token. Once only the hub has a token, the
// node upgrades with the files that the hub downloads, checks and sends through
// the relay; the token stays on the hub.
func TestUpgradeNodeWithFilesFromHub(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake knoll is a shell script")
	}
	upgradableNodes(t)
	plan := update.Plan{Method: model.UpdateMethodSelf, Kind: update.KindCLI, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	asset := plan.Asset(update.Version{Minor: 2, Patch: 91})
	repo := newPrivateRepo(t, "0.2.91", asset, cliArchive(t, "0.2.91"))

	relayCfg := testConfig(t)
	relayCfg.RelayHost, relayCfg.RelayListen, relayCfg.NoRunner = true, anyPort, true
	relay := start(t, relayCfg)
	relayURL := "http://" + relay.RelayAddr()
	if code, body := doHdr(t, "POST", relayURL+"/api/v1/auth/signup", "", nil, model.Credentials{Email: "owner@example.com", Password: "password123", SetupCode: relay.RelaySetupCode()}, nil); code != 200 {
		t.Fatalf("signup = %d %s", code, body)
	}

	hubCfg := testConfig(t)
	hubCfg.NoRunner = true
	hubCfg.Updates = &update.Config{Version: "v0.2.91", Plan: plan, FirstCheck: time.Hour, NewSource: repo.source}
	hub := start(t, hubCfg)
	hu, htok := hub.LocalURL(), hub.LocalToken()
	loginProfile(t, hub, relayURL)

	target := filepath.Join(t.TempDir(), "knoll")
	if err := os.WriteFile(target, []byte("#!/bin/sh\necho 'knoll version v0.2.90'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	nodePlan := plan
	nodePlan.Target = target
	nodeCfg := testConfig(t)
	nodeCfg.Updates = &update.Config{Version: "v0.2.90", Plan: nodePlan, FirstCheck: time.Hour, NewSource: repo.source,
		StartUpdater: update.InProcess(nodeCfg.Home, update.UpdaterSys{})}
	node := start(t, nodeCfg)
	nu, ntok := node.LocalURL(), node.LocalToken()
	if code, body := doHdr(t, "POST", nu+"/api/v1/links", ntok, nil, model.LinkRequest{Profile: loginProfile(t, node, relayURL)}, nil); code != 200 {
		t.Fatalf("link = %d %s", code, body)
	}
	// The node's own check fails: it has no token.
	var us model.UpdateStatus
	if do(t, "POST", nu+"/api/v1/updates/check", ntok, nil, &us); !us.AuthRequired || us.Latest != "" {
		t.Fatalf("node check without a token: %+v", us)
	}

	var ref string
	waitFor(t, "the node online at the hub", func() bool {
		var ns []model.NodeSummary
		do(t, "GET", hu+"/api/v1/nodes", htok, nil, &ns)
		for _, n := range ns {
			if n.ID == node.nodeID && n.Online && n.Update != nil {
				ref = n.Ref
				return true
			}
		}
		return false
	})
	// The hub cannot read the releases either: the node refuses with needs_token.
	var eb model.ErrorBody
	code, body := doHdr(t, "POST", hu+"/api/v1/nodes/"+ref+"/api/v1/upgrade", htok, nil, nil, nil)
	json.Unmarshal([]byte(body), &eb)
	if code != 409 || eb.Error.Detail != model.DetailManualUpdate || !eb.Error.NeedsToken {
		t.Fatalf("upgrade without any token = %d %s", code, body)
	}
	// The hub gets its own token: the same upgrade uses the release files of the hub.
	if code := do(t, "PUT", hu+"/api/v1/settings", htok, map[string]any{"update_token": repo.token}, nil); code != 200 {
		t.Fatalf("hub token = %d", code)
	}
	var lr model.LatestReleases
	if code := do(t, "GET", hu+"/api/v1/updates/releases", htok, nil, &lr); code != 200 || lr.Stable != "0.2.91" || lr.Error != "" {
		t.Fatalf("hub releases = %d %+v", code, lr)
	}

	var res model.UpgradeResponse
	if code, body := doHdr(t, "POST", hu+"/api/v1/nodes/"+ref+"/api/v1/upgrade", htok, nil, nil, &res); code != 202 || res.Job == nil ||
		!slices.Equal(res.HubFiles, []string{"SHA256SUMS", "SHA256SUMS.sig", asset}) {
		t.Fatalf("upgrade = %d %s", code, body)
	}
	waitFor(t, "the install on the node", func() bool {
		var st model.UpdateStatus
		do(t, "GET", nu+"/api/v1/updates", ntok, nil, &st)
		return strings.HasPrefix(st.Detail, "Installed v0.2.91")
	})
	if out, err := exec.Command(target, "--version").Output(); err != nil || strings.TrimSpace(string(out)) != "knoll version v0.2.91" {
		t.Fatalf("installed %q %v", out, err)
	}
	repo.mu.Lock()
	refused, auths := slices.Clone(repo.refused), slices.Clone(repo.auths)
	repo.mu.Unlock()
	for _, p := range refused {
		if p != "/repos/o/w/releases" {
			t.Errorf("a request without the token: %s", p)
		}
	}
	for _, a := range auths {
		if a != "Bearer "+repo.token {
			t.Errorf("unexpected token %q", a)
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(nodeCfg.Home, "config.json")); bytes.Contains(raw, []byte(repo.token)) {
		t.Fatal("the hub's token reached the node")
	}
	if _, err := os.Stat(filepath.Join(hubCfg.Home, releaseFilesDir, "0.2.91", asset)); err != nil {
		t.Fatalf("the hub did not keep the checked file: %v", err)
	}
}

// relayHostSetup is a relay host with an updater that installs into its own target, a private repository
// that only answers with its token, an operator account, and a hub whose profile is that operator.
func relayHostSetup(t *testing.T) (repo *privateRepo, target, hu, htok, profile string, relayHome string) {
	t.Helper()
	upgradableNodes(t)
	plan := update.Plan{Method: model.UpdateMethodSelf, Kind: update.KindCLI, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	asset := plan.Asset(update.Version{Minor: 2, Patch: 91})
	repo = newPrivateRepo(t, "0.2.91", asset, cliArchive(t, "0.2.91"))
	target = filepath.Join(t.TempDir(), "knoll")
	if err := os.WriteFile(target, []byte("#!/bin/sh\necho 'knoll version v0.2.90'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	relayPlan := plan
	relayPlan.Target = target
	relayCfg := testConfig(t)
	relayCfg.RelayHost, relayCfg.RelayListen, relayCfg.NoRunner = true, anyPort, true
	relayCfg.Updates = &update.Config{Version: "v0.2.90", Plan: relayPlan, FirstCheck: time.Hour, NewSource: repo.source,
		StartUpdater: update.InProcess(relayCfg.Home, update.UpdaterSys{})}
	relay := start(t, relayCfg)
	relayURL := "http://" + relay.RelayAddr()
	if code, body := doHdr(t, "POST", relayURL+"/api/v1/auth/signup", "", nil, model.Credentials{Email: "owner@example.com", Password: "password123", SetupCode: relay.RelaySetupCode()}, nil); code != 200 {
		t.Fatalf("signup = %d %s", code, body)
	}
	hubCfg := testConfig(t)
	hubCfg.NoRunner = true
	hubCfg.Updates = &update.Config{Version: "v0.2.91", Plan: plan, FirstCheck: time.Hour, NewSource: repo.source}
	hub := start(t, hubCfg)
	hu, htok = hub.LocalURL(), hub.LocalToken()
	profile = loginProfile(t, hub, relayURL)
	return repo, target, hu, htok, profile, relayCfg.Home
}

func waitInstalled(t *testing.T, target string) {
	t.Helper()
	waitFor(t, "the install on the relay host", func() bool {
		out, err := exec.Command(target, "--version").Output()
		return err == nil && strings.TrimSpace(string(out)) == "knoll version v0.2.91"
	})
}

// The relay host runs the upgrade of a node: without a GitHub token for the private releases, and with a
// hub that cannot read them either, the operator gets the same needs_token refusal as for a node. Once the
// hub has its own token, the same upgrade uses the release files of the hub, and the token stays on the hub.
func TestRelayUpgradeNeedsTokenThenFilesFromHub(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake knoll is a shell script")
	}
	repo, target, hu, htok, profile, relayHome := relayHostSetup(t)
	upgrade := hu + "/api/v1/profiles/" + profile + "/relay/api/v1/admin/upgrade"

	var eb model.ErrorBody
	code, body := doHdr(t, "POST", upgrade, htok, nil, model.UpgradeRequest{Confirm: true}, nil)
	json.Unmarshal([]byte(body), &eb)
	if code != 409 || eb.Error.Detail != model.DetailManualUpdate || !eb.Error.NeedsToken || eb.Error.Command != "" {
		t.Fatalf("relay upgrade without any token = %d %s", code, body)
	}
	if code := do(t, "PUT", hu+"/api/v1/settings", htok, map[string]any{"update_token": repo.token}, nil); code != 200 {
		t.Fatalf("hub token = %d", code)
	}
	var res model.UpgradeResponse
	if code, body := doHdr(t, "POST", upgrade, htok, nil, model.UpgradeRequest{Confirm: true}, &res); code != 202 || res.Job == nil || len(res.HubFiles) < 3 {
		t.Fatalf("relay upgrade with the files of the hub = %d %s", code, body)
	}
	waitInstalled(t, target)
	if raw, _ := os.ReadFile(filepath.Join(relayHome, "config.json")); bytes.Contains(raw, []byte(repo.token)) {
		t.Fatal("the hub's token reached the relay host")
	}
}

package apiclient_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

func relayHub(t *testing.T) *apiclienttest.Hub {
	hub := apiclienttest.New(t, "")
	hub.AddUser("ann@example.com", "password1")
	hub.AddUser("bob@example.com", "password2")
	return hub
}

func TestPasswordLoginAndLogout(t *testing.T) {
	hub := relayHub(t)
	c := apiclient.New(hub.URL(), "")
	if _, err := c.Login(ctx(t), model.Credentials{Email: "ann@example.com", Password: "wrong"}); !apiclient.IsUnauthorized(err) {
		t.Fatalf("wrong password = %v", err)
	}
	s, err := c.Login(ctx(t), model.Credentials{Email: "ann@example.com", Password: "password1"})
	if err != nil {
		t.Fatal(err)
	}
	ac := apiclient.New(hub.URL(), s.Token)
	me, err := ac.Me(ctx(t))
	if err != nil || me.User == nil || me.User.Email != "ann@example.com" || me.Team == nil {
		t.Fatalf("me = %+v %v", me, err)
	}
	if err := ac.Logout(ctx(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := ac.Teams(ctx(t)); !apiclient.IsUnauthorized(err) {
		t.Fatalf("session works after logout: %v", err)
	}
}

func TestDeviceLoginPendingThenApproved(t *testing.T) {
	hub := relayHub(t)
	c := apiclient.New(hub.URL(), "")
	d, err := c.DeviceStart(ctx(t), model.DeviceAuthRequest{Client: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.DevicePoll(ctx(t), d.DeviceCode); apiclient.ErrorCode(err) != apiclient.CodeAuthorizationPending {
		t.Fatalf("first poll = %v, want pending", err)
	}
	go func() {
		time.Sleep(1200 * time.Millisecond)
		_ = hub.ApproveDevice(d.UserCode, "bob@example.com", true)
	}()
	start := time.Now()
	s, err := c.DeviceWait(ctx(t), d)
	if err != nil {
		t.Fatal(err)
	}
	if s.User.Email != "bob@example.com" || s.Token == "" {
		t.Fatalf("session = %+v", s)
	}
	if time.Since(start) < time.Second {
		t.Fatalf("DeviceWait did not wait the interval: %v", time.Since(start))
	}
	// A device code gives one session only.
	if _, err := c.DevicePoll(ctx(t), d.DeviceCode); err == nil {
		t.Fatal("device code reused")
	}
}

func TestDeviceLoginDeniedAndExpired(t *testing.T) {
	hub := relayHub(t)
	c := apiclient.New(hub.URL(), "")
	d, _ := c.DeviceStart(ctx(t), model.DeviceAuthRequest{})
	_ = hub.ApproveDevice(d.UserCode, "", false)
	if _, err := c.DeviceWait(ctx(t), d); !errors.Is(err, apiclient.ErrDeviceDenied) {
		t.Fatalf("denied = %v", err)
	}

	hub.SetDeviceTiming(1, 2, false)
	d, _ = c.DeviceStart(ctx(t), model.DeviceAuthRequest{})
	start := time.Now()
	if _, err := c.DeviceWait(ctx(t), d); !errors.Is(err, apiclient.ErrDeviceExpired) {
		t.Fatalf("expired = %v", err)
	}
	if el := time.Since(start); el > 4*time.Second {
		t.Fatalf("expiry took %v", el)
	}
}

func TestDeviceLoginSlowDown(t *testing.T) {
	hub := relayHub(t)
	hub.SetDeviceTiming(1, 600, true)
	c := apiclient.New(hub.URL(), "")
	d, _ := c.DeviceStart(ctx(t), model.DeviceAuthRequest{})
	// Announce a shorter interval than the relay enforces: the client must slow down, not fail.
	d.Interval = 0
	d.ExpiresIn = 600
	_, err := c.DevicePoll(ctx(t), d.DeviceCode)
	if apiclient.ErrorCode(err) != apiclient.CodeAuthorizationPending {
		t.Fatal(err)
	}
	if _, err := c.DevicePoll(ctx(t), d.DeviceCode); apiclient.ErrorCode(err) != apiclient.CodeSlowDown {
		t.Fatalf("fast poll = %v, want slow_down", err)
	}
	_ = hub.ApproveDevice(d.UserCode, "ann@example.com", true)
	cctx, cancel := context.WithTimeout(ctx(t), 20*time.Second)
	defer cancel()
	d.Interval = 1
	if s, err := c.DeviceWait(cctx, d); err != nil || s.User.Email != "ann@example.com" {
		t.Fatalf("after slow_down = %+v %v", s, err)
	}
}

func TestLoginTokenIsOneUse(t *testing.T) {
	hub := relayHub(t)
	ann := apiclient.New(hub.URL(), hub.Session("ann@example.com"))
	lt, err := ann.CreateLoginToken(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	c := apiclient.New(hub.URL(), "")
	s, err := c.TokenLogin(ctx(t), model.TokenLoginRequest{Token: lt.Token, Client: "other"})
	if err != nil || s.User.Email != "ann@example.com" {
		t.Fatalf("token login = %+v %v", s, err)
	}
	if _, err := c.TokenLogin(ctx(t), model.TokenLoginRequest{Token: lt.Token}); !apiclient.IsUnauthorized(err) {
		t.Fatalf("second use = %v", err)
	}
}

func TestTeamHeaderAndForbidden(t *testing.T) {
	hub := relayHub(t)
	ann := apiclient.New(hub.URL(), hub.Session("ann@example.com"))
	team, err := ann.CreateTeam(ctx(t), model.CreateTeamRequest{Name: "Ops", Slug: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	hub.AddMember(team.ID, "bob@example.com", model.RoleViewer)

	me, err := ann.WithTeam("ops").Me(ctx(t))
	if err != nil || me.Team == nil || me.Team.ID != team.ID {
		t.Fatalf("X-Knoll-Team ignored: %+v %v", me.Team, err)
	}
	bob := apiclient.New(hub.URL(), hub.Session("bob@example.com")).WithTeam("ops")
	_, err = bob.CreateRule(ctx(t), "ops", model.RuleRequest{Subject: "everyone", Resource: "nodes:*", Actions: []string{"view"}, Effect: "allow"})
	if !apiclient.IsForbidden(err) {
		t.Fatalf("viewer rule write = %v, want forbidden", err)
	}
	var apiErr *apiclient.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 403 || apiErr.Message == "" {
		t.Fatalf("forbidden error lost its message: %#v", err)
	}
	// Quota is a 403 too, with its own code.
	if _, err := ann.CreateInvite(ctx(t), "ops", model.InviteRequest{Email: "c@example.com", Role: model.RoleMember}); !apiclient.IsQuotaExceeded(err) {
		t.Fatalf("invite past max_members = %v", err)
	}
}

func writeProfiles(t *testing.T, home string, entries ...profiles.Entry) *profiles.Store {
	t.Helper()
	s, err := profiles.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := s.Put(e); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestResolveProfilesAndSwitching(t *testing.T) {
	relayA, relayB := relayHub(t), relayHub(t)
	relayA.AddNode(model.NodeSummary{ID: "na", Name: "a-node", Online: true})
	relayB.AddNode(model.NodeSummary{ID: "nb", Name: "b-node", Online: true})
	home := t.TempDir()
	store := writeProfiles(t, home,
		profiles.Entry{Profile: model.Profile{Name: "a", RelayURL: relayA.URL()}, Session: relayA.Session("ann@example.com")},
		profiles.Entry{Profile: model.Profile{Name: "b", RelayURL: relayB.URL()}, Session: relayB.Session("bob@example.com")},
	)
	t.Setenv("KNOLL_LISTEN", "")

	nodeOf := func(o apiclient.Options) string {
		t.Helper()
		tg, err := apiclient.Resolve(ctx(t), o)
		if err != nil {
			t.Fatal(err)
		}
		if tg.Kind != apiclient.TargetProfile {
			t.Fatalf("kind = %s", tg.Kind)
		}
		n, err := tg.Client.ResolveNode(ctx(t), "", apiclient.EffectOther)
		if err != nil {
			t.Fatal(err)
		}
		return n.Name
	}
	if got := nodeOf(apiclient.Options{Home: home}); got != "a-node" {
		t.Fatalf("current profile a: node %s", got)
	}
	if got := nodeOf(apiclient.Options{Home: home, Profile: "b"}); got != "b-node" {
		t.Fatalf("--profile b: node %s", got)
	}
	if err := store.Use("b"); err != nil {
		t.Fatal(err)
	}
	if got := nodeOf(apiclient.Options{Home: home}); got != "b-node" {
		t.Fatalf("after use b: node %s", got)
	}
	if _, err := apiclient.Resolve(ctx(t), apiclient.Options{Home: home, Profile: "zz"}); !errors.Is(err, profiles.ErrNotFound) {
		t.Fatalf("unknown profile = %v", err)
	}
	if _, err := apiclient.Resolve(ctx(t), apiclient.Options{Home: t.TempDir()}); !errors.Is(err, apiclient.ErrNoTarget) {
		t.Fatalf("empty home = %v", err)
	}
}

func TestResolvePrefersRunningLocalHubAndFilters(t *testing.T) {
	local := apiclienttest.New(t, "localtok")
	local.AddNode(model.NodeSummary{ID: "self", Ref: "self", Name: "laptop", Local: true, Online: true})
	local.AddNode(model.NodeSummary{ID: "n1", Ref: "a:t1:n1", Name: "box", Profile: "a", TeamID: "t1", Online: true})
	local.AddNode(model.NodeSummary{ID: "n1", Ref: "b:t9:n1", Name: "box", Profile: "b", TeamID: "t9", Online: true})
	local.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "dev"})
	home := t.TempDir()
	writeProfiles(t, home,
		profiles.Entry{Profile: model.Profile{Name: "a", RelayURL: "http://127.0.0.1:1"}, Session: "ws_a"},
		profiles.Entry{Profile: model.Profile{Name: "b", RelayURL: "http://127.0.0.1:1"}, Session: "ws_b"},
	)
	os.WriteFile(filepath.Join(home, "local-token"), []byte("localtok\n"), 0o600)
	t.Setenv("KNOLL_LISTEN", local.URL())

	tg, err := apiclient.Resolve(ctx(t), apiclient.Options{Home: home})
	if err != nil || tg.Kind != apiclient.TargetLocal {
		t.Fatalf("Resolve = %+v %v", tg, err)
	}
	if n, err := tg.Client.ResolveNode(ctx(t), "", apiclient.EffectOther); err != nil || n.Name != "laptop" {
		t.Fatalf("default node = %+v %v", n, err)
	}
	if _, err := tg.Client.ResolveNode(ctx(t), "n1", apiclient.EffectOther); !apiclient.IsBadRequest(err) {
		t.Fatalf("node id in two teams = %v, want a request for the ref", err)
	}
	n, err := tg.Client.ResolveNode(ctx(t), "b:t9:n1", apiclient.EffectOther)
	if err != nil || n.Profile != "b" {
		t.Fatalf("by ref = %+v %v", n, err)
	}

	tg, err = apiclient.Resolve(ctx(t), apiclient.Options{Home: home, Profile: "b"})
	if err != nil {
		t.Fatal(err)
	}
	nodes, _ := tg.Client.Nodes(ctx(t))
	if len(nodes) != 1 || nodes[0].Ref != "b:t9:n1" {
		t.Fatalf("--profile b on a local hub: %+v", nodes)
	}
	_, b, err := tg.Client.FindDen(ctx(t), "", "dev", apiclient.EffectOther)
	if err != nil || b.ID != "aaaaaaaaaaaa" {
		t.Fatalf("FindDen through ref = %+v %v", b, err)
	}
	if _, err := tg.RelayFor(&model.NodeSummary{ID: "self", Name: "laptop"}); !apiclient.IsBadRequest(err) {
		t.Fatalf("RelayFor an unlinked node = %v", err)
	}
	rc, err := tg.RelayFor(n)
	if err != nil || rc.Team() != "t9" || rc.Token() != "ws_b" {
		t.Fatalf("RelayFor = %v %v", rc, err)
	}
}

func TestNormalizeRelayURL(t *testing.T) {
	ok := map[string]string{
		"relay.example.com":           "https://relay.example.com",
		"https://relay.example.com/":  "https://relay.example.com",
		"http://127.0.0.1:17001":      "http://127.0.0.1:17001",
		"http://localhost:8080/base/": "http://localhost:8080/base",
		"https://x/%24%28id%29%20a/":  "https://x/%24%28id%29%20a", // the same URL, so not decoded
	}
	for in, want := range ok {
		if got, err := apiclient.NormalizeRelayURL(in, false); err != nil || got != want {
			t.Errorf("%q = %q %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "http://relay.example.com", "ftp://x", "https://x/?a=1"} {
		if _, err := apiclient.NormalizeRelayURL(in, false); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	if _, err := apiclient.NormalizeRelayURL("http://relay.example.com", true); err != nil {
		t.Errorf("insecure http refused: %v", err)
	}
}

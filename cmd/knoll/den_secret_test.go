package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

// teamHub is a hub with a node of team t1 and the secret db-password.
func teamHub(t *testing.T) *apiclienttest.Hub {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "box", TeamID: "t1", Online: true})
	hub.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Kind: model.KindShell, State: model.StateRunning})
	hub.AddDen("n1", model.Den{ID: "bbbbbbbbbbbb", Name: "desk", Kind: model.KindDesktop, State: model.StateRunning})
	hub.AddSecret("t1", "db-password", "s3cret-value")
	return hub
}

func TestDenSecretActions(t *testing.T) {
	hub := teamHub(t)
	for _, tc := range []struct {
		args []string
		want model.SecretUseRequest
		out  string
	}{
		{[]string{"dev", "--file"}, model.SecretUseRequest{Action: model.SecretUseFile, DeleteAfterSec: 600},
			`export DB_PASSWORD="$(cat /tmp/knoll-secret-db-password)"`},
		{[]string{"dev", "--file=/home/knoll/.pgpass", "--delete-after", "0"}, model.SecretUseRequest{Action: model.SecretUseFile, Path: "/home/knoll/.pgpass"},
			"The file stays until you delete it."},
		{[]string{"dev", "--file", "/tmp/db", "--delete-after", "1h"}, model.SecretUseRequest{Action: model.SecretUseFile, Path: "/tmp/db", DeleteAfterSec: 3600},
			"Mode 0600, owner knoll."},
		{[]string{"desk", "--clipboard"}, model.SecretUseRequest{Action: model.SecretUseClipboard, ClearAfterSec: 30},
			"In the den clipboard. Press Ctrl+V in the den."},
		{[]string{"desk", "--clipboard", "--clear-after", "0"}, model.SecretUseRequest{Action: model.SecretUseClipboard},
			"The clipboard keeps the value."},
		{[]string{"desk", "--type"}, model.SecretUseRequest{Action: model.SecretUseType}, "12 keys."},
	} {
		before := len(hub.SecretUses())
		args := append([]string{"secret", tc.args[0], "db-password"}, tc.args[1:]...)
		r := run(t, hub, "", args...)
		if r.err != nil || !strings.Contains(r.stdout, tc.out) || strings.Contains(r.stdout, "s3cret-value") {
			t.Errorf("%v: %v\n%s", tc.args, r.err, r.stdout)
			continue
		}
		tc.want.Secret = "db-password"
		if uses := hub.SecretUses(); len(uses) != before+1 || uses[before] != tc.want {
			t.Errorf("%v: request %+v, want %+v", tc.args, uses[before:], tc.want)
		}
	}

	r := run(t, hub, "", "secret", "dev", "db-password", "--file", "--json")
	var res model.SecretUseResult
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil || res.Path != "/tmp/knoll-secret-db-password" || res.DeleteAt == nil {
		t.Fatalf("json %q: %+v %v", r.stdout, res, err)
	}
}

func TestDenSecretRejects(t *testing.T) {
	hub := teamHub(t)
	for _, args := range [][]string{
		{"dev", "db-password"},
		{"desk", "db-password", "--clipboard", "--type"},
		{"dev", "db-password", "--file", "--clipboard"},
		{"dev", "db-password", "--file", "--clear-after", "1m"},
		{"desk", "db-password", "--clipboard", "--delete-after", "1m"},
		{"desk", "db-password", "--clipboard", "--clear-after", "2s"},
		{"dev", "db-password", "--file", "--delete-after", "25h"},
		{"dev", "db-password", "--file", "--delete-after", "-5s"},
		{"desk", "db-password", "/tmp/x", "--clipboard"},
		{"dev", "db-password", "/tmp/y", "--file=/tmp/x"},
		{"dev", "db-password", "--file=notes.txt"},
		{"dev"},
		{"dev", "db-password", "/tmp/x", "extra", "--file"},
	} {
		if r := run(t, hub, "", append([]string{"secret"}, args...)...); r.err == nil {
			t.Errorf("%v must fail", args)
		}
	}
	if uses := hub.SecretUses(); len(uses) != 0 {
		t.Fatalf("rejected calls must not reach the node: %+v", uses)
	}

	// The node answers: a shell den has no clipboard, a local den has no team secrets.
	if r := run(t, hub, "", "secret", "dev", "db-password", "--clipboard"); r.err == nil || !strings.Contains(r.err.Error(), "no display") {
		t.Fatalf("clipboard on a shell den: %v", r.err)
	}
	if r := run(t, newHub(t), "", "secret", "dev", "db-password", "--file"); r.err == nil || !strings.Contains(r.err.Error(), "This den is local.") {
		t.Fatalf("local den: %v", r.err)
	}
	hub.SetNodeVersion("n1", "0.2.11")
	if r := run(t, hub, "", "secret", "dev", "db-password", "--file"); r.err == nil || !strings.Contains(r.err.Error(), "needs Knoll 0.2.12 on the node") {
		t.Fatalf("old node: %v", r.err)
	}
}

func TestSecretEnvName(t *testing.T) {
	for in, want := range map[string]string{"db-password": "DB_PASSWORD", "tls.key": "TLS_KEY", "2fa": "_2FA", "api_token": "API_TOKEN"} {
		if got := secretEnvName(in); got != want {
			t.Errorf("secretEnvName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDenSecretTOTPValue(t *testing.T) {
	hub := teamHub(t)
	hub.AddTOTPSecret("t1", "gh-otp", "JBSWY3DPEHPK3PXP")
	r := run(t, hub, "", "secret", "desk", "gh-otp", "--clipboard")
	if r.err != nil || !strings.Contains(r.stdout, "Value: code, expires in") {
		t.Fatalf("otp clipboard: %v\n%s", r.err, r.stdout)
	}
	r = run(t, hub, "", "secret", "dev", "gh-otp", "--file", "--value", "secret")
	if r.err != nil || !strings.Contains(r.stdout, "Value: secret") {
		t.Fatalf("secret file: %v\n%s", r.err, r.stdout)
	}
	r = run(t, hub, "", "secret", "dev", "db-password", "--file", "--value", "secret")
	if r.err != nil || strings.Contains(r.stdout, "Value:") {
		t.Fatalf("plain secret: %v\n%s", r.err, r.stdout)
	}
	uses := hub.SecretUses()
	if len(uses) != 3 || uses[0].Value != "" || uses[1].Value != model.SecretValueSecret {
		t.Fatalf("requests = %+v", uses)
	}
	if r := run(t, hub, "", "secret", "dev", "gh-otp", "--file", "--value", "seed"); r.err == nil {
		t.Fatal("--value seed works")
	}
}

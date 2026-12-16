package main

import (
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

func TestNodeFolders(t *testing.T) {
	hub := newHub(t)
	def := apiclienttest.RecordDefaultFolder + " (default)\n"
	if r := runTree(t, hub, nodeCommand, "folders", "ls", "laptop"); r.err != nil || r.stdout != def {
		t.Fatalf("ls: %+v", r)
	}
	if r := runTree(t, hub, nodeCommand, "folders", "add", "laptop", "/data/videos/"); r.err != nil || r.stdout != def+"/data/videos\n" {
		t.Fatalf("add: %+v", r)
	}
	if r := runTree(t, hub, nodeCommand, "folders", "add", "laptop", "/data/videos"); r.err != nil || r.stdout != def+"/data/videos\n" {
		t.Fatalf("add twice: %+v", r)
	}
	r := runTree(t, hub, nodeCommand, "--json", "folders", "add", "laptop", "/srv/shots")
	if r.err != nil || !strings.Contains(r.stdout, `"allowed": [`) || !strings.Contains(r.stdout, `"/srv/shots"`) {
		t.Fatalf("add --json: %+v", r)
	}
	if r := runTree(t, hub, nodeCommand, "folders", "rm", "laptop", "/data/videos"); r.err != nil || r.stdout != def+"/srv/shots\n" {
		t.Fatalf("rm: %+v", r)
	}
	for args, want := range map[[2]string]string{
		{"rm", "/data/videos"}:                    "is not an allowed folder of node laptop",
		{"rm", apiclienttest.RecordDefaultFolder}: "the default folder is always allowed",
		{"add", "videos"}:                         "videos is not an absolute path",
	} {
		if r := runTree(t, hub, nodeCommand, "folders", args[0], "laptop", args[1]); r.err == nil || !strings.Contains(r.err.Error(), want) {
			t.Errorf("%v: %+v, want %q", args, r, want)
		}
	}
}

func TestNodeFoldersNeedManage(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	hub.AddUser("ann@example.com", "pw")
	hub.AddUser("mia@example.com", "pw")
	team := hub.AddTeam("acme", "ann@example.com")
	hub.AddMember(team, "mia@example.com", model.RoleMember)
	hub.AddNode(model.NodeSummary{ID: "n9", Name: "server", Online: true, TeamID: team})
	mia := hub.Session("mia@example.com")
	if r := runTree(t, hub, nodeCommand, "--token", mia, "folders", "ls", "server"); r.err != nil {
		t.Fatalf("member ls: %+v", r)
	}
	r := runTree(t, hub, nodeCommand, "--token", mia, "folders", "add", "server", "/data")
	if r.err == nil || !strings.Contains(r.err.Error(), "you may not manage this node") {
		t.Fatalf("member add: %+v", r)
	}
	if r := runTree(t, hub, nodeCommand, "--token", hub.Session("ann@example.com"), "folders", "add", "server", "/data"); r.err != nil {
		t.Fatalf("owner add: %+v", r)
	}
}

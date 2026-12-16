package mcp_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/hub"
	knollmcp "github.com/mburakdonmez/knoll/internal/mcp"
	"github.com/mburakdonmez/knoll/internal/model"
)

func TestDenEntranceTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	node := apiclienttest.New(t, "tok")
	node.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	node.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "db", Kind: model.KindShell, State: model.StateRunning})
	node.AddDen("n1", model.Den{ID: "bbbbbbbbbbbb", Name: "app", Kind: model.KindShell, State: model.StateRunning})
	h, err := hub.New(hub.Config{Backend: hubBackend{node}, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); h.Close() })
	ms := knollmcp.New(knollmcp.Static(apiclient.New(srv.URL, "x")))
	st, ct := sdk.NewInMemoryTransports()
	ss, err := ms.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	res := call(t, ctx, cs, "create_entrance", map[string]any{"kind": "den", "den": "db", "port": 5432, "listen_den": "app"})
	var e model.Entrance
	if res.IsError || json.Unmarshal([]byte(text(res)), &e) != nil || e.Ref != "n:n1:"+e.ID || e.ListenDen != "bbbbbbbbbbbb" ||
		e.Port != 5432 || e.Mode != model.ForwardEphemeral || e.CreatedBy != model.ForwardByMCP {
		t.Fatalf("create_entrance den: %s", text(res))
	}
	if reqs := node.EntranceRequests(); len(reqs) != 1 || !reqs[0].Hold {
		t.Fatalf("an ephemeral entrance must ask for a hold: %+v", reqs)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(node.HeldEntrances(), e.ID) {
		if time.Now().After(deadline) {
			t.Fatal("the MCP server must hold the entrance")
		}
		time.Sleep(10 * time.Millisecond)
	}

	res = call(t, ctx, cs, "create_entrance", map[string]any{"kind": "den", "den": "db", "port": 5432, "listen_den": "app", "listen_port": 5432})
	if !res.IsError || !strings.Contains(text(res), "Call create_entrance again with listen_port 5433") {
		t.Fatalf("a busy port must fail with a next step: %s", text(res))
	}
	res = call(t, ctx, cs, "create_entrance", map[string]any{"kind": "den", "den": "db", "port": 5432})
	if !res.IsError || !strings.Contains(text(res), "listen_den is required") {
		t.Fatalf("no listen den: %s", text(res))
	}
	res = call(t, ctx, cs, "create_entrance", map[string]any{"kind": "den", "den": "db", "port": 53, "protocol": "udp",
		"listen_den": "app", "persistent": true})
	var p model.Entrance
	if res.IsError || json.Unmarshal([]byte(text(res)), &p) != nil || p.Mode != model.ForwardPersistent || p.Protocol != model.PortProtocolUDP {
		t.Fatalf("persistent udp: %s", text(res))
	}

	res = call(t, ctx, cs, "list_forwards", map[string]any{"kind": "den"})
	var list model.EntranceList
	if res.IsError || json.Unmarshal([]byte(text(res)), &list) != nil || len(list.Entrances) != 2 {
		t.Fatalf("list_forwards: %s", text(res))
	}
	res = call(t, ctx, cs, "stop_forward", map[string]any{"id": p.Ref})
	if res.IsError || !strings.Contains(text(res), `"state": "stopped"`) {
		t.Fatalf("stop_forward: %s", text(res))
	}
	for _, ref := range []string{e.Ref, p.Ref} {
		if res := call(t, ctx, cs, "remove_forward", map[string]any{"id": ref}); res.IsError {
			t.Fatalf("remove_forward %s: %s", ref, text(res))
		}
	}
	if es := node.Entrances("n1"); len(es) != 0 {
		t.Fatalf("remove_forward must remove the entrances: %+v", es)
	}
}

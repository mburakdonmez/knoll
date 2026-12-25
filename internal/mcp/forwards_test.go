package mcp_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/hub"
	knollmcp "github.com/mburakdonmez/knoll/internal/mcp"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

// hubBackend is a local hub whose local node is node n1 of a fake hub.
type hubBackend struct{ node *apiclienttest.Hub }

func (b hubBackend) Settings() model.Settings { return model.Settings{} }
func (b hubBackend) UpdateSettings(context.Context, model.Settings) (model.Settings, error) {
	return model.Settings{}, nil
}
func (b hubBackend) LocalNode() (string, http.Handler)        { return "n1", b.node.NodeAPI("n1") }
func (b hubBackend) Links() []model.NodeLink                  { return nil }
func (b hubBackend) HostTeam(context.Context) *model.HostTeam { return nil }
func (b hubBackend) LinkOn(context.Context, profiles.Entry, string) (string, hub.LinkProof) {
	return "", hub.NoProof
}
func (b hubBackend) HostLink(context.Context, profiles.Entry) (string, string) { return "", "" }
func (b hubBackend) CreateLink(context.Context, model.LinkRequest) (model.NodeLink, error) {
	return model.NodeLink{}, nil
}
func (b hubBackend) SetLinkURL(context.Context, string, string) (model.NodeLink, error) {
	return model.NodeLink{}, nil
}
func (b hubBackend) LostLinks(context.Context) ([]model.LostLink, error) { return nil, nil }
func (b hubBackend) MoveLinkDens(context.Context, string, model.MoveDensRequest) (int, error) {
	return 0, nil
}
func (b hubBackend) DeleteLink(context.Context, string, []string) error         { return nil }
func (b hubBackend) DeleteProfileLinks(context.Context, string, []string) error { return nil }
func (b hubBackend) Updater() hub.Updater                                       { return nil }
func (b hubBackend) Releases() hub.Releases                                     { return nil }
func (b hubBackend) OpenLocalPort(ctx context.Context, den string, port int) (forward.Conn, error) {
	return apiclient.New(b.node.URL(), b.node.Token).DialPort(ctx, "n1", den, port)
}
func (b hubBackend) OpenLocalUDP(ctx context.Context, den string, port, idleSec int) (forward.DatagramConn, error) {
	return apiclient.New(b.node.URL(), b.node.Token).DialUDP(ctx, "n1", den, port, idleSec)
}

func TestForwardTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	node := apiclienttest.New(t, "tok")
	node.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	node.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Kind: model.KindShell, State: model.StateRunning})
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

	res := call(t, ctx, cs, "forward_port", map[string]any{"den": "dev", "port": 5432})
	var f model.Forward
	if res.IsError || json.Unmarshal([]byte(text(res)), &f) != nil || f.State != model.ForwardListening || f.CreatedBy != model.ForwardByMCP ||
		f.OwnerPID != os.Getpid() || f.Mode != model.ForwardEphemeral || f.LocalPort == 0 {
		t.Fatalf("forward_port: %s", text(res))
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort(f.Bind, strconv.Itoa(f.LocalPort)), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()

	res = call(t, ctx, cs, "forward_port", map[string]any{"den": "dev", "port": 5432, "local_port": f.LocalPort})
	if !res.IsError || !strings.Contains(text(res), "Call forward_port again with local_port") {
		t.Fatalf("a busy local port must fail with a next step: %s", text(res))
	}

	res = call(t, ctx, cs, "forward_port", map[string]any{"den": "dev", "port": 8080, "persistent": true})
	var p model.Forward
	if res.IsError || json.Unmarshal([]byte(text(res)), &p) != nil || p.Mode != model.ForwardPersistent || p.OwnerPID != 0 {
		t.Fatalf("persistent forward_port: %s", text(res))
	}

	res = call(t, ctx, cs, "list_forwards", map[string]any{})
	var list model.EntranceList
	if res.IsError || json.Unmarshal([]byte(text(res)), &list) != nil || len(list.Entrances) != 2 || list.Errors == nil {
		t.Fatalf("list_forwards: %s", text(res))
	}
	res = call(t, ctx, cs, "list_forwards", map[string]any{"kind": "machine", "protocol": "udp"})
	if res.IsError || json.Unmarshal([]byte(text(res)), &list) != nil || len(list.Entrances) != 0 {
		t.Fatalf("list_forwards udp: %s", text(res))
	}
	res = call(t, ctx, cs, "list_ports", map[string]any{"den": "dev"})
	var ports struct {
		Entrances []model.Entrance `json:"entrances"`
	}
	if res.IsError || json.Unmarshal([]byte(text(res)), &ports) != nil || len(ports.Entrances) != 2 {
		t.Fatalf("list_ports must show the forwards: %s", text(res))
	}

	res = call(t, ctx, cs, "stop_forward", map[string]any{"id": p.ID})
	if res.IsError || !strings.Contains(text(res), `"state": "stopped"`) {
		t.Fatalf("stop_forward: %s", text(res))
	}
	res = call(t, ctx, cs, "remove_forward", map[string]any{"id": f.ID})
	if res.IsError {
		t.Fatalf("remove_forward: %s", text(res))
	}
	res = call(t, ctx, cs, "list_forwards", map[string]any{"den": "dev"})
	if res.IsError || json.Unmarshal([]byte(text(res)), &list) != nil || len(list.Entrances) != 1 || list.Entrances[0].ID != p.ID {
		t.Fatalf("list_forwards after remove: %s", text(res))
	}
}

func TestForwardToolsNeedLocalHub(t *testing.T) {
	_, cs, ctx := setup(t)
	res := call(t, ctx, cs, "forward_port", map[string]any{"den": "box", "port": 5432})
	if !res.IsError || !strings.Contains(text(res), "open_port_url") {
		t.Fatalf("forward_port without a local hub: %s", text(res))
	}
}

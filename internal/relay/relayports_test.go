package relay

import (
	"context"
	"database/sql"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// freePortRange finds n consecutive ports in 18000-18999 that are free for TCP and UDP on 127.0.0.1.
// The range is below the ephemeral ports of macOS, Linux and Windows: no other connection takes one.
func freePortRange(t *testing.T, n int) (int, int) {
	t.Helper()
	span := 1000 - n + 1
	start := rand.IntN(span)
	for i := range span {
		lo := 18000 + (start+i)%span
		ok := true
		for p := lo; p < lo+n && ok; p++ {
			addr := "127.0.0.1:" + strconv.Itoa(p)
			l, err := net.Listen("tcp", addr)
			if err != nil {
				ok = false
				break
			}
			pc, err := net.ListenPacket("udp", addr)
			l.Close()
			if err != nil {
				ok = false
				break
			}
			pc.Close()
		}
		if ok {
			return lo, lo + n - 1
		}
	}
	t.Fatalf("no %d free ports in 18000-18999", n)
	return 0, 0
}

// portEnv is a relay with a relay port range, a team with an owner, a
// member and a manager, a node with every feature, and a den of the owner.
type portEnv struct {
	tr              *testRelay
	owner, mem, mgr model.Session
	team            model.Team
	node            *fakeNode
	den             string
	lo, hi          int
}

func newPortEnv(t *testing.T, n int) *portEnv {
	lo, hi := freePortRange(t, n)
	tr := newTestRelay(t, Config{RelayPorts: strconv.Itoa(lo) + "-" + strconv.Itoa(hi), RelayPortsHost: "127.0.0.1"})
	env := &portEnv{tr: tr, lo: lo, hi: hi}
	env.owner = tr.signup("owner@example.com")
	env.team = tr.firstTeam(env.owner.Token)
	env.mem = tr.join(env.owner.Token, env.team.ID, "mem@example.com", model.RoleMember)
	env.mgr = tr.join(env.owner.Token, env.team.ID, "mgr@example.com", model.RoleMember)
	env.node = tr.onlineNodeWith(env.owner.Token, env.team.ID, "n1", model.NodeFeatures())
	var b model.Den
	if code := tr.call("POST", "/api/v1/nodes/n1/api/v1/dens", env.owner.Token, model.CreateDenRequest{Name: "dns", Kind: model.KindShell}, &b); code != 201 {
		t.Fatalf("create den = %d", code)
	}
	env.den = b.ID
	return env
}

func (env *portEnv) setModes(modes ...string) {
	env.tr.t.Helper()
	if code := env.tr.call("PATCH", "/api/v1/admin/entrances", env.owner.Token, model.EntranceSettingsRequest{Modes: &modes}, nil); code != 200 {
		env.tr.t.Fatalf("set modes = %d", code)
	}
}

// create posts req as token; it fails the test unless the answer is want.
func (env *portEnv) create(token string, req model.EntranceRequest, want int) (model.Entrance, model.ErrorBody) {
	env.tr.t.Helper()
	req.Node, req.Den = "n1", env.den
	if req.Mode == "" {
		req.Mode = model.ForwardPersistent
	}
	if req.RemotePort == 0 {
		req.RemotePort = 53
	}
	var e model.Entrance
	var eb model.ErrorBody
	out := any(&e)
	if want >= 300 {
		out = &eb
	}
	if code := env.tr.call("POST", "/api/v1/teams/"+env.team.ID+"/entrances", token, req, out); code != want {
		env.tr.t.Fatalf("create %+v = %d %+v, want %d", req, code, eb, want)
	}
	return e, eb
}

func (env *portEnv) patch(id string, p model.EntrancePatch) model.Entrance {
	env.tr.t.Helper()
	var e model.Entrance
	if code := env.tr.call("PATCH", "/api/v1/teams/"+env.team.ID+"/entrances/"+id, env.owner.Token, p, &e); code != 200 {
		env.tr.t.Fatalf("patch %s = %d", id, code)
	}
	return e
}

func relayPortReq(proto string, port int) model.EntranceRequest {
	return model.EntranceRequest{Kind: model.EntranceRelayPort, Protocol: proto, Port: port, Confirm: "dns"}
}

// echoTCP sends msg through a TCP relay port and returns the answer, or
// an error when the relay closes the connection.
func echoTCP(port int, msg string) (string, error) {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 2*time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write([]byte(msg)); err != nil {
		return "", err
	}
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(c, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

func echoUDP(port int, msg string) (string, error) {
	c, err := net.Dial("udp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return "", err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write([]byte(msg)); err != nil {
		return "", err
	}
	buf := make([]byte, 2048)
	n, err := c.Read(buf)
	return string(buf[:n]), err
}

func TestRelayPortTCPAndUDP(t *testing.T) {
	env := newPortEnv(t, 3)
	// The operator turned port off (the default).
	if _, eb := env.create(env.owner.Token, relayPortReq("tcp", 0), 403); eb.Error.Detail != model.DetailModeOff {
		t.Fatalf("mode off = %+v", eb)
	}
	env.setModes(model.EntranceModePort, model.EntranceModeTeam, model.EntranceModeConnect)
	// expose.port needs a rule, or a manager (D2b): a member has forward on the owner's den only by a rule.
	env.tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + env.team.ID + "/rules", token: env.owner.Token,
		in: model.RuleRequest{Subject: "user:" + env.mem.User.ID, Resource: "dens:*", Actions: []string{"forward"}, Effect: "allow"}})
	if _, eb := env.create(env.mem.Token, relayPortReq("tcp", 0), 403); eb.Error.Permission != model.ActionExposePort {
		t.Fatalf("member without expose.port = %+v", eb)
	}
	noConfirm := relayPortReq("tcp", 0)
	noConfirm.Confirm = ""
	env.create(env.owner.Token, noConfirm, 400)
	team := relayPortReq("tcp", 0)
	team.Access = &model.EntranceAccess{Who: model.AccessTeam}
	env.create(env.owner.Token, team, 400)
	env.create(env.owner.Token, relayPortReq("tcp", env.hi+1), 400)

	tcp, _ := env.create(env.owner.Token, relayPortReq("tcp", 0), 201)
	if tcp.Port != env.lo || tcp.Name != "port-"+strconv.Itoa(env.lo) || tcp.Access.Who != model.AccessPublic || tcp.State != model.ForwardListening ||
		tcp.URL != "tcp://127.0.0.1:"+strconv.Itoa(env.lo) || tcp.IdleTimeoutSec != relayTCPIdle {
		t.Fatalf("tcp relay port = %+v", tcp)
	}
	if got, err := echoTCP(tcp.Port, "hello tcp"); err != nil || got != "hello tcp" {
		t.Fatalf("tcp echo = %q %v", got, err)
	}
	if _, eb := env.create(env.owner.Token, relayPortReq("udp", env.lo), 409); eb.Error.Detail != model.DetailPortInUse || eb.Error.SuggestedPort != env.lo+1 {
		t.Fatalf("port in use = %+v", eb)
	}
	udp, _ := env.create(env.owner.Token, relayPortReq("udp", env.lo+1), 201)
	if got, err := echoUDP(udp.Port, "hello udp"); err != nil || got != "hello udp" {
		t.Fatalf("udp echo = %q %v", got, err)
	}
	env.node.mu.Lock()
	tunnels := strings.Join(env.node.tunnels, "\n")
	env.node.mu.Unlock()
	if !strings.Contains(tunnels, "/ports/53/tunnel?idle=3600 user="+env.owner.User.ID) || !strings.Contains(tunnels, "/ports/53/udp?idle=60 user="+env.owner.User.ID) {
		t.Fatalf("node tunnels = %s", tunnels)
	}
	third, _ := env.create(env.owner.Token, relayPortReq("tcp", 0), 201)
	if third.Port != env.hi {
		t.Fatalf("third port = %d", third.Port)
	}
	if _, eb := env.create(env.owner.Token, relayPortReq("tcp", 0), 409); eb.Error.Detail != model.DetailRangeFull {
		t.Fatalf("range full = %+v", eb)
	}

	// The IP allow list drops other addresses.
	env.patch(tcp.ID, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessPublic, AllowIPs: []string{"10.0.0.0/8"}}})
	if got, err := echoTCP(tcp.Port, "x"); err == nil {
		t.Fatalf("not allowed address got %q", got)
	}
	env.patch(udp.ID, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessPublic, AllowIPs: []string{"10.0.0.0/8"}}})
	if got, err := echoUDP(udp.Port, "y"); err == nil {
		t.Fatalf("not allowed UDP address got %q", got)
	}

	// The expiry stops the listener.
	exp := env.tr.clock.now().Add(200 * time.Millisecond)
	e := env.patch(third.ID, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessPublic, ExpiresAt: &exp}})
	if e.State != model.ForwardListening {
		t.Fatalf("before expiry = %+v", e)
	}
	waitFor(t, "expired relay port closes", func() bool {
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(third.Port), time.Second)
		if err == nil {
			c.Close()
		}
		return err != nil
	})
	// Stop and delete free the port.
	env.patch(tcp.ID, model.EntrancePatch{Running: new(false)})
	if _, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(tcp.Port), time.Second); err == nil {
		t.Fatal("stopped relay port accepts")
	}
	env.tr.want(204, "", req{method: "DELETE", path: "/api/v1/teams/" + env.team.ID + "/entrances/" + tcp.ID, token: env.owner.Token})
	again, _ := env.create(env.owner.Token, relayPortReq("tcp", 0), 201)
	if again.Port != env.lo {
		t.Fatalf("port after delete = %d", again.Port)
	}
}

// TestRelayPortRestart: a stored relay port listens again after a relay restart.
func TestRelayPortRestart(t *testing.T) {
	env := newPortEnv(t, 1)
	env.setModes(model.EntranceModePort)
	e, _ := env.create(env.owner.Token, relayPortReq("tcp", 0), 201)
	home := env.tr.rl.cfg.Home
	env.tr.rl.Close()
	tr := newTestRelay(t, Config{Home: home, RelayPorts: strconv.Itoa(env.lo) + "-" + strconv.Itoa(env.hi), RelayPortsHost: "127.0.0.1"})
	waitFor(t, "relay port listens after restart", func() bool {
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(e.Port), time.Second)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	tr.rl.Close()
}

func dialConnect(t *testing.T, env *portEnv, token, name string) (*websocket.Conn, int) {
	t.Helper()
	u := "ws" + strings.TrimPrefix(env.tr.srv.URL, "http") + "/api/v1/teams/" + env.team.ID + "/entrances/" + name + "/connect"
	c, resp, err := websocket.Dial(context.Background(), u, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if err != nil {
		if resp == nil {
			t.Fatal(err)
		}
		return nil, resp.StatusCode
	}
	return c, http.StatusSwitchingProtocols
}

func TestConnectWebSocket(t *testing.T) {
	env := newPortEnv(t, 1)
	db, _ := env.create(env.owner.Token, model.EntranceRequest{Kind: model.EntranceConnect, Name: "db", RemotePort: 5432}, 201)
	if db.URL != "knoll connect "+env.team.Slug+"/db" || db.Access.Who != model.AccessTeam {
		t.Fatalf("connect entrance = %+v", db)
	}
	env.create(env.owner.Token, model.EntranceRequest{Kind: model.EntranceConnect, Name: "pub", Access: &model.EntranceAccess{Who: model.AccessPublic}}, 400)

	// A team member (no rule) connects: D3.
	c, code := dialConnect(t, env, env.mem.Token, "db")
	if code != 101 {
		t.Fatalf("member connect = %d", code)
	}
	ctx := context.Background()
	c.Write(ctx, websocket.MessageBinary, []byte("ping"))
	if typ, data, err := c.Read(ctx); err != nil || typ != websocket.MessageBinary || string(data) != "ping" {
		t.Fatalf("echo = %v %q %v", typ, data, err)
	}
	c.Close(websocket.StatusNormalClosure, "")

	// Not a member of the team.
	stranger := env.tr.signup("stranger@example.com")
	if _, code := dialConnect(t, env, stranger.Token, "db"); code != 404 {
		t.Fatalf("stranger = %d", code)
	}
	// A deny rule on connect.
	var rule model.Rule
	env.tr.call("POST", "/api/v1/teams/"+env.team.ID+"/rules", env.owner.Token,
		model.RuleRequest{Subject: "user:" + env.mem.User.ID, Resource: "dens:*", Actions: []string{"connect"}, Effect: "deny"}, &rule)
	if _, code := dialConnect(t, env, env.mem.Token, "db"); code != 403 {
		t.Fatalf("denied member = %d", code)
	}
	env.tr.want(204, "", req{method: "DELETE", path: "/api/v1/teams/" + env.team.ID + "/rules/" + rule.ID, token: env.owner.Token})
	// Who users: only mgr.
	env.patch(db.ID, model.EntrancePatch{Access: &model.EntranceAccess{Who: model.AccessUsers, Users: []string{"mgr@example.com"}}})
	if _, code := dialConnect(t, env, env.mem.Token, "db"); code != 403 {
		t.Fatalf("member not in users = %d", code)
	}
	c, code = dialConnect(t, env, env.mgr.Token, "db")
	if code != 101 {
		t.Fatalf("named user = %d", code)
	}
	c.CloseNow()
	if _, code := dialConnect(t, env, env.mem.Token, "nope"); code != 404 {
		t.Fatalf("unknown name = %d", code)
	}

	// UDP through apiclient: one message is one datagram.
	env.create(env.owner.Token, model.EntranceRequest{Kind: model.EntranceConnect, Name: "dns", Protocol: "udp"}, 201)
	cl := apiclient.New(env.tr.srv.URL, env.mem.Token)
	u, err := cl.DialConnectUDP(ctx, env.team.Slug, "dns")
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	u.WriteDatagram([]byte("q1"))
	buf := make([]byte, apiclient.MaxDatagram)
	if n, err := u.ReadDatagram(buf); err != nil || string(buf[:n]) != "q1" {
		t.Fatalf("udp connect = %q %v", buf[:n], err)
	}
	if e, err := cl.ConnectEntrance(ctx, env.team.Slug, "dns"); err != nil || e.Protocol != "udp" {
		t.Fatalf("ConnectEntrance = %+v %v", e, err)
	}
}

// TestMigrateSchema9 opens a schema 7 relay.db: the step adds teams.entrance_limits.
func TestMigrateSchema9(t *testing.T) {
	home := t.TempDir()
	tr := newTestRelay(t, Config{Home: home})
	a := tr.signup("alice@example.com")
	tr.rl.Close()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(home, "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`ALTER TABLE teams DROP COLUMN entrance_limits`, `PRAGMA user_version = 7`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	tr = newTestRelay(t, Config{Home: home})
	var version, cols int
	tr.rl.store.db.QueryRow(`PRAGMA user_version`).Scan(&version)
	tr.rl.store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('teams') WHERE name = 'entrance_limits'`).Scan(&cols)
	if version != schemaVersion || cols != 1 {
		t.Fatalf("version %d, entrance_limits columns %d", version, cols)
	}
	team := tr.firstTeam(a.Token)
	if _, ok, err := tr.rl.store.teamEntranceLimits(context.Background(), team.ID); ok || err != nil {
		t.Fatalf("limits after migration: %v %v", ok, err)
	}
}

// TestMigrateSchema10 opens a schema 9 relay.db: the step adds entrances.quick, 0 for every route.
func TestMigrateSchema10(t *testing.T) {
	home := t.TempDir()
	tr := newTestRelay(t, Config{Home: home})
	tr.signup("alice@example.com")
	tr.rl.Close()
	// The second pass is a database at 9 that has the column: the step is idempotent.
	for _, steps := range [][]string{{`ALTER TABLE entrances DROP COLUMN quick`, `PRAGMA user_version = 9`}, {`PRAGMA user_version = 9`}} {
		db, err := sql.Open("sqlite", "file:"+filepath.Join(home, "relay.db"))
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range steps {
			if _, err := db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		db.Close()
		tr = newTestRelay(t, Config{Home: home})
		var version, cols int
		tr.rl.store.db.QueryRow(`PRAGMA user_version`).Scan(&version)
		tr.rl.store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('entrances') WHERE name = 'quick'`).Scan(&cols)
		if version != schemaVersion || cols != 1 {
			t.Fatalf("%v: version %d, quick columns %d", steps, version, cols)
		}
		tr.rl.Close()
	}
}

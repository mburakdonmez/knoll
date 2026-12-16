package relay

import (
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// streamApp is a TCP app that sends zeros to every connection until it closes.
func streamApp(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 32<<10)
				for {
					if _, err := c.Write(buf); err != nil {
						return
					}
				}
			}()
		}
	}()
	return ln.Addr().String()
}

func (env *portEnv) setLimits(l model.EntranceLimits) {
	env.tr.t.Helper()
	var s model.EntranceSettings
	if code := env.tr.call("PATCH", "/api/v1/admin/entrances", env.owner.Token, model.EntranceSettingsRequest{Limits: &l}, &s); code != 200 || s.Limits != l {
		env.tr.t.Fatalf("set limits = %d %+v", code, s)
	}
}

func TestEntranceLimits(t *testing.T) {
	t.Run("bandwidth", func(t *testing.T) {
		env := newPortEnv(t, 1)
		env.setModes(model.EntranceModePort)
		const bps = 512 << 10
		env.setLimits(model.EntranceLimits{BandwidthBps: bps})
		env.node.mu.Lock()
		env.node.app = streamApp(t)
		env.node.mu.Unlock()
		e, _ := env.create(env.owner.Token, relayPortReq("tcp", 0), 201)
		c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(e.Port))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		count := func(d time.Duration) int64 {
			var n int64
			buf := make([]byte, 64<<10)
			end := time.Now().Add(d)
			for time.Now().Before(end) {
				c.SetReadDeadline(end)
				k, err := c.Read(buf)
				n += int64(k)
				if err != nil {
					break
				}
			}
			return n
		}
		count(time.Second) // the burst and the socket buffers
		got := count(2 * time.Second)
		rate := float64(got) / 2
		t.Logf("limited rate %.0f B/s (limit %d B/s)", rate, bps)
		if rate < 0.9*bps || rate > 1.1*bps {
			t.Fatalf("rate %.0f B/s, want %d ±10 %%", rate, bps)
		}
		var list model.EntranceList
		env.tr.call("GET", "/api/v1/teams/"+env.team.ID+"/entrances", env.owner.Token, nil, &list)
		if len(list.Entrances) != 1 || list.Entrances[0].BytesOut < got {
			t.Fatalf("entrances = %+v", list.Entrances)
		}
	})

	t.Run("connections", func(t *testing.T) {
		env := newPortEnv(t, 1)
		env.setModes(model.EntranceModePort)
		env.setLimits(model.EntranceLimits{Connections: 1})
		env.node.mu.Lock()
		env.node.app = streamApp(t)
		env.node.mu.Unlock()
		e, _ := env.create(env.owner.Token, relayPortReq("tcp", 0), 201)
		first, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(e.Port))
		if err != nil {
			t.Fatal(err)
		}
		defer first.Close()
		if _, err := io.ReadFull(first, make([]byte, 1024)); err != nil {
			t.Fatalf("first connection: %v", err)
		}
		second, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(e.Port))
		if err != nil {
			t.Fatal(err)
		}
		defer second.Close()
		second.SetReadDeadline(time.Now().Add(3 * time.Second))
		if n, err := second.Read(make([]byte, 1)); err == nil || n > 0 {
			t.Fatal("the connection over the limit got data")
		}
		var got model.Entrance
		env.tr.call("GET", "/api/v1/teams/"+env.team.ID+"/entrances/"+e.ID, env.owner.Token, nil, &got)
		if got.Limit == nil || got.Limit.Kind != limitConnections || got.Limit.Count != 1 {
			t.Fatalf("limit = %+v", got.Limit)
		}
		first.Close()
		waitFor(t, "slot free", func() bool {
			c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(e.Port))
			if err != nil {
				return false
			}
			defer c.Close()
			c.SetReadDeadline(time.Now().Add(time.Second))
			_, err = c.Read(make([]byte, 1))
			return err == nil
		})
	})

	t.Run("requests", func(t *testing.T) {
		env := newRouteEnv(t)
		tr := env.tr
		modes := []string{model.EntranceModePublic, model.EntranceModeTeam}
		tr.call("PATCH", "/api/v1/admin/entrances", env.owner.Token, model.EntranceSettingsRequest{Modes: &modes, Limits: &model.EntranceLimits{RequestsPerMin: 1}}, nil)
		pub := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "pub", Access: &model.EntranceAccess{Who: model.AccessPublic}, Confirm: "shop"}, 201)
		team := env.create(env.owner.Token, model.EntranceRequest{Den: env.shop, Name: "team"}, 201)
		b := newBrowser(t)
		if code, _, _ := b.get(pub.URL); code != 200 {
			t.Fatalf("first request = %d", code)
		}
		code, _, h := b.get(pub.URL)
		if code != 429 || h.Get("Retry-After") == "" {
			t.Fatalf("over the limit = %d %v", code, h)
		}
		// The team override wins over the default.
		tr.want(200, "", req{method: "PATCH", path: "/api/v1/admin/teams/" + env.team.ID, token: env.owner.Token,
			in: map[string]any{"entrance_limits": model.EntranceLimits{RequestsPerMin: 3}}})
		var at model.AdminTeam
		tr.call("PATCH", "/api/v1/admin/teams/"+env.team.ID, env.owner.Token, map[string]any{"name": "renamed"}, &at)
		if at.Name != "renamed" || at.EntranceLimits == nil || at.EntranceLimits.RequestsPerMin != 3 {
			t.Fatalf("admin team = %+v", at)
		}
		for i := range 3 {
			if code, _, _ := b.get(pub.URL); code != 200 {
				t.Fatalf("override request %d = %d", i, code)
			}
		}
		if code, _, _ := b.get(pub.URL); code != 429 {
			t.Fatalf("over the override = %d", code)
		}
		var got model.Entrance
		tr.call("GET", "/api/v1/teams/"+env.team.ID+"/entrances/"+pub.ID, env.owner.Token, nil, &got)
		if got.Limit == nil || got.Limit.Kind != limitRequests || got.Limit.Count != 2 {
			t.Fatalf("limit = %+v", got.Limit)
		}
		// null clears the override: the default (1) applies again.
		tr.want(200, "", req{method: "PATCH", path: "/api/v1/admin/teams/" + env.team.ID, token: env.owner.Token, in: map[string]any{"entrance_limits": nil}})
		tr.call("GET", "/api/v1/admin/teams", env.owner.Token, nil, nil)
		// Team entrances are not limited.
		env.login(b, env.owner.Token, team, "")
		for i := range 5 {
			if code, _, _ := b.get(team.URL); code != 200 {
				t.Fatalf("team route request %d = %d", i, code)
			}
		}
		tr.want(400, "", req{method: "PATCH", path: "/api/v1/admin/teams/" + env.team.ID, token: env.owner.Token, in: map[string]any{"entrance_limits": map[string]int{"connections": -1}}})
		tr.want(400, "", req{method: "PATCH", path: "/api/v1/admin/entrances", token: env.owner.Token, in: map[string]string{"relay_ports": "9-2"}})
	})
}

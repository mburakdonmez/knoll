package relay

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/model"
)

// Limits of public and link entrances (Q-D): a team override, else the relay default.
const (
	settingEntranceLimits = "entrance_limits"
	limitChunk            = 64 << 10         // the largest WaitN of a copy loop (apiclient.maxPortFrame)
	limitShown            = 60 * time.Second // Entrance.limit shows a block this long
)

// Kinds of EntranceLimitHit.
const (
	limitBandwidth   = "bandwidth"
	limitConnections = "connections"
	limitRequests    = "requests"
)

// limited reports whether the limits apply to the Who of an entrance.
func limited(who string) bool { return who == model.AccessLink || who == model.AccessPublic }

// teamLimiter is the limiter set of one team.
type teamLimiter struct {
	limits model.EntranceLimits
	bw     *rate.Limiter // nil: no bandwidth limit
	req    *rateLimiter  // nil: no request limit

	mu    sync.Mutex
	conns int
}

func newTeamLimiter(l model.EntranceLimits, now func() time.Time) *teamLimiter {
	tl := &teamLimiter{limits: l}
	if l.BandwidthBps > 0 {
		burst := max(l.BandwidthBps, limitChunk)
		tl.bw = rate.NewLimiter(rate.Limit(l.BandwidthBps), int(burst))
	}
	if l.RequestsPerMin > 0 {
		tl.req = newRateLimiter(l.RequestsPerMin, time.Minute, now)
	}
	return tl
}

// acquire takes one connection slot. It returns false when the team is at
// its limit.
func (tl *teamLimiter) acquire() bool {
	tl.mu.Lock()
	defer tl.mu.Unlock()
	if tl.limits.Connections > 0 && tl.conns >= tl.limits.Connections {
		return false
	}
	tl.conns++
	return true
}

func (tl *teamLimiter) release() {
	tl.mu.Lock()
	tl.conns--
	tl.mu.Unlock()
}

// wait blocks until n bytes fit the bandwidth limit.
func (tl *teamLimiter) wait(ctx context.Context, n int) error {
	if tl.bw == nil {
		return nil
	}
	for n > 0 {
		k := min(n, limitChunk)
		if err := tl.bw.WaitN(ctx, k); err != nil {
			return err
		}
		n -= k
	}
	return nil
}

// limitSet holds the limiters of every team. reset drops them after a
// change of the limits.
type limitSet struct {
	mu    sync.Mutex
	def   model.EntranceLimits
	teams map[string]*teamLimiter
}

// loadLimitDefault reads the relay default limits.
func loadLimitDefault(st *store) (model.EntranceLimits, error) {
	var l model.EntranceLimits
	v, ok, err := st.setting(context.Background(), settingEntranceLimits)
	if err != nil || !ok {
		return l, err
	}
	_ = json.Unmarshal([]byte(v), &l)
	return l, nil
}

// limitDefault is the relay default of the limits.
func (rl *Relay) limitDefault() model.EntranceLimits {
	rl.limits.mu.Lock()
	defer rl.limits.mu.Unlock()
	return rl.limits.def
}

// setLimitDefault stores the relay default and drops the limiters.
func (rl *Relay) setLimitDefault(ctx context.Context, l model.EntranceLimits) error {
	b, _ := json.Marshal(l)
	if err := rl.store.setSetting(ctx, settingEntranceLimits, string(b)); err != nil {
		return err
	}
	rl.limits.mu.Lock()
	rl.limits.def = l
	rl.limits.teams = nil
	rl.limits.mu.Unlock()
	return nil
}

// resetTeamLimiter drops the limiter of a team (its override changed).
func (rl *Relay) resetTeamLimiter(teamID string) {
	rl.limits.mu.Lock()
	delete(rl.limits.teams, teamID)
	rl.limits.mu.Unlock()
}

// teamLimiter is the limiter set of a team: its override, else the default.
func (rl *Relay) teamLimiter(ctx context.Context, teamID string) (*teamLimiter, error) {
	rl.limits.mu.Lock()
	if tl := rl.limits.teams[teamID]; tl != nil {
		rl.limits.mu.Unlock()
		return tl, nil
	}
	rl.limits.mu.Unlock()
	l, ok, err := rl.store.teamEntranceLimits(ctx, teamID)
	if err != nil {
		return nil, err
	}
	rl.limits.mu.Lock()
	defer rl.limits.mu.Unlock()
	if tl := rl.limits.teams[teamID]; tl != nil {
		return tl, nil
	}
	if !ok {
		l = rl.limits.def
	}
	if rl.limits.teams == nil {
		rl.limits.teams = map[string]*teamLimiter{}
	}
	tl := newTeamLimiter(l, rl.cfg.Now)
	rl.limits.teams[teamID] = tl
	return tl, nil
}

// limitHit records that a limit stopped traffic of an entrance.
func (er *entranceRun) limitHit(kind string, now time.Time) {
	er.mu.Lock()
	defer er.mu.Unlock()
	if er.limit == nil {
		er.limit = &model.EntranceLimitHit{}
	}
	er.limit.Kind, er.limit.At = kind, now
	er.limit.Count++
}

// limitShown is the last block when it is at most limitShown old.
func (er *entranceRun) limitHitShown(now time.Time) *model.EntranceLimitHit {
	er.mu.Lock()
	defer er.mu.Unlock()
	if er.limit == nil || now.Sub(er.limit.At) > limitShown {
		return nil
	}
	cp := *er.limit
	cp.At = cp.At.UTC()
	return &cp
}

// limitedConn is a TCP connection of a limited entrance: reads and writes
// wait for the bandwidth limit of the team.
type limitedConn struct {
	net.Conn
	tl  *teamLimiter
	ctx context.Context
}

// wrapConn applies the bandwidth limit of tl to c. ctx ends the waits.
func wrapConn(ctx context.Context, c net.Conn, tl *teamLimiter) net.Conn {
	if tl.bw == nil {
		return c
	}
	return &limitedConn{Conn: c, tl: tl, ctx: ctx}
}

func (c *limitedConn) Read(p []byte) (int, error) {
	if len(p) > limitChunk {
		p = p[:limitChunk]
	}
	n, err := c.Conn.Read(p)
	if n > 0 {
		if werr := c.tl.wait(c.ctx, n); werr != nil && err == nil {
			err = werr
		}
	}
	return n, err
}

func (c *limitedConn) Write(p []byte) (int, error) {
	done := 0
	for done < len(p) {
		k := min(len(p)-done, limitChunk)
		if err := c.tl.wait(c.ctx, k); err != nil {
			return done, err
		}
		n, err := c.Conn.Write(p[done : done+k])
		done += n
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

// CloseWrite keeps the half-close of a TCP connection (forward.Pipe).
func (c *limitedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

// limitedPacket is a UDP flow of a limited entrance.
type limitedPacket struct {
	forward.DatagramConn
	tl  *teamLimiter
	ctx context.Context
}

// wrapPacket applies the bandwidth limit of tl to the datagrams of d.
func wrapPacket(ctx context.Context, d forward.DatagramConn, tl *teamLimiter) forward.DatagramConn {
	if tl.bw == nil {
		return d
	}
	return &limitedPacket{DatagramConn: d, tl: tl, ctx: ctx}
}

func (p *limitedPacket) ReadDatagram(b []byte) (int, error) {
	n, err := p.DatagramConn.ReadDatagram(b)
	if err == nil {
		err = p.tl.wait(p.ctx, max(n, 1))
	}
	return n, err
}

func (p *limitedPacket) WriteDatagram(b []byte) error {
	if err := p.tl.wait(p.ctx, max(len(b), 1)); err != nil {
		return err
	}
	return p.DatagramConn.WriteDatagram(b)
}

// limitedWriter is the response of a limited route request.
type limitedWriter struct {
	http.ResponseWriter
	tl  *teamLimiter
	ctx context.Context
}

func (w limitedWriter) Write(p []byte) (int, error) {
	done := 0
	for done < len(p) {
		k := min(len(p)-done, limitChunk)
		if err := w.tl.wait(w.ctx, k); err != nil {
			return done, err
		}
		n, err := w.ResponseWriter.Write(p[done : done+k])
		done += n
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

// Unwrap lets http.ResponseController reach Flush and Hijack.
func (w limitedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// limitedBody is the request body of a limited route request.
type limitedBody struct {
	body interface {
		Read([]byte) (int, error)
		Close() error
	}
	tl  *teamLimiter
	ctx context.Context
}

func (b limitedBody) Read(p []byte) (int, error) {
	if len(p) > limitChunk {
		p = p[:limitChunk]
	}
	n, err := b.body.Read(p)
	if n > 0 {
		if werr := b.tl.wait(b.ctx, n); werr != nil && err == nil {
			err = werr
		}
	}
	return n, err
}

func (b limitedBody) Close() error { return b.body.Close() }

// limitRoute applies the team limits to one request of a link or public
// route (plan S5, request path step 4b). It writes 429 and returns false
// when a limit stops the request. done releases the connection slot.
func (rl *Relay) limitRoute(w http.ResponseWriter, r *http.Request, e entranceRow, run *entranceRun) (http.ResponseWriter, func(), bool) {
	if !limited(e.Access.Who) {
		return w, func() {}, true
	}
	tl, err := rl.teamLimiter(r.Context(), e.TeamID)
	if err != nil {
		rl.log.Error("route limits", "err", err)
		routePage(w, http.StatusInternalServerError, "Error", "The relay could not read the limits of this app.")
		return w, nil, false
	}
	now := rl.cfg.Now()
	if tl.req != nil {
		if wait, ok := tl.req.allow(e.TeamID); !ok {
			run.limitHit(limitRequests, now)
			w.Header().Set("Retry-After", retryAfter(wait))
			routePage(w, http.StatusTooManyRequests, "Too many requests", "This app gets more requests than its limit. Try again later.")
			return w, nil, false
		}
	}
	if !tl.acquire() {
		run.limitHit(limitConnections, now)
		w.Header().Set("Retry-After", "1")
		routePage(w, http.StatusTooManyRequests, "Too many connections", "This app has more connections than its limit. Try again later.")
		return w, nil, false
	}
	if tl.bw == nil {
		return w, tl.release, true
	}
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = limitedBody{body: r.Body, tl: tl, ctx: r.Context()}
	}
	return limitedWriter{ResponseWriter: w, tl: tl, ctx: r.Context()}, tl.release, true
}

// teamEntranceLimits reads the override of a team. ok is false when the
// team has none.
func (s *store) teamEntranceLimits(ctx context.Context, teamID string) (l model.EntranceLimits, ok bool, err error) {
	var v string
	err = s.db.QueryRowContext(ctx, `SELECT entrance_limits FROM teams WHERE id = ?`, teamID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return l, false, errNotFound
	}
	if err != nil || v == "" {
		return l, false, err
	}
	if json.Unmarshal([]byte(v), &l) != nil {
		return model.EntranceLimits{}, false, nil
	}
	return l, true, nil
}

// setTeamEntranceLimits stores the override of a team. Nil clears it.
func (s *store) setTeamEntranceLimits(ctx context.Context, teamID string, l *model.EntranceLimits) error {
	v := ""
	if l != nil {
		b, _ := json.Marshal(l)
		v = string(b)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE teams SET entrance_limits = ? WHERE id = ?`, v, teamID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

// migrateV9 adds teams.entrance_limits. It skips a column that exists, so
// the step is safe to run again.
func migrateV9(ctx context.Context, tx *sql.Tx) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('teams') WHERE name = 'entrance_limits'`).Scan(&n); err != nil || n > 0 {
		return err
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE teams ADD COLUMN entrance_limits TEXT NOT NULL DEFAULT ''`)
	return err
}

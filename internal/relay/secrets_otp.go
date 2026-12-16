package relay

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/secrets"
	"github.com/mburakdonmez/knoll/internal/totp"
)

// otpCode is a code of a stored TOTP value (its otpauth URI) that stays
// valid for at least model.TOTPMinLeft seconds: with less time left, it
// waits for the next period.
type otpCode struct {
	code      string
	expiresAt time.Time
	expiresIn int // whole seconds
	waited    bool
}

func (rl *Relay) makeOTP(ctx context.Context, uri []byte) (otpCode, error) {
	k, err := totp.Parse(string(uri))
	defer k.Zero()
	if err != nil {
		return otpCode{}, errors.New("the stored TOTP seed does not parse: " + err.Error())
	}
	rl.checkClockSoon()
	now := rl.cfg.Now()
	var out otpCode
	out.code, out.expiresAt = k.Code(now)
	if left := out.expiresAt.Sub(now); left < model.TOTPMinLeft*time.Second {
		if err := rl.sleep(ctx, left); err != nil {
			return otpCode{}, err
		}
		out.code, out.expiresAt = k.Code(out.expiresAt)
		out.waited = true
		now = rl.cfg.Now()
	}
	out.expiresIn = int(out.expiresAt.Sub(now) / time.Second)
	return out, nil
}

func (rl *Relay) sleep(ctx context.Context, d time.Duration) error {
	if rl.cfg.Sleep != nil {
		return rl.cfg.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// handleSecretOTP is POST /api/v1/teams/{team}/secrets/{name}/otp: the
// current code of a TOTP secret for a person. It needs use, not read: the
// seed never leaves the relay.
func (rl *Relay) handleSecretOTP(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	sc, ok := rl.loadSecret(w, r, tc, model.ActionUse)
	if !ok {
		return
	}
	if sc.s.Kind != model.SecretKindTOTP {
		writeError(w, http.StatusConflict, model.ErrConflict, "secret "+sc.s.Name+" is not a TOTP secret")
		return
	}
	ctx := r.Context()
	v, err := rl.store.version(ctx, sc.s.ID, sc.s.Version)
	if err != nil {
		rl.fail(w, err, "no such version")
		return
	}
	pt, err := rl.openVersion(tc.Team.ID, sc.s.ID, v)
	if err != nil {
		rl.internal(w, err)
		return
	}
	code, err := rl.makeOTP(ctx, pt)
	secrets.Zero(pt)
	if err != nil {
		if ctx.Err() == nil {
			rl.internal(w, err)
		}
		return
	}
	a := callerAudit(r, tc, sc.s, model.AuditOTPShow)
	a.Version = v.Version
	rl.audit(ctx, a)
	info := v.TOTP
	if info == nil {
		info = &model.TOTPInfo{Digits: len(code.code), Period: model.TOTPDefaultPeriod}
	}
	writeJSON(w, http.StatusOK, model.SecretOTP{Name: sc.s.Name, Version: v.Version, Code: code.code, ExpiresIn: code.expiresIn,
		ExpiresAt: code.expiresAt.UTC(), Period: info.Period, Digits: info.Digits, Waited: code.waited})
}

// Clock check: TOTP codes of the relay fail when its clock is off. The
// relay compares its clock with the HTTP Date of its release source, which
// it already uses for install files and updates.
const (
	clockEvery      = 6 * time.Hour
	clockRetryAfter = 15 * time.Minute
)

type clockState struct {
	last    *model.ClockCheck
	running bool
}

// clockStatus is the last clock check. It starts a new check when the last
// one is old.
func (rl *Relay) clockStatus() *model.ClockCheck {
	rl.checkClockSoon()
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.clock.last == nil {
		return nil
	}
	c := *rl.clock.last
	return &c
}

// checkClockSoon starts a clock check in the background unless one runs or
// the last one is recent.
func (rl *Relay) checkClockSoon() {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.closed || rl.clock.running {
		return
	}
	if last := rl.clock.last; last != nil {
		every := clockEvery
		if last.Error != "" {
			every = clockRetryAfter
		}
		if rl.cfg.Now().Sub(last.CheckedAt) < every {
			return
		}
	}
	rl.clock.running = true
	rl.wg.Add(1)
	go func() {
		defer rl.wg.Done()
		c := rl.checkClock(rl.ctx)
		rl.mu.Lock()
		rl.clock.last, rl.clock.running = &c, false
		rl.mu.Unlock()
	}()
}

// checkClock compares the relay clock with the Date header of the clock
// source. The Date header truncates to the second: its middle is the best
// guess, and the relay time is the middle of the round trip.
func (rl *Relay) checkClock(ctx context.Context) model.ClockCheck {
	read := rl.cfg.ClockSource
	if read == nil {
		read = rl.releaseSource().Date
	}
	sent := rl.cfg.Now()
	host, date, err := read(ctx)
	got := rl.cfg.Now()
	c := model.ClockCheck{CheckedAt: got.UTC(), Source: host}
	if err != nil {
		c.Error = err.Error()
		rl.log.Warn("clock check failed: TOTP codes need a correct relay clock", "source", host, "err", err)
		return c
	}
	relay := sent.Add(got.Sub(sent) / 2)
	offset := relay.Sub(date.Add(500 * time.Millisecond))
	c.OffsetMS = offset.Milliseconds()
	c.OK = offset.Abs() <= model.ClockMaxSkew
	if !c.OK {
		rl.log.Warn("the relay clock is off: TOTP codes of the relay can fail. Sync the clock of the relay host (NTP).",
			"offset", offset.Round(time.Second).String(), "source", host)
	}
	return c
}

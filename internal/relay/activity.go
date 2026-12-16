package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// activityReportTimeout bounds one report to the node.
const activityReportTimeout = 5 * time.Second

var clientNameRE = regexp.MustCompile(`^[a-z0-9._:-]{1,40}$`)

// cleanClientName is the lowercase client or agent name, or "" when it has other characters.
func cleanClientName(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if !clientNameRE.MatchString(v) {
		return ""
	}
	return v
}

// nodeHeaders sets the headers of a call to the node for tc: the relay's
// identity headers of setNodeHeaders and the activity actor headers.
func (rl *Relay) nodeHeaders(h http.Header, r *http.Request, tc *teamCaller) {
	setNodeHeaders(h, tc.user.ID, tc.Team.ID)
	h.Set(model.HeaderUserEmail, tc.user.Email)
	if tc.tokenName != "" {
		h.Set(model.HeaderTokenName, tc.tokenName)
	}
	h.Set(model.HeaderClientIP, clientIP(r))
	h.Set(model.HeaderRequestID, randomHex(8))
	h.Set(model.HeaderRelayHost, rl.relayHost(r))
	for _, k := range []string{model.HeaderClient, model.HeaderAgent} {
		if v := cleanClientName(r.Header.Get(k)); v != "" {
			h.Set(k, v)
		}
	}
}

// relayHost is the host of the public URL, else the host of the request.
func (rl *Relay) relayHost(r *http.Request) string {
	if rl.cfg.PublicURL != "" {
		if u, err := url.Parse(rl.cfg.PublicURL); err == nil && u.Host != "" {
			return u.Host
		}
	}
	return r.Host
}

// reportActivity sends rep to the activity log of a den in the
// background. It skips nodes without feature (model.FeatureActivity, or a
// newer feature for newer actions) and never fails the call.
func (rl *Relay) reportActivity(r *http.Request, tc *teamCaller, feature, nodeID, denID string, rep model.ActivityReport) {
	l := rl.getLink(nodeKey{team: tc.Team.ID, node: nodeID})
	if l == nil || rl.ctx.Err() != nil {
		return
	}
	if info, _ := l.snapshot(); info != nil && (!model.HasFeature(info.Version, info.APIFeatures, model.FeatureActivity) ||
		!model.HasFeature(info.Version, info.APIFeatures, feature)) {
		return
	}
	body, err := json.Marshal(rep)
	if err != nil {
		return
	}
	h := http.Header{}
	rl.nodeHeaders(h, r, tc)
	h.Set("Content-Type", "application/json")
	rl.wg.Add(1)
	go func() {
		defer rl.wg.Done()
		ctx, cancel := context.WithTimeout(rl.ctx, activityReportTimeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			"http://node/api/v1/dens/"+url.PathEscape(denID)+"/activity/events", bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header = h
		resp, err := l.transport.RoundTrip(req)
		if err != nil {
			rl.log.Debug("activity report failed", "node", nodeID, "action", rep.Action, "err", err)
			return
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
			rl.log.Debug("activity report refused", "node", nodeID, "action", rep.Action, "status", resp.StatusCode)
		}
	}()
}

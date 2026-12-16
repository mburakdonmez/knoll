package hub

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	activityReportTimeout = 10 * time.Second
	activityFeatureTTL    = 5 * time.Minute
)

// clientKey is the context key of the X-Knoll-Client and X-Knoll-Agent
// headers of the request: nodeSend passes them to the node.
type clientKey struct{}

// withClient returns ctx with the client headers of r (also none), so a
// report knows that a request caused it.
func withClient(ctx context.Context, r *http.Request) context.Context {
	hdr := http.Header{}
	for _, k := range []string{model.HeaderClient, model.HeaderAgent} {
		if v := r.Header.Get(k); v != "" {
			hdr.Set(k, v)
		}
	}
	return context.WithValue(ctx, clientKey{}, hdr)
}

func setClientHeaders(ctx context.Context, h http.Header) {
	if hdr, ok := ctx.Value(clientKey{}).(http.Header); ok {
		for k, v := range hdr {
			h[k] = v
		}
	}
}

// activityNode is the cached version and features of a node ref.
type activityNode struct {
	version  string
	features []string
	at       time.Time
}

// hasFeature reports whether the node of ref has feature f.
func (h *Hub) hasFeature(ctx context.Context, ref, f string) bool {
	h.activityMu.Lock()
	c, ok := h.activityNodes[ref]
	h.activityMu.Unlock()
	if !ok || time.Since(c.at) >= activityFeatureTTL {
		var info model.NodeInfo
		if err := h.nodeJSON(ctx, http.MethodGet, ref, "/api/v1/node", nil, &info); err != nil {
			return false
		}
		c = activityNode{version: info.Version, features: info.APIFeatures, at: time.Now()}
		h.activityMu.Lock()
		h.activityNodes[ref] = c
		h.activityMu.Unlock()
	}
	return model.HasFeature(c.version, c.features, f)
}

// reportActivity sends rep to the activity log of a den of node ref in
// the background, with the client headers of ctx. Without a request in ctx
// the hub itself is the client. It skips nodes without the activity feature
// and never fails the call.
func (h *Hub) reportActivity(ctx context.Context, ref, den string, rep model.ActivityReport) {
	h.reportIf(ctx, model.FeatureActivity, ref, den, rep)
}

// reportIf is reportActivity for nodes with the feature f only.
func (h *Hub) reportIf(ctx context.Context, f, ref, den string, rep model.ActivityReport) {
	if ref == "" || den == "" {
		return
	}
	hdr, ok := ctx.Value(clientKey{}).(http.Header)
	if !ok {
		hdr = http.Header{model.HeaderClient: {"hub"}}
	}
	base := context.WithValue(context.Background(), clientKey{}, hdr)
	h.reports.Add(1)
	go func() {
		defer h.reports.Done()
		ctx, cancel := context.WithTimeout(base, activityReportTimeout)
		defer cancel()
		if !h.hasFeature(ctx, ref, f) {
			return
		}
		if err := h.nodeJSON(ctx, http.MethodPost, ref, denRest(den)+"/activity/events", rep, nil); err != nil {
			h.log.Debug("activity report failed", "node", ref, "action", rep.Action, "err", err)
		}
	}()
}

// forwardEvent reports a start, stop or error of a local forward.
func (h *Hub) forwardEvent(ctx context.Context, ev forward.Event) {
	f := ev.Forward
	details := map[string]any{"node": f.Node, "remote_port": f.RemotePort, "local_port": f.LocalPort, "bind": f.Bind, "mode": f.Mode, "protocol": f.Protocol}
	rep := model.ActivityReport{Target: strconv.Itoa(f.RemotePort), Details: details}
	switch ev.Kind {
	case forward.EventStart:
		rep.Action = "forward.start"
	case forward.EventStop:
		rep.Action = "forward.stop"
		details["bytes_in"], details["bytes_out"] = f.BytesIn, f.BytesOut
		if f.Protocol == model.PortProtocolUDP {
			details["flows"] = ev.Connections
		} else {
			details["connections"] = ev.Connections
		}
	case forward.EventError:
		rep.Action, rep.Result, rep.Error = "forward.error", model.ActivityFailed, ev.Message
		details["message"] = ev.Message
	default:
		return
	}
	h.reportActivity(ctx, f.Node, f.Den, rep)
}

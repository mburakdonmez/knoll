package apiclient

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// MetricsCurrent is GET /api/v1/metrics/current of the hub or relay: the
// latest usage of every node, or of one node ref. Nodes that did not answer
// are in Errors.
func (c *Client) MetricsCurrent(ctx context.Context, node string) (model.MetricsList, error) {
	var q url.Values
	if node != "" {
		q = url.Values{"node": {node}}
	}
	var out model.MetricsList
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/metrics/current", q, nil, &out); err != nil {
		return out, c.metricsErr(ctx, err)
	}
	invalid := map[string]bool{}
	out.Dens = slices.DeleteFunc(out.Dens, func(e model.DenUsageEntry) bool {
		if e.Usage.Valid() {
			return false
		}
		if !invalid[e.NodeRef] {
			invalid[e.NodeRef] = true
			out.Errors = append(out.Errors, model.MetricsListError{NodeRef: e.NodeRef, NodeName: e.NodeName, Error: model.InvalidDen})
		}
		return true
	})
	if c.filter == nil {
		return out, nil
	}
	// --profile/--team on a local hub: keep the entries of those nodes.
	nodes, err := c.Nodes(ctx)
	if err != nil {
		return out, err
	}
	keep := make(map[string]bool, len(nodes))
	for i := range nodes {
		keep[NodeRef(&nodes[i])] = true
	}
	ns := out.Nodes[:0]
	for _, e := range out.Nodes {
		if keep[e.NodeRef] {
			ns = append(ns, e)
		}
	}
	bs := out.Dens[:0]
	for _, e := range out.Dens {
		if keep[e.NodeRef] {
			bs = append(bs, e)
		}
	}
	errs := out.Errors[:0]
	for _, e := range out.Errors {
		if keep[e.NodeRef] {
			errs = append(errs, e)
		}
	}
	out.Nodes, out.Dens, out.Errors = ns, bs, errs
	return out, nil
}

// metricsErr turns the 404 of a hub or relay without GET
// /api/v1/metrics/current into a needs_upgrade error.
func (c *Client) metricsErr(ctx context.Context, err error) error {
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusNotFound {
		return err
	}
	me, merr := c.Me(ctx)
	if merr != nil || me.Context != "local" {
		return c.relayFeatureErr(ctx, err, model.RelayFeatureMetrics, "usage lists need")
	}
	if slices.Contains(model.InferFeatures(me.Version, me.APIFeatures, model.HubFeatureSince), model.HubFeatureMetrics) {
		return err
	}
	return &Error{
		Status: e.Status, Code: model.ErrNotFound, Detail: model.DetailNeedsUpgrade,
		Message: fmt.Sprintf("the local hub runs Knoll %s; usage lists need Knoll v%s or newer. Run: knoll update",
			displayVersion(me.Version), model.HubFeatureSince[model.HubFeatureMetrics]),
	}
}

// NodeMetricsCurrent is GET /api/v1/metrics/current of one node.
func (c *Client) NodeMetricsCurrent(ctx context.Context, node string) (*model.MetricsCurrent, error) {
	return one[model.MetricsCurrent](ctx, c, http.MethodGet, nodePath(node)+"/metrics/current", nil)
}

// NodeMetricsHistory is the usage history of a node. Zero from or to and a
// step of 0 take the node defaults.
func (c *Client) NodeMetricsHistory(ctx context.Context, node string, from, to time.Time, step int) (*model.MetricHistory, error) {
	var out model.MetricHistory
	return &out, c.doJSON(ctx, http.MethodGet, nodePath(node)+"/metrics/node", historyQuery(from, to, step), nil, &out)
}

// DenMetricsHistory is the usage history of a den.
func (c *Client) DenMetricsHistory(ctx context.Context, node, den string, from, to time.Time, step int) (*model.MetricHistory, error) {
	var out model.MetricHistory
	return &out, c.doJSON(ctx, http.MethodGet, nodePath(node)+"/metrics/dens/"+url.PathEscape(den), historyQuery(from, to, step), nil, &out)
}

// DenProcesses lists the top processes of a running den. limit 0 takes
// the node default.
func (c *Client) DenProcesses(ctx context.Context, node, den string, limit int) (*model.ProcessList, error) {
	var q url.Values
	if limit > 0 {
		q = url.Values{"limit": {strconv.Itoa(limit)}}
	}
	var out model.ProcessList
	return &out, c.doJSON(ctx, http.MethodGet, nodePath(node)+"/metrics/dens/"+url.PathEscape(den)+"/processes", q, nil, &out)
}

func historyQuery(from, to time.Time, step int) url.Values {
	q := url.Values{}
	if !from.IsZero() {
		q.Set("from", strconv.FormatInt(from.Unix(), 10))
	}
	if !to.IsZero() {
		q.Set("to", strconv.FormatInt(to.Unix(), 10))
	}
	if step > 0 {
		q.Set("step", strconv.Itoa(step))
	}
	return q
}

// MetricsRange maps a range name of the UI to its length and step in seconds.
func MetricsRange(name string) (time.Duration, int, error) {
	switch strings.ToLower(name) {
	case "1h":
		return time.Hour, 10, nil
	case "24h", "1d":
		return 24 * time.Hour, 300, nil
	case "7d":
		return 7 * 24 * time.Hour, 1800, nil
	case "30d":
		return 30 * 24 * time.Hour, 7200, nil
	case "1y", "365d":
		return 365 * 24 * time.Hour, 86400, nil
	}
	return 0, 0, fmt.Errorf("unknown range %q: use 1h, 24h, 7d, 30d or 1y", name)
}

// UsageStat is the average and the highest value of one metric over a range.
type UsageStat struct {
	Avg float64 `json:"avg"`
	Max float64 `json:"max"`
}

// UsageSummary sums up a MetricHistory: CPU in cores, memory and disk in
// bytes, rates in bytes per second.
type UsageSummary struct {
	From       time.Time `json:"from"`
	To         time.Time `json:"to"`
	Step       int       `json:"step"`
	Points     int       `json:"points"`
	CPU        UsageStat `json:"cpu"`
	Memory     UsageStat `json:"memory"`
	NetRxRate  UsageStat `json:"net_rx_rate"`
	NetTxRate  UsageStat `json:"net_tx_rate"`
	BlockRead  UsageStat `json:"block_read_rate"`
	BlockWrite UsageStat `json:"block_write_rate"`
	PIDs       UsageStat `json:"pids"`
	Disk       int64     `json:"disk"` // the last value
	CPULimit   float64   `json:"cpu_limit"`
	MemLimit   int64     `json:"memory_limit"`
}

// SummarizeHistory returns the average and the highest value of each metric.
// The highest CPU and memory come from the *Max fields of the points.
func SummarizeHistory(h *model.MetricHistory) UsageSummary {
	s := UsageSummary{From: h.From, To: h.To, Step: h.Step, Points: len(h.Points), CPULimit: h.CPULimit, MemLimit: h.MemoryLimit}
	if len(h.Points) == 0 {
		return s
	}
	add := func(st *UsageStat, avg, max float64) {
		st.Avg += avg
		st.Max = math.Max(st.Max, max)
	}
	for _, p := range h.Points {
		add(&s.CPU, p.CPU, math.Max(p.CPU, p.CPUMax))
		add(&s.Memory, float64(p.Memory), float64(max(p.Memory, p.MemoryMax)))
		add(&s.NetRxRate, p.NetRxRate, p.NetRxRate)
		add(&s.NetTxRate, p.NetTxRate, p.NetTxRate)
		add(&s.BlockRead, p.BlockRead, p.BlockRead)
		add(&s.BlockWrite, p.BlockWrite, p.BlockWrite)
		add(&s.PIDs, float64(p.PIDs), float64(p.PIDs))
		s.Disk = p.Disk
	}
	n := float64(len(h.Points))
	for _, st := range []*UsageStat{&s.CPU, &s.Memory, &s.NetRxRate, &s.NetTxRate, &s.BlockRead, &s.BlockWrite, &s.PIDs} {
		st.Avg /= n
	}
	return s
}

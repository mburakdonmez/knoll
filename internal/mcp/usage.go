package mcp

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// topDens is how many dens get_node_usage lists for CPU and for memory.
const topDens = 5

type denUsageInput struct {
	Node      string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den       string `json:"den" jsonschema:"Den id or name."`
	Range     string `json:"range,omitempty" jsonschema:"Optional: add the average and the highest value over 1h, 24h, 7d, 30d or 1y."`
	Processes bool   `json:"processes,omitempty" jsonschema:"Optional: add the top processes of a running den (needs use on the den)."`
}

// denUsageResult is what get_den_usage returns.
type denUsageResult struct {
	Usage     model.DenUsage          `json:"usage"`
	Range     string                  `json:"range,omitempty"`
	Summary   *apiclient.UsageSummary `json:"summary,omitempty"`
	Processes *model.ProcessList      `json:"processes,omitempty"`
	Notes     []model.MetricNote      `json:"notes,omitempty"`
}

// nodeUsageResult is what get_node_usage returns.
type nodeUsageResult struct {
	Node      model.NodeUsage    `json:"node"`
	TopCPU    []model.DenUsage   `json:"top_cpu"`
	TopMemory []model.DenUsage   `json:"top_memory"`
	Notes     []model.MetricNote `json:"notes,omitempty"`
}

func registerUsage(s *sdk.Server, src ClientSource) {
	readOnly := &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)}
	sdk.AddTool(s, &sdk.Tool{
		Name: "get_den_usage",
		Description: "Get the latest usage of a den: CPU in cores (cpu) with its limit (cpu_limit, 0: the node CPUs), memory working set and limit in bytes, " +
			"network and block IO rates in bytes per second, PIDs, and disk (writable layer, home volume, image) in bytes. A den that does not run has a zero `at`. " +
			"With `range`, `summary` adds the average and the highest value of each metric. With `processes`, the top processes by CPU. " +
			"`notes` tell how a metric differs on this den or why it is missing.",
		Annotations: readOnly,
		InputSchema: schema[denUsageInput](func(p map[string]*jsonschema.Schema) {
			p["range"].Enum = enum("1h", "24h", "7d", "30d", "1y")
		}),
	}, bind(src, getDenUsage))

	sdk.AddTool(s, &sdk.Tool{
		Name: "get_node_usage",
		Description: "Get the latest usage of a node: host CPU (cores), load, memory, disk, network rates, the share of its dens, " +
			"of the engine and of Knoll, per runtime, and the dens with the highest CPU (top_cpu) and memory (top_memory).",
		Annotations: readOnly,
	}, bind(src, getNodeUsage))
}

func getDenUsage(ctx context.Context, c *apiclient.Client, in denUsageInput) (*sdk.CallToolResult, any, error) {
	var length time.Duration
	var step int
	if in.Range != "" {
		var err error
		if length, step, err = apiclient.MetricsRange(in.Range); err != nil {
			return nil, nil, err
		}
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	node := apiclient.NodeRef(n)
	cur, err := c.NodeMetricsCurrent(ctx, node)
	if err != nil {
		return nil, nil, err
	}
	out := denUsageResult{Usage: model.DenUsage{DenID: b.ID, Name: b.Name, Kind: b.Kind, State: b.State}}
	for _, u := range cur.Dens {
		if u.DenID == b.ID {
			out.Usage = u
		}
	}
	out.Notes, out.Usage.Notes = out.Usage.Notes, nil
	if in.Range != "" {
		to := time.Now()
		h, err := c.DenMetricsHistory(ctx, node, b.ID, to.Add(-length), to, step)
		if err != nil {
			return nil, nil, err
		}
		sum := apiclient.SummarizeHistory(h)
		out.Range, out.Summary = in.Range, &sum
		out.Notes = append(out.Notes, h.Notes...)
	}
	if in.Processes && out.Usage.State == model.StateRunning {
		if out.Processes, err = c.DenProcesses(ctx, node, b.ID, 10); err != nil {
			return nil, nil, err
		}
	}
	res, err := jsonResult(out)
	return res, nil, err
}

func getNodeUsage(ctx context.Context, c *apiclient.Client, in nodeInput) (*sdk.CallToolResult, any, error) {
	n, err := c.ResolveNode(ctx, in.Node, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	cur, err := c.NodeMetricsCurrent(ctx, apiclient.NodeRef(n))
	if err != nil {
		return nil, nil, err
	}
	out := nodeUsageResult{Node: cur.Node, Notes: cur.Node.Notes}
	out.Node.Notes = nil
	var running []model.DenUsage
	for _, u := range cur.Dens {
		if !u.At.IsZero() {
			u.Notes = nil
			running = append(running, u)
		}
	}
	top := func(key func(model.DenUsage) float64) []model.DenUsage {
		s := slices.Clone(running)
		slices.SortStableFunc(s, func(a, b model.DenUsage) int { return cmp.Compare(key(b), key(a)) })
		return append([]model.DenUsage{}, s[:min(len(s), topDens)]...)
	}
	out.TopCPU = top(func(u model.DenUsage) float64 { return u.CPU })
	out.TopMemory = top(func(u model.DenUsage) float64 { return float64(u.Memory) })
	res, err := jsonResult(out)
	return res, nil, err
}

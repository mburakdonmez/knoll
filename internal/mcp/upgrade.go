package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	upgradeAllInterval    = 2 * time.Second
	upgradeAllWaitTimeout = time.Hour
)

type upgradeNodeInput struct {
	Node string `json:"node" jsonschema:"Node ref, id or name, from list_nodes."`
}

type upgradeAllInput struct {
	Confirm bool  `json:"confirm,omitempty" jsonschema:"Start the upgrade. Without it the tool only returns the plan (or the upgrade that runs now). Ask the user first."`
	Wait    *bool `json:"wait,omitempty" jsonschema:"With confirm: wait until every target ended (default true)."`
}

func registerUpgrade(s *sdk.Server, src ClientSource) {
	sdk.AddTool(s, &sdk.Tool{
		Name: "upgrade_node",
		Description: "Upgrade the Knoll of a node to the newest version of its channel (needs the upgrade action on the node). The node downloads the " +
			"new version as an app_update job (list_jobs shows it), installs it and restarts; its dens keep running. It fails while a job runs or waits that the restart cancels, such as an image build: " +
			"wait until the job ends, or ask the user before you cancel it (cancel_job). Nothing runs by itself later: call it again. When the first refusal " +
			"is more than 6 hours ago, the next try runs, and the restart cancels the job. A job that runs or waits for more than 6 hours never stops the upgrade. Knoll 0.3.1 and older check only runtime jobs, unless a local `knoll serve` or the app checks the others: read list_jobs first. A node that also runs the relay " +
			"upgrades as the relay, for the relay operator only: the relay restarts too, and every node and user loses it for a few seconds. " +
			"Ask the user before you call it. Returns the update state and the job.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(true)},
	}, bindTarget(src, upgradeNode))

	sdk.AddTool(s, &sdk.Tool{
		Name: "upgrade_all",
		Description: "Upgrade every node and relay host that the user may upgrade, across all profiles, then the Knoll of this machine (needs a local " +
			"`knoll serve` or the app). Order: the nodes (three at a time), then the relay hosts (one at a time; a node that runs a relay upgrades once, " +
			"as the relay), then this machine, which restarts. Targets that are offline, on the newest version or that the user may not upgrade are " +
			"skipped with the reason. Without confirm it returns the plan, or the upgrade that runs now: show it to the user and ask before you call " +
			"it with confirm. Each relay restart drops its nodes for a few seconds. Returns every target with its state (done, skipped, failed, canceled) and reason.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(true)},
	}, bind(src, upgradeAll))
}

func upgradeNode(ctx context.Context, t *apiclient.Target, in upgradeNodeInput) (*sdk.CallToolResult, any, error) {
	c := t.Client
	if strings.TrimSpace(in.Node) == "" {
		return nil, nil, errors.New("node is empty: give a node ref, id or name from list_nodes")
	}
	n, err := c.ResolveNode(ctx, in.Node, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	var res *model.UpgradeResponse
	switch {
	case n.Update != nil && n.Update.RelayHost && n.Profile != "":
		res, err = c.UpgradeProfileRelay(ctx, n.Profile) // the node of a relay process upgrades as its relay
	case n.Update != nil && n.Update.RelayHost && !t.LocalHub(ctx):
		res, err = c.UpgradeRelay(ctx)
	default:
		res, err = c.UpgradeNode(ctx, apiclient.NodeRef(n))
	}
	if err != nil {
		if n.Update != nil && n.Update.RelayHost && apiclient.IsForbidden(err) {
			return nil, nil, fmt.Errorf("node %s also runs the relay: upgrading it restarts the relay, so it needs the relay operator role", n.Name)
		}
		return nil, nil, err
	}
	out, err := jsonResult(res)
	return out, nil, err
}

func upgradeAll(ctx context.Context, c *apiclient.Client, in upgradeAllInput) (*sdk.CallToolResult, any, error) {
	if err := c.CheckUpgradeAll(ctx); err != nil {
		return nil, nil, err
	}
	var run *model.UpgradeAll
	var err error
	if !in.Confirm {
		if run, err = c.UpgradeAllRun(ctx); err != nil || run.State != model.UpgradeAllRunRunning {
			run, err = c.UpgradeAllPlan(ctx)
		}
	} else if run, err = c.StartUpgradeAll(ctx); err == nil && (in.Wait == nil || *in.Wait) {
		wctx, cancel := context.WithTimeout(ctx, upgradeAllWaitTimeout)
		defer cancel()
		run, err = c.FollowUpgradeAll(wctx, run, upgradeAllInterval, func(model.UpgradeAllTarget) {})
		if err != nil && ctx.Err() == nil && wctx.Err() != nil {
			err = nil // still running after the wait: return it; call again without confirm to follow it
		}
	}
	if err != nil {
		return nil, nil, err
	}
	out, err := jsonResult(run)
	return out, nil, err
}

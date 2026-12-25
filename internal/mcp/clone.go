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

const cloneWaitTimeout = time.Hour

// cloneNote says what a clone does not get.
const cloneNote = "The clone has no forwards, entrances, routes or secrets: attach secrets and create entrances on it again when it needs them. Port settings and tags are copied."

type cloneInput struct {
	Node         string `json:"node,omitempty" jsonschema:"Node ref, id or name of the den. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den          string `json:"den" jsonschema:"Den id or name to copy."`
	Name         string `json:"name,omitempty" jsonschema:"Optional name of the clone. Default: <name>-copy, then <name>-copy-2, ..."`
	ToNode       string `json:"to_node,omitempty" jsonschema:"Optional node ref, id or name of the clone (list_nodes), in the team of the den. Default: the node of the den."`
	Runtime      string `json:"runtime,omitempty" jsonschema:"Optional runtime of the clone: docker or builtin. Default: the runtime of the den on its node, else the default runtime of the node."`
	Isolation    string `json:"isolation,omitempty" jsonschema:"Optional OCI runtime: auto, runsc or runc. Default on the same node: the isolation of the den when the runtime has it. Default on another node: the default isolation of that node, or runsc when the den uses runsc. The clone never gets runc from the den on another node: give runc to get it."`
	RootFS       string `json:"root_fs,omitempty" jsonschema:"keep (default): copy the files outside /home/knoll too. drop: start from the base image and copy only /home/knoll."`
	Live         bool   `json:"live,omitempty" jsonschema:"Copy a running den without stopping it. Files in /home/knoll can change during the copy. Default false: the den stops for a short time. A den with delete_on_stop is always copied live."`
	DeleteOnStop bool   `json:"delete_on_stop,omitempty" jsonschema:"Delete the clone when it stops, as create_den delete_on_stop. Optional: false. The clone never gets this setting from the den."`
	Wait         *bool  `json:"wait,omitempty" jsonschema:"Wait until the clone runs (default true)."`
}

// cloneResult is what clone_den returns without waiting.
type cloneResult struct {
	Job   model.Job `json:"job"`
	Clone denView   `json:"clone"`
}

func cloneDen(ctx context.Context, t *apiclient.Target, in cloneInput) (*sdk.CallToolResult, any, error) {
	c := t.Client
	src, b, dst, err := c.CloneEnds(ctx, in.Node, in.Den, in.ToNode, in.Live, false)
	if err != nil {
		return nil, nil, err
	}
	req := model.CloneRequest{Name: in.Name, Engine: in.Runtime, Isolation: in.Isolation, RootFS: in.RootFS, Live: in.Live, DeleteOnStop: in.DeleteOnStop}
	pc, err := t.PlanClone(ctx, src, b, dst, req)
	if err != nil {
		return nil, nil, err
	}
	if len(pc.Plan.Blockers) > 0 {
		return nil, nil, cloneBlocked(b, dst, pc.Plan.Blockers)
	}
	res, err := c.CloneDen(ctx, apiclient.NodeRef(src), b.ID, pc.Request)
	if err != nil {
		return nil, nil, err
	}
	if in.Wait != nil && !*in.Wait {
		out, err := jsonResult(cloneResult{Job: res.Job, Clone: viewOf(&res.Clone, dst)})
		if err == nil {
			out.Content = append(out.Content, &sdk.TextContent{Text: "The clone job runs. Call list_jobs with node " + model.CommandArg(apiclient.NodeRef(src), "<ref>") + " to follow it. " + cloneNote})
		}
		return out, nil, err
	}
	wctx, cancel := context.WithTimeout(ctx, cloneWaitTimeout)
	defer cancel()
	jobs, err := c.WaitJobs(wctx, apiclient.NodeRef(src), []string{res.Job.ID}, prepareInterval, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("clone job %s on node %s: %w. Call list_jobs to follow it", res.Job.ID, src.Name, err)
	}
	if j := jobs[0]; j.State != model.JobDone {
		msg := fmt.Sprintf("the clone of %s ended %s", b.Name, j.State)
		if j.Error != "" {
			msg += ": " + j.Error
		}
		return nil, nil, errors.New(msg + ". Nothing of the clone stays and the source is unchanged. Call clone_den again to retry")
	}
	clone, err := c.Den(ctx, apiclient.NodeRef(dst), res.Clone.ID)
	if err != nil {
		return nil, nil, err
	}
	out, err := jsonResult(viewOf(clone, dst))
	if err == nil {
		out.Content = append(out.Content, &sdk.TextContent{Text: cloneNote})
	}
	return out, nil, err
}

// cloneBlocked names each blocker of a plan and the call that fixes it.
func cloneBlocked(b *model.Den, dst *model.NodeSummary, blockers []model.CloneProblem) error {
	ref := model.CommandArg(apiclient.NodeRef(dst), "<ref>")
	var sb strings.Builder
	fmt.Fprintf(&sb, "den %s cannot be cloned; nothing was changed:", b.Name)
	for _, p := range blockers {
		engine := model.CommandArg(p.Engine, "<runtime>")
		fmt.Fprintf(&sb, "\n- %s: %s", p.Code, p.Message)
		switch p.Code {
		case model.CloneProblemImageMissing:
			fmt.Fprintf(&sb, ". Call prepare_node with node %q, runtime %q, images [%q], then clone_den again", ref, engine, model.CommandArg(string(p.Kind), "<kind>"))
		case model.CloneProblemEngineNotReady:
			if p.Engine == "" {
				fmt.Fprintf(&sb, ". Call prepare_node with node %q, then clone_den again", ref)
			} else {
				fmt.Fprintf(&sb, ". Call prepare_node with node %q and runtime %q, then clone_den again", ref, engine)
			}
		case model.CloneProblemArchMismatch:
			sb.WriteString(`. Call clone_den with root_fs "drop" to copy only /home/knoll`)
		case model.CloneProblemNameTaken:
			sb.WriteString(". Call clone_den with another name")
		case model.CloneProblemIsolation:
			sb.WriteString(". Call clone_den with another isolation, or call list_runtimes to see what the runtime has")
		case model.CloneProblemLiveUnsupported:
			sb.WriteString(". Call clone_den without live: the den stops for the copy")
		case model.CloneProblemSecretFiles:
			sb.WriteString(". Call start_den, then clone_den again")
		case model.CloneProblemTemporary:
			sb.WriteString(". Ask the user whether to keep the den when it stops; if yes, call set_delete_on_stop with delete_on_stop false, then clone_den again")
		case model.CloneProblemNeedsUpgrade:
			sb.WriteString(". Ask the user to upgrade Knoll there")
		}
	}
	return errors.New(sb.String())
}

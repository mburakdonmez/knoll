package apiclient

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// UpgradeNode starts an update of the node's Knoll. It needs the upgrade
// action on the node. The answer has the app_update job.
func (c *Client) UpgradeNode(ctx context.Context, node string) (*model.UpgradeResponse, error) {
	var out model.UpgradeResponse
	if err := c.doJSON(ctx, http.MethodPost, nodePath(node)+"/upgrade", nil, model.UpgradeRequest{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RelayUpdate is the update state of the relay host (relay operator only).
func (c *Client) RelayUpdate(ctx context.Context) (*model.UpdateStatus, error) {
	return one[model.UpdateStatus](ctx, c, http.MethodGet, "/api/v1/admin/update", nil)
}

// UpgradeRelay updates the relay host (relay operator only). Every tunnel
// and session drops while the relay restarts.
func (c *Client) UpgradeRelay(ctx context.Context) (*model.UpgradeResponse, error) {
	return one[model.UpgradeResponse](ctx, c, http.MethodPost, "/api/v1/admin/upgrade", model.UpgradeRequest{Confirm: true})
}

// UpgradeProfileRelay updates the relay host of a profile through the local hub: the hub offers its
// release files, as for a node (relay operator only). Only a local `knoll serve` has this path.
func (c *Client) UpgradeProfileRelay(ctx context.Context, profile string) (*model.UpgradeResponse, error) {
	return one[model.UpgradeResponse](ctx, c, http.MethodPost, profileRelayPath(profile)+"/api/v1/admin/upgrade", model.UpgradeRequest{Confirm: true})
}

func profileRelayPath(profile string) string {
	return "/api/v1/profiles/" + url.PathEscape(profile) + "/relay"
}

// UpgradeAdvice is the command that gives a node a newer Knoll: a remote
// upgrade when the node has it, else an update on that machine.
func UpgradeAdvice(nodeRef, version string, features []string) string {
	if model.HasFeature(version, features, model.FeatureUpgrade) {
		return "knoll node upgrade " + model.CommandArg(nodeRef, "<ref>")
	}
	return "knoll update (on that machine)"
}

// needsUpgrade turns a 404 "no such endpoint" of a Node API call into a
// needs_upgrade error when the node lacks the feature of the path.
func (c *Client) needsUpgrade(ctx context.Context, method, path string, e *Error) error {
	rest, ok := strings.CutPrefix(path, "/api/v1/nodes/")
	if !ok {
		return e
	}
	seg, nodeAPI, ok := strings.Cut(rest, "/")
	if !ok {
		return e
	}
	feature := model.FeatureForPath(nodeAPI)
	switch {
	case e.Status == http.StatusNotFound && strings.HasPrefix(e.Message, "no such endpoint") && feature != "":
	case e.Status == http.StatusMethodNotAllowed && method == http.MethodPost && isScreenshotPath(nodeAPI):
		// GET screenshot is older than POST: an old node answers 405.
		feature = model.FeatureRecord
	default:
		return e
	}
	node, err := url.PathUnescape(seg)
	if err != nil {
		return e
	}
	info, err := c.NodeInfo(ctx, node)
	if err != nil || model.HasFeature(info.Version, info.APIFeatures, feature) {
		return e
	}
	since := model.NodeFeatureSince[feature]
	return &Error{
		Status: http.StatusNotFound, Code: model.ErrNotFound, Detail: model.DetailNeedsUpgrade,
		Message: fmt.Sprintf("node %s runs Knoll %s; %s needs Knoll v%s or newer. Upgrade it: %s",
			info.Name, displayVersion(info.Version), feature, since, UpgradeAdvice(node, info.Version, info.APIFeatures)),
	}
}

// isScreenshotPath reports whether a Node API path is dens/{id}/screenshot.
func isScreenshotPath(nodeAPI string) bool {
	p, _, _ := strings.Cut(nodeAPI, "?")
	parts := strings.Split(strings.TrimPrefix(strings.Trim(p, "/"), "api/v1/"), "/")
	return len(parts) == 3 && parts[0] == "dens" && parts[2] == "screenshot"
}

func displayVersion(v string) string {
	if v == "" {
		return "of an unknown version"
	}
	if v[0] >= '0' && v[0] <= '9' {
		return "v" + v
	}
	return v
}

// upgradeAllPath is the upgrade of all of the local hub.
const upgradeAllPath = "/api/v1/updates/all"

// CheckUpgradeAll fails unless the target is a local hub with the upgrade of all.
func (c *Client) CheckUpgradeAll(ctx context.Context) error {
	me, err := c.Me(ctx)
	if err != nil {
		return err
	}
	if me.Context != "local" {
		return &Error{Status: http.StatusConflict, Code: model.ErrConflict,
			Message: "the upgrade of all runs through the Knoll of this machine: start `knoll serve` or the app"}
	}
	if !slices.Contains(me.APIFeatures, model.HubFeatureUpgradeAll) {
		return &Error{Status: http.StatusConflict, Code: model.ErrConflict, Detail: model.DetailNeedsUpgrade,
			Message: fmt.Sprintf("the Knoll of this machine runs %s; the upgrade of all needs Knoll v%s or newer. Run: knoll update",
				displayVersion(me.Version), model.HubFeatureSince[model.HubFeatureUpgradeAll])}
	}
	return nil
}

// UpgradeAllPlan is what an upgrade of all would do now: each target with its versions, or why it is skipped (local hub only).
func (c *Client) UpgradeAllPlan(ctx context.Context) (*model.UpgradeAll, error) {
	return one[model.UpgradeAll](ctx, c, http.MethodGet, upgradeAllPath+"/plan", nil)
}

// StartUpgradeAll starts an upgrade of all: the nodes, then the relay hosts, then this machine (local hub only).
func (c *Client) StartUpgradeAll(ctx context.Context) (*model.UpgradeAll, error) {
	return one[model.UpgradeAll](ctx, c, http.MethodPost, upgradeAllPath, model.UpgradeAllRequest{Confirm: true})
}

// UpgradeAllRun is the running or the last upgrade of all; a 404 before the first one.
func (c *Client) UpgradeAllRun(ctx context.Context) (*model.UpgradeAll, error) {
	return one[model.UpgradeAll](ctx, c, http.MethodGet, upgradeAllPath, nil)
}

// CancelUpgradeAll cancels the targets of the upgrade of all that did not start yet.
func (c *Client) CancelUpgradeAll(ctx context.Context) (*model.UpgradeAll, error) {
	return one[model.UpgradeAll](ctx, c, http.MethodPost, upgradeAllPath+"/cancel", nil)
}

// RetryUpgradeAll runs one failed or canceled target of the last upgrade of all again.
func (c *Client) RetryUpgradeAll(ctx context.Context, id string) (*model.UpgradeAll, error) {
	return one[model.UpgradeAll](ctx, c, http.MethodPost, upgradeAllPath+"/retry", model.UpgradeAllRequest{ID: id})
}

// LocalUpdate is the update state of the Knoll of this machine (local hub only).
func (c *Client) LocalUpdate(ctx context.Context) (*model.UpdateStatus, error) {
	return one[model.UpdateStatus](ctx, c, http.MethodGet, "/api/v1/updates", nil)
}

// ProfileRelayUpdate is the update state of the relay host of a profile, through the local hub (relay operator only).
func (c *Client) ProfileRelayUpdate(ctx context.Context, profile string) (*model.UpdateStatus, error) {
	return one[model.UpdateStatus](ctx, c, http.MethodGet, profileRelayPath(profile)+"/api/v1/admin/update", nil)
}

// RestartStep is the step of this machine while its Knoll restarts into the new version (FollowUpgradeAll).
const RestartStep = "Knoll restarts"

// FollowUpgradeAll reads the upgrade of all every interval until it ends, and calls changed for each target
// whose state or step changes. This machine upgrades last and its Knoll restarts: the run then ends with
// the version that it runs after the restart. A done ctx returns the last run with ctx.Err().
func (c *Client) FollowUpgradeAll(ctx context.Context, run *model.UpgradeAll, interval time.Duration, changed func(model.UpgradeAllTarget)) (*model.UpgradeAll, error) {
	seen := map[string]string{}
	report := func() {
		for _, t := range run.Targets {
			key := t.State
			if t.Progress != nil {
				key += "\x00" + t.Progress.Step
			}
			if t.State != model.UpgradeAllPending && t.State != model.UpgradeAllSkipped && seen[t.ID] != key {
				seen[t.ID] = key
				changed(t)
			}
		}
	}
	for {
		report()
		if run.State != model.UpgradeAllRunRunning {
			return run, nil
		}
		select {
		case <-ctx.Done():
			return run, ctx.Err()
		case <-time.After(interval):
		}
		next, err := c.UpgradeAllRun(ctx)
		switch {
		case err == nil:
			run = next
		case ctx.Err() != nil:
		case localUpgrading(run) >= 0:
			return c.localAfterRestart(ctx, run, interval, changed)
		default:
			return run, err
		}
	}
}

// localUpgrading is the index of the target of this machine while it upgrades, or -1.
func localUpgrading(run *model.UpgradeAll) int {
	for i, t := range run.Targets {
		if t.Kind == model.UpgradeAllLocal && t.State == model.UpgradeAllRunning {
			return i
		}
	}
	return -1
}

// localAfterRestart waits up to ten minutes for the Knoll of this machine to answer after its upgrade, and
// ends the run with the version it runs.
func (c *Client) localAfterRestart(ctx context.Context, run *model.UpgradeAll, interval time.Duration, changed func(model.UpgradeAllTarget)) (*model.UpgradeAll, error) {
	t := &run.Targets[localUpgrading(run)]
	t.Progress = &model.Progress{Step: RestartStep}
	changed(*t)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	for {
		st, err := c.LocalUpdate(ctx)
		// The process before the restart and the old version that came back answer too, while the updater still works.
		if err == nil && (!model.VersionNewer(t.To, st.Current) || st.State != model.UpdateDownloading && st.State != model.UpdateInstalling) {
			t.Progress = nil
			if model.VersionNewer(t.To, st.Current) {
				t.State, t.Reason = model.UpgradeAllFailed, fmt.Sprintf("Still on %s after the restart.", displayVersion(st.Current))
				if r := st.Run; r != nil && r.To == strings.TrimPrefix(t.To, "v") {
					t.Reason = cmp.Or(st.FailedRun(r.ID), t.Reason)
				}
			} else {
				t.State = model.UpgradeAllDone
			}
			changed(*t)
			now := time.Now().UTC()
			run.State, run.EndedAt = model.UpgradeAllRunDone, &now
			return run, nil
		}
		select {
		case <-ctx.Done():
			return run, fmt.Errorf("the Knoll of this machine did not come back after its upgrade: %w", ctx.Err())
		case <-time.After(interval):
		}
	}
}

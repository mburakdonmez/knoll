package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Upgrade of all: every node and relay host that the user may upgrade, across every profile, then this
// machine. Each target runs the one upgrade of its kind through this hub (the same requests as the
// Upgrade buttons), so the hub offers its release files as for a single upgrade.

const (
	allParallel  = 3                // nodes that upgrade at the same time
	allPoll      = 2 * time.Second  // how often a running target is read
	allWait      = 20 * time.Minute // a target that did not come back with its new version by then failed
	allCallLimit = 30 * time.Second // one request to a target
)

// Phases of an upgrade of all, in order.
const (
	phaseNodes  = iota // nodes, allParallel at a time
	phaseRelays        // relay hosts and nodes that restart a relay, one at a time
	phaseLocal         // this machine, last: it restarts the app
	phases
)

func phaseOf(t model.UpgradeAllTarget) int {
	switch {
	case t.Kind == model.UpgradeAllLocal:
		return phaseLocal
	case t.Kind == model.UpgradeAllRelay || t.RestartsRelay:
		return phaseRelays
	}
	return phaseNodes
}

// relayIn is one relay of the profiles, for the plan.
type relayIn struct {
	url      string
	profiles []string
	profile  string // the profile of the operator, else the first profile
	operator bool
	info     *model.RelayInfo
	status   *model.UpdateStatus // GET /api/v1/admin/update (operator only)
	err      string              // why the relay or its update state did not answer
}

// planInput is what the plan of an upgrade of all reads.
type planInput struct {
	localID   string
	localName string
	local     *model.UpdateStatus // nil: this process does not update itself
	nodes     []model.NodeSummary // GET /api/v1/nodes
	relays    []relayIn
	latest    model.LatestReleases // the newest releases that the hub reads
}

// Skip reasons that the UI and the CLI show as they are.
const (
	reasonOffline      = "Offline."
	reasonNotAllowed   = `Not allowed: your role or the team rules do not give you "upgrade" on this node. Ask a team manager.`
	reasonHostNode     = "Also runs the relay: upgrading it restarts the relay, so it needs the relay operator role."
	reasonNotOperator  = "Needs the relay operator role."
	reasonContainer    = "Runs in a container: it upgrades with a new image on its machine."
	reasonNoUpdater    = "This Knoll does not update itself."
	reasonLocalRelay   = "This machine also runs the relay: upgrading it restarts the relay, so it needs the relay operator role."
	reasonRelayInstall = "The relay cannot install updates by itself."
)

func newest(v string) string { return fmt.Sprintf("Already on %s, the newest version.", vLabel(v)) }

func vLabel(v string) string {
	if v == "" {
		return "an unknown version"
	}
	return "v" + strings.TrimPrefix(v, "v")
}

// nextFor is the newer version for a Knoll of version current: the newer of its own check and the release
// that the hub reads for its channel, or "".
func nextFor(current string, st *model.UpdateStatus, latest model.LatestReleases) string {
	if st == nil || current == "" || st.State == model.UpdateUnsupported {
		return ""
	}
	hub := latest.Stable
	if st.Channel == model.UpdateChannelBeta {
		hub = latest.Beta
	}
	next := ""
	for _, v := range []string{st.Latest, hub} {
		if model.VersionNewer(v, current) && (next == "" || model.VersionNewer(v, next)) {
			next = v
		}
	}
	return strings.TrimPrefix(next, "v")
}

func isCask(st *model.UpdateStatus) bool {
	return st != nil && st.Method == model.UpdateMethodHomebrew && strings.Contains(st.Command, "--cask")
}

// nodeSkip is why node n cannot upgrade from here, or "" with the version it upgrades to.
func nodeSkip(n model.NodeSummary, latest model.LatestReleases) (reason, next string) {
	v := vLabel(n.Version)
	switch {
	case !n.Online:
		return reasonOffline, ""
	case !model.HasFeature(n.Version, n.APIFeatures, model.FeatureUpgrade):
		return fmt.Sprintf("Knoll %s cannot upgrade from here. Upgrade it once on that machine.", v), ""
	case n.Update != nil && n.Update.State == model.UpdateUnsupported:
		return n.Update.Detail, ""
	}
	if next = nextFor(n.Version, n.Update, latest); next == "" {
		return newest(n.Version), ""
	}
	switch {
	case n.Allowed != nil && !slices.Contains(n.Allowed, model.ActionUpgrade):
		return reasonNotAllowed, ""
	case isCask(n.Update) && !model.HasFeature(n.Version, n.APIFeatures, model.FeatureUpgradeCask):
		return fmt.Sprintf("Knoll %s on this Mac cannot upgrade from here. Upgrade it once in its own app.", v), ""
	case n.Update != nil && n.Update.Method == model.UpdateMethodImage:
		return reasonContainer, ""
	}
	return "", next
}

// relayName is the host of a relay URL.
func relayName(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

// planUpgradeAll is the plan of an upgrade of all: every node, relay host and this machine, in the order of the
// run, with the reason of each target that cannot upgrade from here. A node in a relay process upgrades once,
// as its relay (UpgradeAllTarget.Node), and a node that restarts a relay upgrades with the relay hosts.
func planUpgradeAll(in planInput) []model.UpgradeAllTarget {
	byProfile := map[string]int{}
	for i, r := range in.relays {
		for _, p := range r.profiles {
			byProfile[p] = i
		}
	}
	// hostOf is the relay whose process runs node id, or -1. A relay that names its node decides; an older
	// relay host is the relay of the profile through which a node with relay_host shows.
	hostOf := func(id string, seen []model.NodeSummary, relayHost bool) int {
		for i, r := range in.relays {
			if r.status != nil && r.status.Node != "" && r.status.Node == id {
				return i
			}
		}
		if !relayHost {
			return -1
		}
		for _, n := range seen {
			if i, ok := byProfile[n.Profile]; ok && (in.relays[i].status == nil || in.relays[i].status.Node == "") {
				return i
			}
		}
		return -1
	}

	// One target per node: a node shows once for each profile and team that sees it.
	var order []string
	groups := map[string][]model.NodeSummary{}
	for _, n := range in.nodes {
		if n.Via == "local" || n.Via == "self" || n.ID == in.localID {
			continue
		}
		if _, ok := groups[n.ID]; !ok {
			order = append(order, n.ID)
		}
		groups[n.ID] = append(groups[n.ID], n)
	}
	hosted := map[int]string{} // relay -> the name of the node in its process
	var nodes, relays []model.UpgradeAllTarget
	for _, id := range order {
		seen := groups[id]
		n := pickNode(seen)
		t := model.UpgradeAllTarget{ID: "node:" + id, Kind: model.UpgradeAllNode, Name: n.Name, Ref: n.Ref, From: n.Version, State: model.UpgradeAllPending}
		relayHost := slices.ContainsFunc(seen, func(s model.NodeSummary) bool { return s.Update != nil && s.Update.RelayHost })
		if r := hostOf(id, seen, relayHost); r >= 0 || relayHost {
			if r >= 0 && in.relays[r].operator {
				hosted[r] = n.Name
				continue
			}
			t.State, t.Reason, t.RestartsRelay = model.UpgradeAllSkipped, reasonHostNode, true
			relays = append(relays, t)
			continue
		}
		reason, next := nodeSkip(n, in.latest)
		t.To, t.RestartsRelay = next, n.Update != nil && n.Update.RestartsRelay
		if reason != "" {
			t.State, t.Reason = model.UpgradeAllSkipped, reason
		}
		if t.RestartsRelay {
			relays = append(relays, t)
		} else {
			nodes = append(nodes, t)
		}
	}

	localHost := in.local != nil && in.local.RelayHost
	localRelay := -1
	if localHost {
		localRelay = hostOf(in.localID, selfNodes(in), true)
		if localRelay >= 0 && in.relays[localRelay].operator {
			hosted[localRelay] = in.localName
		}
	}

	for i, r := range in.relays {
		relays = append(relays, relayTarget(r, hosted[i], in))
	}

	all := append(sortTargets(nodes), sortTargets(relays)...)
	if localHost && localRelay >= 0 && in.relays[localRelay].operator {
		return all // this machine upgrades as its relay
	}
	return append(all, localTarget(in, localHost))
}

// relayTarget is the target of relay r; node is the node of its process.
func relayTarget(r relayIn, node string, in planInput) model.UpgradeAllTarget {
	t := model.UpgradeAllTarget{ID: "relay:" + r.url, Kind: model.UpgradeAllRelay, Name: relayName(r.url), Profile: r.profile, Node: node,
		RestartsRelay: true, State: model.UpgradeAllSkipped}
	if r.info != nil {
		t.From = r.info.Version
	}
	st := r.status
	if st == nil && r.info != nil {
		st = &model.UpdateStatus{Current: r.info.Version, Latest: r.info.Latest}
	}
	var next string
	if st != nil {
		next = nextFor(t.From, st, in.latest)
	}
	features := []string{}
	if r.info != nil {
		features = model.InferFeatures(r.info.Version, r.info.APIFeatures, model.RelayFeatureSince)
	}
	v := vLabel(t.From)
	switch {
	case r.info == nil && r.err != "":
		t.Reason = "The relay does not answer: " + r.err
	case r.info != nil && next == "" && (r.status != nil || r.info.Latest != "" || in.latest.Stable != ""):
		t.Reason = newest(t.From)
	case !r.operator:
		t.Reason = reasonNotOperator
	case r.status == nil:
		t.Reason = "The relay does not answer: " + r.err
	case !slices.Contains(features, model.RelayFeatureUpgrade):
		t.Reason = fmt.Sprintf("Knoll %s on this relay cannot upgrade from here. Upgrade it once on its machine.", v)
	case st.Method == model.UpdateMethodImage:
		t.Reason = "The relay runs in a container: it upgrades with a new image on its machine."
	case st.AuthRequired && !slices.Contains(features, model.RelayFeatureUpgradeFiles):
		t.Reason = fmt.Sprintf("Knoll %s on this relay cannot read the releases or take the release files from here. Upgrade it once on its machine.", v)
	case next == "":
		t.Reason = newest(t.From)
	case st.Method == model.UpdateMethodNone:
		t.Reason = reasonRelayInstall
		if n := relayServiceNode(st, in.nodes); n != "" {
			t.Reason = fmt.Sprintf("The relay cannot install updates by itself: it upgrades with the node %s on the same machine.", n)
		} else if st.Detail != "" {
			t.Reason = st.Detail
		}
	default:
		t.State, t.To = model.UpgradeAllPending, next
	}
	return t
}

// localTarget is this machine. host: this process also runs a relay whose operator is not the user.
func localTarget(in planInput, host bool) model.UpgradeAllTarget {
	name := in.localName
	if name == "" {
		name = "This machine"
	}
	t := model.UpgradeAllTarget{ID: "local", Kind: model.UpgradeAllLocal, Name: name, State: model.UpgradeAllSkipped}
	st := in.local
	if st == nil {
		t.Reason = reasonNoUpdater
		return t
	}
	t.From, t.RestartsRelay = st.Current, st.RestartsRelay
	next := nextFor(st.Current, st, in.latest)
	switch {
	case st.State == model.UpdateUnsupported:
		t.Reason = st.Detail
	case next == "":
		t.Reason = newest(st.Current)
	case host:
		t.Reason = reasonLocalRelay
	case st.Method == model.UpdateMethodImage:
		t.Reason = reasonContainer
	case st.Method == model.UpdateMethodNone:
		t.Reason = st.Detail
		if t.Reason == "" {
			t.Reason = "Knoll cannot install updates on this machine."
		}
	default:
		t.State, t.To = model.UpgradeAllPending, next
	}
	return t
}

// selfNodes is this machine as the profiles see it.
func selfNodes(in planInput) []model.NodeSummary {
	var out []model.NodeSummary
	for _, n := range in.nodes {
		if n.Via == "self" || (n.ID == in.localID && n.Via != "local") {
			out = append(out, n)
		}
	}
	return out
}

// relayServiceNode is the name of the one node on the machine of a relay that cannot install, whose upgrade
// restarts the relay service; "" when it is not certain.
func relayServiceNode(st *model.UpdateStatus, nodes []model.NodeSummary) string {
	if st.Machine == "" || st.Unit == "" {
		return ""
	}
	found := ""
	for _, n := range nodes {
		if n.Update == nil || n.Update.Machine != st.Machine || !slices.Contains(n.Update.Restarts, st.Unit) {
			continue
		}
		if found != "" && found != n.Name {
			return ""
		}
		found = n.Name
	}
	return found
}

// pickNode is the view of a node to upgrade it through: online with the upgrade action first.
func pickNode(seen []model.NodeSummary) model.NodeSummary {
	best := seen[0]
	score := func(n model.NodeSummary) int {
		s := 0
		if n.Online {
			s += 2
		}
		if n.Allowed == nil || slices.Contains(n.Allowed, model.ActionUpgrade) {
			s++
		}
		return s
	}
	for _, n := range seen[1:] {
		if score(n) > score(best) {
			best = n
		}
	}
	return best
}

func sortTargets(ts []model.UpgradeAllTarget) []model.UpgradeAllTarget {
	slices.SortStableFunc(ts, func(a, b model.UpgradeAllTarget) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return ts
}

// upgradeOps upgrades one target: start asks for the upgrade, wait follows it until it runs the new version.
type upgradeOps interface {
	start(ctx context.Context, t model.UpgradeAllTarget) (job, to string, err error)
	wait(ctx context.Context, t model.UpgradeAllTarget, job string, progress func(*model.Progress)) error
}

// allRunner runs one upgrade of all at a time.
type allRunner struct {
	ops      upgradeOps
	parallel int
	timeout  time.Duration
	// path keeps the run while this machine upgrades: the new process shows its end (load). "": not kept.
	path string
	log  *slog.Logger

	mu     sync.Mutex
	run    *model.UpgradeAll
	cancel context.CancelFunc
	done   chan struct{}
}

func newAllRunner(ops upgradeOps) *allRunner {
	return &allRunner{ops: ops, parallel: allParallel, timeout: allWait, log: slog.Default()}
}

// saveLocked writes the run to path. The run of this machine restarts this process; the new one reads it (load).
func (a *allRunner) saveLocked() {
	if a.path == "" || a.run == nil {
		return
	}
	b, err := json.Marshal(a.run)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(a.path), 0o700)
	}
	if err == nil {
		tmp := a.path + ".tmp"
		if err = os.WriteFile(tmp, b, 0o600); err == nil {
			err = os.Rename(tmp, a.path)
		}
	}
	if err != nil {
		a.log.Warn("keep the upgrade of all", "err", err)
	}
}

// load reads the run that the process before this one kept. A target that ran when that process ended
// is this machine (it upgrades last and restarts): it is done when this process runs its version.
func (a *allRunner) load(current string) {
	if a.path == "" {
		return
	}
	b, err := os.ReadFile(a.path)
	if err != nil {
		return
	}
	var run model.UpgradeAll
	if json.Unmarshal(b, &run) != nil {
		return
	}
	if run.State == model.UpgradeAllRunRunning {
		for i := range run.Targets {
			t := &run.Targets[i]
			switch {
			case t.State == model.UpgradeAllPending:
				t.State, t.Reason = model.UpgradeAllCanceled, "Knoll on this machine restarted before it started."
			case t.State != model.UpgradeAllRunning:
			case t.Kind == model.UpgradeAllLocal && reached(current, t.To):
				t.State, t.Progress = model.UpgradeAllDone, nil
			default:
				t.State, t.Reason, t.Progress = model.UpgradeAllFailed, fmt.Sprintf("Knoll on this machine restarted on %s.", vLabel(current)), nil
			}
		}
		now := time.Now().UTC()
		run.State, run.EndedAt = model.UpgradeAllRunDone, &now
	}
	a.mu.Lock()
	a.run = &run
	a.saveLocked()
	a.mu.Unlock()
}

func (a *allRunner) snapshot() *model.UpgradeAll {
	if a.run == nil {
		return nil
	}
	out := *a.run
	out.Targets = slices.Clone(a.run.Targets)
	for i := range out.Targets {
		if p := out.Targets[i].Progress; p != nil {
			c := *p
			c.Steps = slices.Clone(p.Steps)
			out.Targets[i].Progress = &c
		}
	}
	return &out
}

// current is the run, or nil before the first one.
func (a *allRunner) current() *model.UpgradeAll {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.snapshot()
}

// begin starts a run of targets (a plan).
func (a *allRunner) begin(targets []model.UpgradeAllTarget) (*model.UpgradeAll, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.run != nil && a.run.State == model.UpgradeAllRunRunning {
		return nil, Conflict("An upgrade of all runs already")
	}
	now := time.Now().UTC()
	a.run = &model.UpgradeAll{Targets: slices.Clone(targets), State: model.UpgradeAllRunRunning, StartedAt: &now}
	a.saveLocked()
	a.goLocked()
	return a.snapshot(), nil
}

// retry runs the failed or canceled target id again, after the run ended.
func (a *allRunner) retry(id string) (*model.UpgradeAll, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.run == nil {
		return nil, NotFound("no upgrade of all ran")
	}
	if a.run.State == model.UpgradeAllRunRunning {
		return nil, Conflict("The upgrade of all runs: try again when it ends")
	}
	i := slices.IndexFunc(a.run.Targets, func(t model.UpgradeAllTarget) bool { return t.ID == id })
	if i < 0 {
		return nil, NotFound("no target %s in the upgrade of all", id)
	}
	t := &a.run.Targets[i]
	if t.State != model.UpgradeAllFailed && t.State != model.UpgradeAllCanceled {
		return nil, Conflict("%s is %s: only a failed or canceled target runs again", t.Name, t.State)
	}
	t.State, t.Reason, t.Job, t.Progress = model.UpgradeAllPending, "", "", nil
	a.run.State, a.run.EndedAt = model.UpgradeAllRunRunning, nil
	a.saveLocked()
	a.goLocked()
	return a.snapshot(), nil
}

// stop cancels the targets that did not start yet; the running ones end on their own.
func (a *allRunner) stop() (*model.UpgradeAll, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.run == nil {
		return nil, NotFound("no upgrade of all ran")
	}
	if a.run.State == model.UpgradeAllRunRunning {
		for i := range a.run.Targets {
			if t := &a.run.Targets[i]; t.State == model.UpgradeAllPending {
				t.State, t.Reason = model.UpgradeAllCanceled, "Canceled before it started."
			}
		}
		a.cancel()
		a.saveLocked()
	}
	return a.snapshot(), nil
}

// wait blocks until the run ends (tests).
func (a *allRunner) wait() {
	a.mu.Lock()
	done := a.done
	a.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (a *allRunner) goLocked() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	a.cancel, a.done = cancel, done
	go a.execute(ctx, cancel, done)
}

// execute runs the pending targets phase by phase. A canceled ctx stops the targets that did not start.
func (a *allRunner) execute(ctx context.Context, cancel context.CancelFunc, done chan struct{}) {
	defer close(done)
	defer cancel()
	for phase := range phases {
		limit := 1
		if phase == phaseNodes {
			limit = max(a.parallel, 1)
		}
		sem := make(chan struct{}, limit)
		var wg sync.WaitGroup
		for _, i := range a.pending(phase) {
			held := false
			select {
			case sem <- struct{}{}:
				held = true
			case <-ctx.Done():
			}
			if !a.claim(ctx, i) {
				if held {
					<-sem
				}
				continue
			}
			wg.Go(func() {
				defer func() { <-sem }()
				a.one(i)
			})
		}
		wg.Wait()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now().UTC()
	a.run.State, a.run.EndedAt = model.UpgradeAllRunDone, &now
	if ctx.Err() != nil {
		a.run.State = model.UpgradeAllRunCanceled
	}
	a.saveLocked()
}

func (a *allRunner) pending(phase int) []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []int
	for i, t := range a.run.Targets {
		if t.State == model.UpgradeAllPending && phaseOf(t) == phase {
			out = append(out, i)
		}
	}
	return out
}

// claim turns pending target i to running, or to canceled when ctx is done; false when it does not run.
func (a *allRunner) claim(ctx context.Context, i int) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	t := &a.run.Targets[i]
	if t.State != model.UpgradeAllPending {
		return false
	}
	if ctx.Err() != nil {
		t.State, t.Reason = model.UpgradeAllCanceled, "Canceled before it started."
		return false
	}
	t.State = model.UpgradeAllRunning
	a.saveLocked()
	return true
}

func (a *allRunner) update(i int, fn func(t *model.UpgradeAllTarget)) model.UpgradeAllTarget {
	a.mu.Lock()
	defer a.mu.Unlock()
	state := a.run.Targets[i].State
	fn(&a.run.Targets[i])
	if a.run.Targets[i].State != state {
		a.saveLocked()
	}
	return a.run.Targets[i]
}

// one upgrades target i to its end. A cancel does not stop a target that started.
func (a *allRunner) one(i int) {
	t := a.update(i, func(*model.UpgradeAllTarget) {})
	sctx, cancel := context.WithTimeout(context.Background(), allCallLimit)
	job, to, err := a.ops.start(sctx, t)
	cancel()
	if err != nil {
		a.update(i, func(t *model.UpgradeAllTarget) { t.State, t.Reason = model.UpgradeAllFailed, err.Error() })
		return
	}
	t = a.update(i, func(t *model.UpgradeAllTarget) {
		t.Job = job
		if model.VersionNewer(to, t.To) {
			t.To = strings.TrimPrefix(to, "v")
		}
	})
	wctx, cancel := context.WithTimeout(context.Background(), a.timeout)
	defer cancel()
	err = a.ops.wait(wctx, t, job, func(p *model.Progress) {
		a.update(i, func(t *model.UpgradeAllTarget) { t.Progress = p })
	})
	a.update(i, func(t *model.UpgradeAllTarget) {
		if err != nil {
			t.State, t.Reason = model.UpgradeAllFailed, err.Error()
			return
		}
		t.State = model.UpgradeAllDone
	})
}

// hubOps upgrades through the requests of this hub: the same paths as the Upgrade buttons.
type hubOps struct {
	h    *Hub
	poll time.Duration
}

func nodePath(t model.UpgradeAllTarget) string { return "/api/v1/nodes/" + t.Ref }

func relayPath(t model.UpgradeAllTarget) string {
	return "/api/v1/profiles/" + url.PathEscape(t.Profile) + "/relay"
}

func (o hubOps) start(ctx context.Context, t model.UpgradeAllTarget) (string, string, error) {
	switch t.Kind {
	case model.UpgradeAllLocal:
		u := o.h.b.Updater()
		if u == nil {
			return "", "", errors.New(reasonNoUpdater)
		}
		st, err := u.Apply(ctx)
		return "", st.Latest, err
	case model.UpgradeAllRelay:
		var res model.UpgradeResponse
		err := o.h.selfJSON(ctx, http.MethodPost, relayPath(t)+"/api/v1/admin/upgrade", model.UpgradeRequest{Confirm: true, Version: t.To}, &res)
		return jobID(res), res.Status.Latest, err
	}
	var res model.UpgradeResponse
	err := o.h.selfJSON(ctx, http.MethodPost, nodePath(t)+"/api/v1/upgrade", model.UpgradeRequest{Version: t.To}, &res)
	return jobID(res), res.Status.Latest, err
}

func jobID(res model.UpgradeResponse) string {
	if res.Job == nil {
		return ""
	}
	return res.Job.ID
}

// wait polls the target until it runs version t.To, fails, or ctx ends.
func (o hubOps) wait(ctx context.Context, t model.UpgradeAllTarget, job string, progress func(*model.Progress)) error {
	jobDone := job == ""
	for {
		done, err := o.check(ctx, t, job, &jobDone, progress)
		if done || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s did not come back with %s in %s", t.Name, vLabel(t.To), allWait)
		case <-time.After(o.poll):
		}
	}
}

// reached: version runs t.To or newer.
func reached(version, to string) bool { return version != "" && !model.VersionNewer(to, version) }

func (o hubOps) check(ctx context.Context, t model.UpgradeAllTarget, job string, jobDone *bool, progress func(*model.Progress)) (bool, error) {
	cctx, cancel := context.WithTimeout(ctx, allCallLimit)
	defer cancel()
	switch t.Kind {
	case model.UpgradeAllLocal:
		u := o.h.b.Updater()
		if u == nil {
			return false, errors.New(reasonNoUpdater)
		}
		return statusDone(u.Status(), t, job, progress)
	case model.UpgradeAllRelay:
		var st model.UpdateStatus
		if o.h.selfJSON(cctx, http.MethodGet, relayPath(t)+"/api/v1/admin/update", nil, &st) != nil {
			return false, nil // the relay restarts
		}
		return statusDone(st, t, job, progress)
	}
	var canceled error
	if !*jobDone {
		var jobs []model.Job
		_ = o.h.selfJSON(cctx, http.MethodGet, nodePath(t)+"/api/v1/jobs", nil, &jobs)
		// No answer or no job: the node restarts. After it, the node shows the job again with its result.
		if i := slices.IndexFunc(jobs, func(j model.Job) bool { return j.ID == job }); i >= 0 {
			j := jobs[i]
			if j.Progress != nil {
				progress(j.Progress)
			}
			switch j.State {
			case model.JobFailed:
				return false, errors.New(firstOf(j.Error, "The upgrade failed."))
			case model.JobCanceled: // by a user, or because the node restarts: only the node knows
				canceled = errors.New(firstOf(j.Error, "The upgrade canceled."))
			case model.JobDone:
				*jobDone = true
			default:
				return false, nil
			}
		}
	}
	var info model.NodeInfo
	if o.h.selfJSON(cctx, http.MethodGet, nodePath(t)+"/api/v1/node", nil, &info) != nil {
		return false, nil // the node restarts
	}
	if reached(info.Version, t.To) {
		return true, nil
	}
	if canceled != nil && info.Update.FailedRun(job) == "" && !info.Update.Runs(job) {
		return false, canceled
	}
	if info.Update != nil {
		return statusDone(*info.Update, t, job, progress)
	}
	return false, nil
}

// statusDone reads an update state: done when it runs t.To, an error when the install failed.
func statusDone(st model.UpdateStatus, t model.UpgradeAllTarget, run string, progress func(*model.Progress)) (bool, error) {
	if reached(st.Current, t.To) {
		return true, nil
	}
	if why := st.FailedRun(run); why != "" {
		return false, errors.New(why)
	}
	if st.Runs(run) {
		p := st.Run.Progress
		progress(&p)
	}
	installed := st.Installed && st.State != model.UpdateDownloading && st.State != model.UpdateInstalling // else it can still go back
	switch {
	case st.State == model.UpdateError:
		return false, fmt.Errorf("%s", firstOf(st.Error, "The update failed."))
	case installed && st.Command != "":
		return false, fmt.Errorf("Installed %s: run on that machine: %s", vLabel(t.To), st.Command)
	case installed:
		return true, nil // it runs the new version after its restart
	case st.Progress != nil:
		progress(st.Progress)
	}
	return false, nil
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// selfJSON sends one request through this hub and decodes a 2xx answer into out; an error answer is an *Error.
func (h *Hub) selfJSON(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader = http.NoBody
	var size int64
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, size = bytes.NewReader(b), int64(len(b))
	}
	resp, err := h.selfSend(ctx, method, path, body, size)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var eb model.ErrorBody
		msg := strings.TrimSpace(string(b))
		if json.Unmarshal(b, &eb) == nil && eb.Error.Message != "" {
			msg = eb.Error.Message
			if eb.Error.Command != "" {
				msg += ". Run on that machine: " + eb.Error.Command
			}
		}
		return &Error{Status: resp.StatusCode, Code: eb.Error.Code, Message: msg}
	}
	if out == nil || len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, out)
}

// upgradeAllPlan reads every node, relay and this machine, and plans an upgrade of all.
func (h *Hub) upgradeAllPlan(ctx context.Context) []model.UpgradeAllTarget {
	var in planInput
	in.nodes, _ = h.nodeList(ctx)
	in.localID, _ = h.b.LocalNode()
	for _, n := range in.nodes {
		if n.Via == "local" {
			in.localName = n.Name
		}
	}
	if u := h.b.Updater(); u != nil {
		st := u.Status()
		in.local = &st
	}
	if rel := h.b.Releases(); rel != nil {
		lctx, cancel := context.WithTimeout(ctx, allCallLimit)
		in.latest = rel.Latest(lctx)
		cancel()
	}
	states, err := h.profileStates(ctx)
	if err != nil {
		h.log.Warn("read profiles", "err", err)
	}
	idx := map[string]int{}
	for _, st := range states {
		i, ok := idx[st.entry.RelayURL]
		if !ok {
			i = len(in.relays)
			idx[st.entry.RelayURL] = i
			in.relays = append(in.relays, relayIn{url: st.entry.RelayURL, profile: st.entry.Name})
		}
		r := &in.relays[i]
		r.profiles = append(r.profiles, st.entry.Name)
		if st.err == nil && st.me.Operator && !r.operator {
			r.operator, r.profile = true, st.entry.Name
		}
	}
	var wg sync.WaitGroup
	for i := range in.relays {
		wg.Go(func() {
			r := &in.relays[i]
			p := model.UpgradeAllTarget{Profile: r.profile}
			cctx, cancel := context.WithTimeout(ctx, allCallLimit)
			defer cancel()
			var info model.RelayInfo
			if err := h.selfJSON(cctx, http.MethodGet, relayPath(p)+"/api/v1/relay/info", nil, &info); err != nil {
				r.err = err.Error()
				return
			}
			r.info = &info
			if !r.operator {
				return
			}
			var st model.UpdateStatus
			if err := h.selfJSON(cctx, http.MethodGet, relayPath(p)+"/api/v1/admin/update", nil, &st); err != nil {
				r.err = err.Error()
				return
			}
			r.status = &st
		})
	}
	wg.Wait()
	return planUpgradeAll(in)
}

func (h *Hub) upgradeAllRoutes(home string) {
	h.all = newAllRunner(hubOps{h: h, poll: allPoll})
	h.all.log = h.log
	if home != "" {
		h.all.path = filepath.Join(home, "updates", "upgrade-all.json")
		if u := h.b.Updater(); u != nil {
			h.all.load(u.Status().Current)
		}
	}
	h.mux.HandleFunc("GET /api/v1/updates/all/plan", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, model.UpgradeAll{Targets: h.upgradeAllPlan(r.Context())})
	})
	h.mux.HandleFunc("GET /api/v1/updates/all", func(w http.ResponseWriter, r *http.Request) {
		if run := h.all.current(); run != nil {
			writeJSON(w, http.StatusOK, run)
			return
		}
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no upgrade of all ran since Knoll started")
	})
	h.mux.HandleFunc("POST /api/v1/updates/all", func(w http.ResponseWriter, r *http.Request) {
		var req model.UpgradeAllRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		if !req.Confirm {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, `confirm the upgrade of all: each relay restart drops its nodes for a few seconds, and this app restarts (send {"confirm": true})`)
			return
		}
		if run := h.all.current(); run != nil && run.State == model.UpgradeAllRunRunning {
			h.writeErr(w, Conflict("An upgrade of all runs already"))
			return
		}
		run, err := h.all.begin(h.upgradeAllPlan(r.Context()))
		if err != nil {
			h.writeErr(w, err)
			return
		}
		h.log.Info("upgrade of all started", "targets", len(run.Targets))
		writeJSON(w, http.StatusAccepted, run)
	})
	h.mux.HandleFunc("POST /api/v1/updates/all/cancel", func(w http.ResponseWriter, r *http.Request) {
		h.respond(w, func() (any, error) { return h.all.stop() })
	})
	h.mux.HandleFunc("POST /api/v1/updates/all/retry", func(w http.ResponseWriter, r *http.Request) {
		var req model.UpgradeAllRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		h.respond(w, func() (any, error) { return h.all.retry(req.ID) })
	})
}

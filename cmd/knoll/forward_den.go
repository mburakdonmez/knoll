package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// errIntoNeedsHub: den entrances go through the entrances API of the local hub.
var errIntoNeedsHub = errors.New("--into needs the local Knoll hub 0.2.21 or newer: start the Knoll app or `knoll serve`")

// forwardInto runs `den forward <den> <spec>... --into <den>`.
func forwardInto(ctx context.Context, cmd *cobra.Command, t *apiclient.Target, n *model.NodeSummary, b *model.Den,
	into, intoNode string, specs []forwardSpec, bind string, persist bool) error {
	c := t.Client
	if !t.LocalForwards(ctx) || !c.HasEntrances(ctx) {
		return errIntoNeedsHub
	}
	ln, lb, err := c.FindDen(ctx, intoNode, into, apiclient.EffectSend)
	if err != nil {
		return err
	}
	e := &denEntrancer{hubSession: hubSession{target: t, out: cmd.OutOrStdout()}, node: apiclient.NodeRef(n), den: b, intoNode: apiclient.NodeRef(ln), into: lb}
	return e.run(ctx, specs, bind, persist)
}

// denEntrancer makes the den entrances of `den forward --into` in the local
// hub, holds them, and shows them until Ctrl-C. The holds go through the hub:
// when it restarts, it holds the entrances again or makes them again.
type denEntrancer struct {
	hubSession
	node, intoNode string // hub node refs of the target and of the listen den
	den, into      *model.Den
	items          []*heldEntrance
}

// heldEntrance is one entrance of the command, and the request that makes it
// again on the same port.
type heldEntrance struct {
	model.Entrance
	req  model.EntranceRequest
	hold *apiclient.Hold
	lost bool // it ended with a cut of its hold, and nobody made it again yet
	// unsure: the last create failed without a refusal, so the node can still
	// have its entrance.
	unsure bool
}

// set keeps e, and its current values for a new registration. The idle time of
// the node stays the default until somebody changes it.
func (i *heldEntrance) set(e model.Entrance) {
	if e.ID == i.ID && e.IdleTimeoutSec != i.IdleTimeoutSec {
		i.req.IdleTimeoutSec = e.IdleTimeoutSec
	}
	i.Entrance = e
	i.req.Port, i.req.Bind = e.Port, e.Bind
}

func (h *denEntrancer) label(e model.Entrance) string {
	return fmt.Sprintf("%s:%d -> %s:%d%s", h.into.Name, e.Port, h.den.Name, e.RemotePort, protoSuffix(e.Protocol))
}

// line is the label of e with its mode, its ref, and a bind address that is not the default.
func (h *denEntrancer) line(e model.Entrance) string {
	bind := ""
	if e.Bind != model.DefaultForwardBind {
		bind = ", bind " + e.Bind
	}
	return fmt.Sprintf("%s (%s%s, ref %s)", h.label(e), e.Mode, bind, e.Ref)
}

func (h *denEntrancer) run(ctx context.Context, specs []forwardSpec, bind string, persist bool) error {
	mode := model.ForwardEphemeral
	if persist {
		mode = model.ForwardPersistent
	}
	for _, s := range specs {
		port := s.local
		if s.auto {
			port = 0
		}
		req := model.EntranceRequest{
			Kind: model.EntranceDen, Node: h.node, Den: h.den.ID, RemotePort: s.remote, Protocol: s.proto,
			ListenNode: h.intoNode, ListenDen: h.into.ID, Port: port, Bind: bind, Mode: mode, CreatedBy: model.ForwardByCLI, Hold: !persist,
		}
		if !persist {
			req.HoldPID = os.Getpid()
		}
		e, err := h.client().CreateEntrance(ctx, req)
		if err != nil {
			h.stop()
			if free, ok := apiclient.IsPortInUse(err); ok && free != 0 {
				return fmt.Errorf("%w. Try `knoll den forward %s %d:%d%s --into %s`", err, model.CommandArg(h.den.Name, h.den.ID), s.remote, free, protoSuffix(s.proto),
					model.CommandArg(h.into.Name, h.into.ID))
			}
			return err
		}
		i := &heldEntrance{req: req}
		i.set(*e)
		h.items = append(h.items, i)
		if !persist {
			// The node ends the entrance when this hold closes: at Ctrl-C, or when this process dies.
			if i.hold, err = h.open(ctx, *e); err != nil {
				h.stop()
				return err
			}
		}
		say(h.out, "Forwarding %s\n", h.line(*e))
		if e.State != model.ForwardListening && e.Message != "" {
			say(h.out, "  %s: %s\n", e.State, e.Message)
		}
	}
	if persist {
		sayln(h.out, "The node keeps it, also after a restart. Stop it with `knoll den forwards stop <ref>`.")
		return nil
	}
	sayln(h.out, "The Knoll UI shows it. Ctrl-C stops it.")
	err := h.watch(ctx, func(ctx context.Context) (int, error) {
		return eachForward(&h.items, func(i *heldEntrance) (bool, error) { return h.check(ctx, i) })
	})
	h.stop()
	return err
}

// open opens the hold of e. The hold lasts until ctx ends, only its start has a time limit.
func (h *denEntrancer) open(ctx context.Context, e model.Entrance) (*apiclient.Hold, error) {
	hctx, cancel := context.WithCancel(ctx)
	return limited(ctx, &h.hubSession, theNode, forwardCreateLimit, func(lctx context.Context) (*apiclient.Hold, error) {
		stop := context.AfterFunc(lctx, cancel)
		hold, err := h.client().HoldDenEntrance(hctx, e.ListenNode, e.ListenDen, e.ID)
		switch {
		case !stop():
			return nil, lctx.Err()
		case err != nil:
			cancel()
			return nil, err
		}
		return hold, nil
	})
}

// check reads one entrance and prints its changes. It holds an entrance again
// whose hold ended, and makes an entrance again that ended with its hold. keep
// is false when the entrance is no longer one of this command.
func (h *denEntrancer) check(ctx context.Context, i *heldEntrance) (keep bool, err error) {
	e, err := limited(ctx, &h.hubSession, theNode, forwardReadLimit, func(ctx context.Context) (*model.Entrance, error) {
		return h.client().Entrance(ctx, i.Ref)
	})
	if err == nil {
		prev := i.Entrance
		i.set(*e) // before the hold: a new registration needs these values when the hold fails
		if !h.show(ctx, i, prev) {
			return false, nil
		}
		err = h.holdAgain(ctx, i)
	}
	if apiclient.IsNotFound(err) {
		if h.cut(ctx, i) {
			return true, h.renew(ctx, i)
		}
		say(h.out, "%s: the entrance is gone (somebody stopped or removed it, or a den is gone)\n", h.label(i.Entrance))
		return false, nil
	}
	return true, err
}

// show prints the changes of i since prev. It returns false when the entrance
// is no longer one of this command.
func (h *denEntrancer) show(ctx context.Context, i *heldEntrance, prev model.Entrance) bool {
	e, label := i.Entrance, h.label(i.Entrance)
	switch {
	case e.Mode == model.ForwardPersistent:
		say(h.out, "%s: now persistent, the node keeps it\n", label)
		return false
	case e.State == model.ForwardDisabled || e.State == model.ForwardError || e.State == model.ForwardStopped:
		say(h.out, "%s: %s: stopped\n", label, dash(e.Message))
		_, _ = limited(ctx, &h.hubSession, theNode, forwardReadLimit, func(ctx context.Context) (struct{}, error) {
			return struct{}{}, h.client().RemoveEntrance(ctx, i.Ref)
		})
		return false
	case e.State != prev.State:
		say(h.out, "%s: %s%s\n", label, e.State, suffix(e.Message))
	case e.Protocol == model.PortProtocolUDP && (e.Flows != prev.Flows || e.BytesIn+e.BytesOut != prev.BytesIn+prev.BytesOut && e.Flows > 0):
		say(h.out, "%s: %s, %s in, %s out\n", label, plural(e.Flows, "flow"), bytesLabel(e.BytesIn), bytesLabel(e.BytesOut))
	case e.Connections != prev.Connections || (e.BytesIn+e.BytesOut != prev.BytesIn+prev.BytesOut && e.Connections > 0):
		say(h.out, "%s: %s, %s in, %s out\n", label, plural(e.Connections, "connection"), bytesLabel(e.BytesIn), bytesLabel(e.BytesOut))
	}
	return true
}

// cut explains an entrance that the node does not have: false when a user or
// the node ended it, which the node says at the end of the hold. True when the
// hold was cut: the node then removed the entrance, or it restarted.
func (h *denEntrancer) cut(ctx context.Context, i *heldEntrance) bool {
	if !i.lost {
		select {
		case <-i.hold.Done():
		case <-ctx.Done():
		case <-time.After(forwardHoldWait):
		}
		i.lost = !i.hold.Ended()
	}
	return i.lost
}

// holdAgain opens the hold of i when it ended. The entrance can outlive its
// hold for a moment, or on a node that did not see the hub go.
func (h *denEntrancer) holdAgain(ctx context.Context, i *heldEntrance) error {
	select {
	case <-i.hold.Done():
	default:
		return nil
	}
	hold, err := h.open(ctx, i.Entrance)
	if err == nil {
		i.hold = hold
	}
	return err
}

// renew makes i again on the same port after a cut of its hold.
func (h *denEntrancer) renew(ctx context.Context, i *heldEntrance) error {
	h.startGrace()
	e, err := h.make(ctx, i)
	if err != nil {
		return fmt.Errorf("cannot forward %s again: %w", h.label(i.Entrance), err)
	}
	i.set(*e)
	i.lost, i.unsure, h.renewed = false, false, true
	say(h.out, "Forwarding again %s\n", h.line(*e))
	return nil
}

// make returns the held entrance of i.req: the one of a create whose answer was lost, or a new one.
func (h *denEntrancer) make(ctx context.Context, i *heldEntrance) (e *model.Entrance, err error) {
	if i.unsure {
		if e, err = h.find(ctx, i.req); err != nil {
			return nil, err
		}
	}
	if e == nil {
		if err := h.checkDens(ctx, i); err != nil {
			return nil, err
		}
		e, err = limited(ctx, &h.hubSession, theNode, forwardCreateLimit, func(ctx context.Context) (*model.Entrance, error) {
			return h.client().CreateEntrance(ctx, i.req)
		})
		if err != nil {
			return nil, h.refused(err, &i.unsure, true)
		}
	}
	i.unsure = true // until the hold is open
	hold, err := h.open(ctx, *e)
	switch {
	case apiclient.IsNotFound(err):
		return nil, notReady{error: err}
	case err != nil:
		return nil, err
	}
	i.hold = hold
	return e, nil
}

// checkDens reads both dens before a create. The target den can be stopped: the
// entrance then waits for it.
func (h *denEntrancer) checkDens(ctx context.Context, i *heldEntrance) error {
	b, err := h.readDen(ctx, h.node, h.den.ID)
	if err != nil {
		return err
	}
	if err := checkEnabled(b, i.req.RemotePort, i.req.Protocol); err != nil {
		return err
	}
	if b, err = h.readDen(ctx, h.intoNode, h.into.ID); err != nil {
		return err
	}
	return h.checkRunning(b)
}

// find returns the entrance that a create of req with a lost answer made, or nil.
func (h *denEntrancer) find(ctx context.Context, req model.EntranceRequest) (*model.Entrance, error) {
	return limited(ctx, &h.hubSession, theNode, forwardReadLimit, func(ctx context.Context) (*model.Entrance, error) {
		es, err := h.client().DenEntrances(ctx, req.ListenNode, req.ListenDen)
		for _, e := range es {
			if e.Mode == req.Mode && e.CreatedBy == req.CreatedBy && e.Den == req.Den && e.RemotePort == req.RemotePort &&
				e.Protocol == req.Protocol && e.Port == req.Port && e.Bind == req.Bind {
				return h.client().Entrance(ctx, "n:"+req.ListenNode+":"+e.ID)
			}
		}
		return nil, err
	})
}

// stop removes the ephemeral entrances of this command. An entrance that
// became persistent stays. The closed hold also ends them on the node.
func (h *denEntrancer) stop() {
	ctx, cancel := h.stopContext()
	defer cancel()
	for _, i := range h.items {
		if i.lost {
			continue
		}
		e, err := h.client().Entrance(ctx, i.Ref)
		switch {
		case apiclient.IsNotFound(err):
			if i.hold != nil && i.hold.Ended() {
				continue // it ended before this stop
			}
		case err != nil || e.Mode != model.ForwardEphemeral:
			continue
		default:
			if err := h.client().RemoveEntrance(ctx, i.Ref); err != nil && !apiclient.IsNotFound(err) {
				continue
			}
		}
		say(h.out, "Stopped %s\n", h.label(i.Entrance))
	}
}

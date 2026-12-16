package main

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	ln, lb, err := c.FindDen(ctx, intoNode, into)
	if err != nil {
		return err
	}
	e := &denEntrancer{c: c, node: apiclient.NodeRef(n), den: b, intoNode: apiclient.NodeRef(ln), into: lb, out: cmd.OutOrStdout()}
	return e.run(ctx, specs, bind, persist)
}

// denEntrancer makes the den entrances of `den forward --into` in
// the local hub, holds them, and shows them until Ctrl-C.
type denEntrancer struct {
	c              *apiclient.Client
	node, intoNode string // hub node refs of the target and of the listen den
	den, into      *model.Den
	out            io.Writer
}

func (h *denEntrancer) label(e model.Entrance) string {
	return fmt.Sprintf("%s:%d -> %s:%d%s", h.into.Name, e.Port, h.den.Name, e.RemotePort, protoSuffix(e.Protocol))
}

func (h *denEntrancer) run(ctx context.Context, specs []forwardSpec, bind string, persist bool) error {
	mode := model.ForwardEphemeral
	if persist {
		mode = model.ForwardPersistent
	}
	var made []model.Entrance
	for _, s := range specs {
		port := s.local
		if s.auto {
			port = 0
		}
		e, err := h.c.CreateEntrance(ctx, model.EntranceRequest{
			Kind: model.EntranceDen, Node: h.node, Den: h.den.ID, RemotePort: s.remote, Protocol: s.proto,
			ListenNode: h.intoNode, ListenDen: h.into.ID, Port: port, Bind: bind, Mode: mode, CreatedBy: model.ForwardByCLI, Hold: !persist,
		})
		if err != nil {
			h.stop(made)
			if free, ok := apiclient.IsPortInUse(err); ok && free != 0 {
				return fmt.Errorf("%w. Try `knoll den forward %s %d:%d%s --into %s`", err, h.den.Name, s.remote, free, protoSuffix(s.proto), h.into.Name)
			}
			return err
		}
		if !persist {
			// The node ends the entrance when this hold closes: at Ctrl-C, or when this process dies.
			if _, err := h.c.HoldDenEntrance(ctx, e.ListenNode, e.ListenDen, e.ID); err != nil {
				h.stop(append(made, *e))
				return err
			}
		}
		made = append(made, *e)
		fmt.Fprintf(h.out, "Forwarding %s (%s, ref %s)\n", h.label(*e), e.Mode, e.Ref)
		if e.State != model.ForwardListening && e.Message != "" {
			fmt.Fprintf(h.out, "  %s: %s\n", e.State, e.Message)
		}
	}
	if persist {
		fmt.Fprintln(h.out, "The node keeps it, also after a restart. Stop it with `knoll den forwards stop <ref>`.")
		return nil
	}
	fmt.Fprintln(h.out, "The Knoll UI shows it. Ctrl-C stops it.")
	return h.watch(ctx, made)
}

// watch prints changes of the entrances until Ctrl-C or until none is left.
func (h *denEntrancer) watch(ctx context.Context, made []model.Entrance) error {
	last := map[string]model.Entrance{}
	for _, e := range made {
		last[e.Ref] = e
	}
	t := time.NewTicker(forwardWatch)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			h.stop(made)
			return nil
		case <-t.C:
		}
		for ref, prev := range last {
			e, err := h.c.Entrance(ctx, ref)
			switch {
			case ctx.Err() != nil:
				continue
			case apiclient.IsNotFound(err):
				fmt.Fprintf(h.out, "%s: the entrance is gone (removed in the UI, or a den is gone)\n", h.label(prev))
				delete(last, ref)
				continue
			case err != nil:
				// The hub or the relay can restart: try again on the next tick.
				continue
			}
			label := h.label(*e)
			switch {
			case e.Mode == model.ForwardPersistent:
				fmt.Fprintf(h.out, "%s: now persistent, the node keeps it\n", label)
				delete(last, ref)
				continue
			case e.State == model.ForwardDisabled || e.State == model.ForwardError || e.State == model.ForwardStopped:
				fmt.Fprintf(h.out, "%s: %s: stopped\n", label, dash(e.Message))
				_ = h.c.RemoveEntrance(ctx, ref)
				delete(last, ref)
				continue
			case e.State != prev.State:
				fmt.Fprintf(h.out, "%s: %s%s\n", label, e.State, suffix(e.Message))
			case e.Protocol == model.PortProtocolUDP && (e.Flows != prev.Flows || e.BytesIn+e.BytesOut != prev.BytesIn+prev.BytesOut && e.Flows > 0):
				fmt.Fprintf(h.out, "%s: %s, %s in, %s out\n", label, plural(e.Flows, "flow"), bytesLabel(e.BytesIn), bytesLabel(e.BytesOut))
			case e.Connections != prev.Connections || (e.BytesIn+e.BytesOut != prev.BytesIn+prev.BytesOut && e.Connections > 0):
				fmt.Fprintf(h.out, "%s: %s, %s in, %s out\n", label, plural(e.Connections, "connection"), bytesLabel(e.BytesIn), bytesLabel(e.BytesOut))
			default:
				continue
			}
			last[ref] = *e
		}
		if len(last) == 0 {
			return errors.New("no forwarded port is left")
		}
	}
}

// stop removes the ephemeral entrances of this command. An entrance that
// became persistent stays. The closed hold also ends them on the node.
func (h *denEntrancer) stop(made []model.Entrance) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, m := range made {
		e, err := h.c.Entrance(ctx, m.Ref)
		switch {
		case apiclient.IsNotFound(err):
		case err != nil || e.Mode != model.ForwardEphemeral:
			continue
		default:
			if err := h.c.RemoveEntrance(ctx, m.Ref); err != nil && !apiclient.IsNotFound(err) {
				continue
			}
		}
		fmt.Fprintf(h.out, "Stopped %s\n", h.label(m))
	}
}

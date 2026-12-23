package main

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// hubForwarder makes the forwards of `den forward` in the local hub and
// shows them until Ctrl-C. When the hub restarts, it makes them again.
type hubForwarder struct {
	hubSession
	node  string
	den   *model.Den
	items []*hubForward
}

// hubForward is one forward of the command, and the request that makes it
// again on the same local port.
type hubForward struct {
	model.Forward
	req      model.ForwardRequest
	instance string // the hub process that made it
	// unsure: the answer of the last create was lost, so the hub can still have
	// its listener.
	unsure bool
}

// set keeps f, and its current values for a new registration.
func (i *hubForward) set(f model.Forward) {
	i.Forward = f
	i.req.LocalPort, i.req.Bind, i.req.IdleTimeoutSec = f.LocalPort, f.Bind, f.IdleTimeoutSec
}

func forwardAddr(f model.Forward) string {
	return net.JoinHostPort(f.Bind, strconv.Itoa(f.LocalPort))
}

func (h *hubForwarder) label(f model.Forward) string {
	return fmt.Sprintf("%s -> %s:%d%s", forwardAddr(f), h.den.Name, f.RemotePort, protoSuffix(f.Protocol))
}

func (h *hubForwarder) run(ctx context.Context, specs []forwardSpec, bind string, persist bool) error {
	mode, pid := model.ForwardEphemeral, os.Getpid()
	if persist {
		mode, pid = model.ForwardPersistent, 0
	} else if err := h.identify(ctx); err != nil {
		return err
	}
	for _, s := range specs {
		local := s.local
		if s.auto {
			local = 0
		}
		req := model.ForwardRequest{
			Node: h.node, Den: h.den.ID, RemotePort: s.remote, Protocol: s.proto, LocalPort: local, Bind: bind,
			Mode: mode, CreatedBy: model.ForwardByCLI, OwnerPID: pid,
		}
		f, err := h.client().CreateForward(ctx, req)
		if err != nil {
			if !persist {
				h.stop()
			}
			if free, ok := apiclient.IsPortInUse(err); ok && free != 0 {
				return fmt.Errorf("%w. Try `knoll den forward %s %d:%d%s%s`", err, h.den.Name, s.remote, free, protoSuffix(s.proto), nodeFlag())
			}
			return err
		}
		i := &hubForward{req: req, instance: h.current}
		i.set(*f)
		h.items = append(h.items, i)
		fmt.Fprintf(h.out, "Forwarding %s (%s, id %s)\n", h.label(*f), f.Mode, f.ID)
		if f.State != model.ForwardListening && f.Message != "" {
			fmt.Fprintf(h.out, "  %s: %s\n", f.State, f.Message)
		}
	}
	if persist {
		fmt.Fprintln(h.out, "The local hub keeps it. Stop it with `knoll den forwards stop <id>`.")
		return nil
	}
	fmt.Fprintln(h.out, "The Knoll UI shows it. Ctrl-C stops it.")
	err := h.watch(ctx, func(ctx context.Context) (int, error) {
		return eachForward(&h.items, func(i *hubForward) (bool, error) { return h.check(ctx, i) })
	})
	h.stop()
	return err
}

// check reads one forward and prints its changes. It makes a forward again
// that a restarted hub does not have. keep is false when the forward is no
// longer one of this command.
func (h *hubForwarder) check(ctx context.Context, i *hubForward) (keep bool, err error) {
	f, err := limited(ctx, &h.hubSession, theHub, forwardReadLimit, func(ctx context.Context) (*model.Forward, error) {
		return h.client().Forward(ctx, i.ID)
	})
	if apiclient.IsNotFound(err) {
		restarted, err := h.lost(ctx, i.instance)
		if err != nil {
			return true, err
		}
		if restarted {
			return true, h.renew(ctx, i)
		}
		why := "somebody stopped or removed it"
		if i.instance == "" {
			why += ", or the hub restarted" // a 0.3.1 hub does not tell
		}
		fmt.Fprintf(h.out, "%s:%d: the forward %s is gone (%s)\n", h.den.Name, i.RemotePort, i.ID, why)
		return false, nil
	}
	if err != nil {
		return true, err
	}
	label, prev := h.label(*f), i.Forward
	i.set(*f)
	switch {
	case f.Mode == model.ForwardPersistent:
		fmt.Fprintf(h.out, "%s: now persistent, the local hub keeps it\n", label)
		return false, nil
	case f.State == model.ForwardDisabled || f.State == model.ForwardError || f.State == model.ForwardStopped:
		fmt.Fprintf(h.out, "%s: %s: stopped\n", label, dash(f.Message))
		_, _ = limited(ctx, &h.hubSession, theHub, forwardReadLimit, func(ctx context.Context) (struct{}, error) {
			return struct{}{}, h.client().DeleteForward(ctx, f.ID)
		})
		return false, nil
	case f.State != prev.State:
		fmt.Fprintf(h.out, "%s: %s%s\n", label, f.State, suffix(f.Message))
	case f.Protocol == model.PortProtocolUDP && (f.Flows != prev.Flows || f.BytesIn+f.BytesOut != prev.BytesIn+prev.BytesOut && f.Flows > 0):
		fmt.Fprintf(h.out, "%s: %s, %s in, %s out\n", label, plural(f.Flows, "flow"), bytesLabel(f.BytesIn), bytesLabel(f.BytesOut))
	case f.Connections != prev.Connections || (f.BytesIn+f.BytesOut != prev.BytesIn+prev.BytesOut && f.Connections > 0):
		fmt.Fprintf(h.out, "%s: %s, %s in, %s out\n", label, plural(f.Connections, "connection"), bytesLabel(f.BytesIn), bytesLabel(f.BytesOut))
	}
	return true, nil
}

// renew makes i again on the same local port in a hub that restarted.
func (h *hubForwarder) renew(ctx context.Context, i *hubForward) error {
	f, err := h.make(ctx, i)
	if err != nil {
		return fmt.Errorf("cannot forward %s again: %w", h.label(i.Forward), err)
	}
	i.set(*f)
	i.instance, i.unsure, h.renewed = h.current, false, true
	fmt.Fprintf(h.out, "Forwarding again %s (%s, id %s)\n", h.label(*f), f.Mode, f.ID)
	return nil
}

// make returns the forward of i.req: the one of a create whose answer was lost, or a new one.
func (h *hubForwarder) make(ctx context.Context, i *hubForward) (*model.Forward, error) {
	f, err := h.find(ctx, i.req)
	if f != nil || err != nil {
		return f, err
	}
	b, err := h.readDen(ctx, h.node, h.den.ID)
	if err != nil {
		return nil, err
	}
	if err := checkEnabled(b, i.req.RemotePort, i.req.Protocol); err != nil {
		return nil, err
	}
	if err := h.checkRunning(b); err != nil {
		return nil, err
	}
	f, err = limited(ctx, &h.hubSession, theNode, forwardCreateLimit, func(ctx context.Context) (*model.Forward, error) {
		return h.client().CreateForward(ctx, i.req)
	})
	if err != nil {
		return nil, h.refused(err, &i.unsure, i.unsure)
	}
	return f, nil
}

// find returns the forward of this process that req made before, or nil: the
// answer of a create can be lost.
func (h *hubForwarder) find(ctx context.Context, req model.ForwardRequest) (*model.Forward, error) {
	fs, err := limited(ctx, &h.hubSession, theHub, forwardReadLimit, func(ctx context.Context) ([]model.Forward, error) {
		return h.client().Forwards(ctx, req.Node, req.Den)
	})
	for _, f := range fs {
		if f.OwnerPID == req.OwnerPID && f.Mode == req.Mode && f.RemotePort == req.RemotePort && cmp.Or(f.Protocol, model.PortProtocolTCP) == req.Protocol &&
			f.LocalPort == req.LocalPort && f.Bind == req.Bind {
			return &f, nil
		}
	}
	return nil, err
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// protoSuffix is "/udp" for UDP, else "".
func protoSuffix(proto string) string {
	if proto == model.PortProtocolUDP {
		return "/udp"
	}
	return ""
}
func suffix(msg string) string {
	if msg == "" {
		return ""
	}
	return ": " + msg
}

// stop ends the ephemeral forwards of this process. A forward that became
// persistent stays.
func (h *hubForwarder) stop() {
	ctx, cancel := h.stopContext()
	defer cancel()
	for _, i := range h.items {
		f, err := h.client().Forward(ctx, i.ID)
		if err != nil || f.Mode != model.ForwardEphemeral || f.OwnerPID != os.Getpid() {
			continue
		}
		if err := h.client().DeleteForward(ctx, f.ID); err == nil {
			fmt.Fprintf(h.out, "Stopped %s -> %s:%d\n", forwardAddr(*f), h.den.Name, f.RemotePort)
		}
	}
}

func bytesLabel(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// forwardsClient returns the client of the target and its forwards (apiclient.ForwardSet).
func forwardsClient(ctx context.Context) (*apiclient.Client, *apiclient.ForwardSet, error) {
	t, err := newTarget(ctx)
	if err != nil {
		return nil, nil, err
	}
	s, err := t.ForwardSet(ctx)
	if err != nil {
		return nil, nil, err
	}
	return t.Client, s, nil
}

// findForward is ForwardSet.Find with the command that lists the forwards.
func findForward(ctx context.Context, s *apiclient.ForwardSet, id string) (*model.Entrance, error) {
	e, err := s.Find(ctx, id)
	if apiclient.IsNotFound(err) {
		return nil, fmt.Errorf("%w: list them with `knoll den forwards`", err)
	}
	return e, err
}

// entranceAddr is the address where an entrance accepts traffic.
func entranceAddr(e model.Entrance) string {
	switch {
	case e.URL != "":
		return e.URL
	case e.Kind == model.EntranceDen:
		return net.JoinHostPort(dash(cmp.Or(e.ListenDenName, e.ListenDen)), strconv.Itoa(e.Port))
	}
	return net.JoinHostPort(e.Bind, strconv.Itoa(e.Port))
}

// entranceAccess is who may use an entrance: "-" for machine and den
// entrances, PUBLIC for public ones (a relay port is public by protocol),
// then the IP allow list and the expiry when set.
func entranceAccess(e model.Entrance) string {
	who := "-"
	switch {
	case e.Kind == model.EntranceRelayPort, e.Access != nil && e.Access.Who == model.AccessPublic:
		who = "PUBLIC"
	case e.Access != nil:
		who = e.Access.Who
	}
	if e.Access != nil && len(e.Access.AllowIPs) > 0 {
		who += " from " + strings.Join(e.Access.AllowIPs, ",")
	}
	if e.Access != nil && e.Access.ExpiresAt != nil {
		who += " until " + e.Access.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return who
}

// entranceState is the state, and the team limit that stopped traffic in the last minute.
func entranceState(e model.Entrance) string {
	if e.Limit != nil {
		return e.State + " (limited: " + e.Limit.Kind + ")"
	}
	return e.State
}

// entranceConns is the open TCP connections, or the UDP flows.
func entranceConns(e model.Entrance) string {
	if e.Protocol == model.PortProtocolUDP {
		return plural(e.Flows, "flow")
	}
	return strconv.Itoa(e.Connections)
}

func denForwardsCmd() *cobra.Command {
	var kind, protocol, into string
	cmd := &cobra.Command{
		Use:     "forwards [<den>]",
		Aliases: []string{"fwd"},
		Short:   "List, start, stop, change and remove the forwards of the Knoll hub",
		Long: "List the forwards of the Knoll hub on this machine: the ones made in the UI, with\n" +
			"`knoll den forward`, or by an agent. With a den, list only its forwards. See ports.md.",
		Example: `  knoll den forwards
  knoll den forwards dev --kind machine --protocol tcp
  knoll den forwards --into app         # ports of other dens that open inside app
  knoll den forwards stop 3f2a
  knoll den forwards edit 3f2a --local-port 18080
  knoll den forwards edit r:p:t:e1 --who link --new-link
  knoll den forwards start 3f2a
  knoll den forwards rm 3f2a`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, es, err := forwardsClient(ctx)
			if err != nil {
				return err
			}
			f := apiclient.EntranceFilter{Kind: kind, Protocol: protocol}
			if len(args) == 1 {
				n, b, err := target(ctx, c, args[0])
				if err != nil {
					return err
				}
				f.Node, f.Den = apiclient.NodeRef(n), b.ID
			}
			if into != "" {
				_, b, err := target(ctx, c, into)
				if err != nil {
					return err
				}
				f.ListenDen = b.ID
			}
			l, err := es.List(ctx, f)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if cli.json {
				return printJSON(out, l)
			}
			for _, e := range l.Errors {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", dash(e.Name), e.Error)
			}
			if len(l.Entrances) == 0 {
				fmt.Fprintln(out, "No forwards. Make one with `knoll den forward <den> <port>`.")
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tKIND\tDEN\tREMOTE\tADDRESS\tACCESS\tMODE\tSTATE\tCONNS\tBYTES IN/OUT\tBY\tMESSAGE")
			for _, e := range l.Entrances {
				by := e.CreatedBy
				if e.OwnerPID > 0 {
					by += fmt.Sprintf(" (pid %d)", e.OwnerPID)
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%d/%s\t%s\t%s\t%s\t%s\t%s\t%s/%s\t%s\t%s\n", e.ID, e.Kind, dash(cmp.Or(e.DenName, e.Den)), e.RemotePort, e.Protocol,
					entranceAddr(e), entranceAccess(e), e.Mode, entranceState(e), entranceConns(e), bytesLabel(e.BytesIn), bytesLabel(e.BytesOut),
					dash(by), dash(e.Message))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "list only this kind: machine, den, route, relay_port or connect")
	cmd.Flags().StringVar(&protocol, "protocol", "", "list only this protocol: tcp or udp")
	cmd.Flags().StringVar(&into, "into", "", "list only the den entrances that open inside this den (id or name)")
	cmd.AddCommand(forwardsActionCmd("start", "Start a stopped forward: listen again", model.EntrancePatch{Running: new(true)}),
		forwardsActionCmd("stop", "Stop a forward; an ephemeral forward is removed", model.EntrancePatch{Running: new(false)}),
		forwardsRmCmd(), forwardsEditCmd())
	return cmd
}

// forwardsActionCmd sends patch to one forward and prints the result.
func forwardsActionCmd(use, short string, patch model.EntrancePatch) *cobra.Command {
	return &cobra.Command{
		Use:   use + " <id>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return patchForward(cmd, args[0], func(model.Entrance) (model.EntrancePatch, error) { return patch, nil })
		},
	}
}

// patchForward finds the forward id, sends the patch that build makes of it and prints the result.
func patchForward(cmd *cobra.Command, id string, build func(model.Entrance) (model.EntrancePatch, error)) error {
	ctx, cancel := commandContext(cmd)
	defer cancel()
	_, es, err := forwardsClient(ctx)
	if err != nil {
		return err
	}
	e, err := findForward(ctx, es, id)
	if err != nil {
		return err
	}
	patch, err := build(*e)
	if err != nil {
		return err
	}
	got, err := es.Update(ctx, *e, patch)
	if err != nil {
		if free, ok := apiclient.IsPortInUse(err); ok && free != 0 {
			return fmt.Errorf("%w. Try `knoll den forwards edit %s --local-port %d`, then start it", err, e.ID, free)
		}
		return err
	}
	if cli.json {
		return printJSON(cmd.OutOrStdout(), got)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s -> %s:%d: %s%s\n", entranceAddr(*got), dash(got.DenName), got.RemotePort, got.State, suffix(got.Message))
	if got.Access != nil && got.Access.Link != "" {
		fmt.Fprintf(cmd.OutOrStdout(), "Secret link (shown one time): %s\n", got.Access.Link)
	}
	return nil
}

func forwardsRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm <id>",
		Aliases: []string{"remove"},
		Short:   "Stop a forward and remove it",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			_, es, err := forwardsClient(ctx)
			if err != nil {
				return err
			}
			e, err := findForward(ctx, es, args[0])
			if err != nil {
				return err
			}
			if err := es.Remove(ctx, *e); err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]any{"removed": e.ID})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Removed %s -> %s:%d\n", entranceAddr(*e), dash(e.DenName), e.RemotePort)
			return nil
		},
	}
}

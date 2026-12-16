package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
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

// forwardWatch is how often `den forward` reads its forwards from the hub.
var forwardWatch = time.Second

// hubForwarder makes the forwards of `den forward` in the local hub and
// shows them until Ctrl-C.
type hubForwarder struct {
	c    *apiclient.Client
	node string
	den  *model.Den
	out  io.Writer
}

func forwardAddr(f model.Forward) string {
	return net.JoinHostPort(f.Bind, strconv.Itoa(f.LocalPort))
}

func (h *hubForwarder) run(ctx context.Context, specs []forwardSpec, bind string, persist bool) error {
	mode, pid := model.ForwardEphemeral, os.Getpid()
	if persist {
		mode, pid = model.ForwardPersistent, 0
	}
	var made []model.Forward
	for _, s := range specs {
		local := s.local
		if s.auto {
			local = 0
		}
		f, err := h.c.CreateForward(ctx, model.ForwardRequest{
			Node: h.node, Den: h.den.ID, RemotePort: s.remote, Protocol: s.proto, LocalPort: local, Bind: bind,
			Mode: mode, CreatedBy: model.ForwardByCLI, OwnerPID: pid,
		})
		if err != nil {
			if !persist {
				h.stop(made)
			}
			if free, ok := apiclient.IsPortInUse(err); ok && free != 0 {
				return fmt.Errorf("%w. Try `knoll den forward %s %d:%d%s%s`", err, h.den.Name, s.remote, free, protoSuffix(s.proto), nodeFlag())
			}
			return err
		}
		made = append(made, *f)
		fmt.Fprintf(h.out, "Forwarding %s -> %s:%d%s (%s, id %s)\n", forwardAddr(*f), h.den.Name, f.RemotePort, protoSuffix(f.Protocol), f.Mode, f.ID)
		if f.State != model.ForwardListening && f.Message != "" {
			fmt.Fprintf(h.out, "  %s: %s\n", f.State, f.Message)
		}
	}
	if persist {
		fmt.Fprintln(h.out, "The local hub keeps it. Stop it with `knoll den forwards stop <id>`.")
		return nil
	}
	fmt.Fprintln(h.out, "The Knoll UI shows it. Ctrl-C stops it.")
	return h.watch(ctx, made)
}

// watch prints changes of the forwards until Ctrl-C or until none is left.
func (h *hubForwarder) watch(ctx context.Context, made []model.Forward) error {
	last := map[string]model.Forward{}
	for _, f := range made {
		last[f.ID] = f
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
		for id, prev := range last {
			f, err := h.c.Forward(ctx, id)
			switch {
			case ctx.Err() != nil:
				continue
			case apiclient.IsNotFound(err):
				fmt.Fprintf(h.out, "%s:%d: the forward %s is gone (stopped in the UI, or the hub stopped)\n", h.den.Name, prev.RemotePort, id)
				delete(last, id)
				continue
			case err != nil:
				// The hub can restart: try again on the next tick.
				continue
			}
			label := fmt.Sprintf("%s -> %s:%d%s", forwardAddr(*f), h.den.Name, f.RemotePort, protoSuffix(f.Protocol))
			switch {
			case f.Mode == model.ForwardPersistent:
				fmt.Fprintf(h.out, "%s: now persistent, the local hub keeps it\n", label)
				delete(last, id)
				continue
			case f.State == model.ForwardDisabled || f.State == model.ForwardError || f.State == model.ForwardStopped:
				fmt.Fprintf(h.out, "%s: %s: stopped\n", label, dash(f.Message))
				_ = h.c.DeleteForward(ctx, id)
				delete(last, id)
				continue
			case f.State != prev.State:
				fmt.Fprintf(h.out, "%s: %s%s\n", label, f.State, suffix(f.Message))
			case f.Protocol == model.PortProtocolUDP && (f.Flows != prev.Flows || f.BytesIn+f.BytesOut != prev.BytesIn+prev.BytesOut && f.Flows > 0):
				fmt.Fprintf(h.out, "%s: %s, %s in, %s out\n", label, plural(f.Flows, "flow"), bytesLabel(f.BytesIn), bytesLabel(f.BytesOut))
			case f.Connections != prev.Connections || (f.BytesIn+f.BytesOut != prev.BytesIn+prev.BytesOut && f.Connections > 0):
				fmt.Fprintf(h.out, "%s: %s, %s in, %s out\n", label, plural(f.Connections, "connection"), bytesLabel(f.BytesIn), bytesLabel(f.BytesOut))
			default:
				continue
			}
			last[id] = *f
		}
		if len(last) == 0 {
			return errors.New("no forwarded port is left")
		}
	}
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
func (h *hubForwarder) stop(made []model.Forward) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, m := range made {
		f, err := h.c.Forward(ctx, m.ID)
		if err != nil || f.Mode != model.ForwardEphemeral || f.OwnerPID != os.Getpid() {
			continue
		}
		if err := h.c.DeleteForward(ctx, f.ID); err == nil {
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

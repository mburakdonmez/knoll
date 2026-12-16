package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/model"
)

func connectCmd() *cobra.Command {
	var localPort int
	var bind string
	cmd := &cobra.Command{
		Use:   "connect <team>/<name>",
		Short: "Open a connect entrance of the relay on a local port",
		Long: "Listen on this machine and send each TCP connection or UDP flow through the relay to the den port\n" +
			"of a connect entrance. You must be signed in to the relay (knoll login) and be a team member whom the\n" +
			"entrance admits. No hub is needed. Ctrl-C ends it. See ports.md.",
		Example: `  knoll connect acme/db                       # 127.0.0.1:<the den port>
  knoll connect acme/db --local-port 15432
  knoll connect acme/dns --bind 0.0.0.0 --profile work`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			team, name, ok := strings.Cut(args[0], "/")
			if !ok || team == "" || name == "" || strings.Contains(name, "/") {
				return fmt.Errorf("%q: want <team>/<name>", args[0])
			}
			if localPort < 0 || localPort > 65535 {
				return fmt.Errorf("--local-port %d: want 0 to 65535", localPort)
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, _, err := relayClient(ctx)
			if err != nil {
				return err
			}
			e, err := c.ConnectEntrance(ctx, team, name)
			if err != nil {
				return err
			}
			port := localPort
			if port == 0 {
				port = e.RemotePort
			}
			den := e.DenName
			if den == "" {
				den = e.Den
			}
			return runConnect(ctx, cmd.OutOrStdout(), c, team, name, e.Protocol, bind, port, localPort == 0,
				fmt.Sprintf("%s:%d/%s", den, e.RemotePort, e.Protocol))
		},
	}
	fl := cmd.Flags()
	fl.IntVar(&localPort, "local-port", 0, "local port (default the den port, else a free port)")
	fl.StringVar(&bind, "bind", model.DefaultForwardBind, "local address to listen on")
	addAccountFlags(cmd)
	return cmd
}

// runConnect listens on bind:port until ctx ends. anyPort takes a free port
// when port is in use.
func runConnect(ctx context.Context, out io.Writer, c *apiclient.Client, team, name, proto, bind string, port int, anyPort bool, target string) error {
	listen := func(p int) (net.Listener, net.PacketConn, error) {
		addr := net.JoinHostPort(bind, strconv.Itoa(p))
		if proto == model.PortProtocolUDP {
			pc, err := net.ListenPacket("udp", addr)
			return nil, pc, err
		}
		ln, err := net.Listen("tcp", addr)
		return ln, nil, err
	}
	ln, pc, err := listen(port)
	if err != nil && anyPort {
		ln, pc, err = listen(0)
	}
	if err != nil {
		return fmt.Errorf("listen on %s:%d: %w", bind, port, err)
	}
	var addr net.Addr
	if ln != nil {
		addr = ln.Addr()
	} else {
		addr = pc.LocalAddr()
	}
	fmt.Fprintf(out, "Listening on %s → %s/%s (%s)\nCtrl-C ends it.\n", addr, team, name, target)
	if pc != nil {
		r := &forward.UDPRelay{PC: pc, Dial: func(ctx context.Context) (forward.DatagramConn, error) {
			return c.DialConnectUDP(ctx, team, name)
		}}
		r.Serve(ctx)
		return nil
	}
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	for {
		local, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go func() {
			remote, err := c.DialConnect(ctx, team, name)
			if err != nil {
				fmt.Fprintf(out, "connection from %s: %v\n", local.RemoteAddr(), err)
				local.Close()
				return
			}
			var in, outN atomic.Int64
			forward.Pipe(local, remote, &outN, &in)
		}()
	}
}

package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	knollmcp "github.com/mburakdonmez/knoll/internal/mcp"
)

func mcpCommand() *cobra.Command {
	var httpAddr, httpToken string
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve Knoll tools to AI agents over the Model Context Protocol",
		Long: "Serve Knoll tools to AI agents over MCP: list teams, nodes and dens, create and remove dens, run commands, read and write files, " +
			"take screenshots and drive the desktop. Uses stdio by default; --http serves streamable HTTP at /mcp instead.\n\n" +
			"Tools go to the same target as the CLI: --url/--token, else a running local `knoll serve`, else the relay of --profile (or the current profile), in --team.",
		Example: `  knoll mcp
  knoll mcp --profile work --team ops
  knoll mcp --http 127.0.0.1:17010
  knoll mcp --url https://relay.example.com --token wt_...`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			if _, err := newTarget(ctx); err != nil {
				fmt.Fprintf(os.Stderr, "knoll mcp: %v (tools fail until this is fixed)\n", err)
			}
			srv := knollmcp.New(newTarget)
			if httpAddr == "" {
				err := srv.Run(ctx, &sdk.StdioTransport{})
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
			if httpToken == "" {
				httpToken = os.Getenv("KNOLL_MCP_TOKEN")
			}
			return serveMCPHTTP(ctx, srv, httpAddr, httpToken)
		},
	}
	addClientFlags(cmd, false)
	cmd.Flags().StringVar(&httpAddr, "http", "", "serve streamable HTTP on this address (for example 127.0.0.1:17010) instead of stdio")
	cmd.Flags().StringVar(&httpToken, "http-token", "", "require Authorization: Bearer <token> on --http (env KNOLL_MCP_TOKEN)")
	return cmd
}

func serveMCPHTTP(ctx context.Context, srv *sdk.Server, addr, token string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if host, _, err := net.SplitHostPort(ln.Addr().String()); err == nil && token == "" {
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			fmt.Fprintf(os.Stderr, "warning: %s is reachable from other machines and has no --http-token: anyone who reaches it controls your dens\n", ln.Addr())
		}
	}
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv }, &sdk.StreamableHTTPOptions{SessionTimeout: 30 * time.Minute})
	mux := http.NewServeMux()
	mux.Handle("/mcp", http.NewCrossOriginProtection().Handler(requireToken(token, handler)))
	hs := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	fmt.Fprintf(os.Stderr, "Knoll MCP endpoint: http://%s/mcp\n", ln.Addr())

	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := hs.Shutdown(sctx); err != nil {
		return err
	}
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func requireToken(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "missing or wrong bearer token", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

package main

import (
	"errors"
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/model"
)

func tokenCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "token",
		Aliases: []string{"tokens"},
		Short:   "Long-lived API tokens (wt_...) for CI and agents",
	}
	addAccountFlags(cmd)
	ls := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List your API tokens",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, _, err := relayClient(ctx)
			if err != nil {
				return err
			}
			tokens, err := c.APITokens(ctx)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), tokens)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tPREFIX\tTEAM\tCREATED\tLAST USED\tEXPIRES")
			for _, t := range tokens {
				used, exp := "-", "never"
				if t.LastUsedAt != nil {
					used = age(*t.LastUsedAt)
				}
				if t.ExpiresAt != nil {
					exp = t.ExpiresAt.Local().Format(time.DateOnly)
				}
				fmt.Fprintf(tw, "%s\t%s\t%s…\t%s\t%s\t%s\t%s\n", t.ID, t.Name, t.Prefix, dash(t.TeamID), age(t.CreatedAt), used, exp)
			}
			return tw.Flush()
		},
	}
	var req model.APITokenRequest
	var anyTeam bool
	create := &cobra.Command{
		Use:   "create <name>",
		Short: "Create an API token; it is shown once",
		Long: `Create an API token. By default the token works only in the selected team (--team, else the
team of the profile). --any-team makes a token that works in all your teams.`,
		Example: `  knoll token create ci --expires-days 90
  knoll login --relay https://relay.example.com --api-token wt_...`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, _, err := relayClient(ctx)
			if err != nil {
				return err
			}
			req.Name = args[0]
			if !anyTeam {
				me, err := c.Me(ctx)
				if err != nil {
					return err
				}
				if me.Team == nil {
					return errors.New("you are in no team: pass --any-team")
				}
				req.TeamID = me.Team.ID
			}
			t, err := c.CreateAPIToken(ctx, req)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), t)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "%s\n\nThis is the only time the token is shown. Use it as a bearer token, or sign in with:\n  knoll login --relay %s --api-token <token>\n", t.Token, c.BaseURL())
			return nil
		},
	}
	create.Flags().IntVar(&req.ExpiresInDays, "expires-days", 0, "days until the token expires (default: never)")
	create.Flags().BoolVar(&anyTeam, "any-team", false, "let the token work in all your teams")
	rm := &cobra.Command{
		Use:     "rm <token id>...",
		Aliases: []string{"revoke"},
		Short:   "Revoke API tokens",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, _, err := relayClient(ctx)
			if err != nil {
				return err
			}
			var errs []error
			for _, id := range args {
				if err := c.DeleteAPIToken(ctx, id); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", id, err))
				} else if !cli.json {
					fmt.Fprintf(cmd.OutOrStdout(), "Revoked token %s.\n", id)
				}
			}
			return errors.Join(errs...)
		},
	}
	cmd.AddCommand(ls, create, rm)
	return cmd
}

func sessionCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "session",
		Aliases: []string{"sessions"},
		Short:   "Your signed-in sessions on the relay",
	}
	addAccountFlags(cmd)
	ls := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List your sessions (* is this one)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, _, err := relayClient(ctx)
			if err != nil {
				return err
			}
			sessions, err := c.Sessions(ctx)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), sessions)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "\tID\tCLIENT\tCREATED\tLAST USED\tEXPIRES")
			for _, s := range sessions {
				cur := ""
				if s.Current {
					cur = "*"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", cur, s.ID, dash(s.Client), age(s.CreatedAt), age(s.LastUsedAt), s.ExpiresAt.Local().Format(time.DateOnly))
			}
			return tw.Flush()
		},
	}
	rm := &cobra.Command{
		Use:     "rm <session id>...",
		Aliases: []string{"revoke"},
		Short:   "End sessions (sign out other devices)",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, _, err := relayClient(ctx)
			if err != nil {
				return err
			}
			var errs []error
			for _, id := range args {
				if err := c.DeleteSession(ctx, id); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", id, err))
				} else if !cli.json {
					fmt.Fprintf(cmd.OutOrStdout(), "Ended session %s.\n", id)
				}
			}
			return errors.Join(errs...)
		},
	}
	cmd.AddCommand(ls, rm)
	return cmd
}

func pairCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pair",
		Short: "Print a one-time pairing code (15 minutes) that links another node to the selected team",
		Long: `Print a pairing code for the selected team (--team, else the team of the profile).
On the other node, run the printed "knoll link add" command. That node needs no account.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			p, err := c.CreatePairing(ctx, team)
			if err != nil {
				return err
			}
			command := fmt.Sprintf("knoll link add --relay %s --code %s", c.BaseURL(), p.Code)
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]any{"code": p.Code, "team_id": p.TeamID, "expires_at": p.ExpiresAt, "command": command})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Pairing code: %s (valid until %s)\nOn the other node, run:\n  %s\n", p.Code, p.ExpiresAt.Local().Format(time.Kitchen), command)
			return nil
		},
	}
	addAccountFlags(cmd)
	return cmd
}

func billingCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "billing",
		Short: "Plan, usage and seats of the selected team",
	}
	addAccountFlags(cmd)
	show := &cobra.Command{
		Use:   "show",
		Short: "Show the plan, limits, usage and billing state",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			b, err := c.Billing(ctx, team)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), b)
			}
			w := cmd.OutOrStdout()
			p := b.Plan
			if !p.On() {
				fmt.Fprintln(w, "Billing is off on this relay.")
				fmt.Fprintf(w, "Members:  %d\nNodes:    %d\nDens:  %d\n", b.Usage.Members, b.Usage.Nodes, b.Usage.Dens)
				return nil
			}
			fmt.Fprintf(w, "Plan:     %s\n", p.Name)
			if p.PaidSeats > 0 {
				fmt.Fprintf(w, "Seats:    %d paid, %d effective\n", p.PaidSeats, p.EffectiveSeats)
			}
			fmt.Fprintf(w, "Members:  %s\nNodes:    %s\nDens:  %s\n",
				used(b.Usage.Members, p.MaxMembers, p), used(b.Usage.Nodes, p.MaxNodes, p), used(b.Usage.Dens, p.MaxDens, p))
			if b.Plan.BillingStatus != "" && b.Plan.BillingStatus != "none" {
				fmt.Fprintf(w, "Billing:  %s\n", b.Plan.BillingStatus)
			}
			switch {
			case !b.Enabled:
				fmt.Fprintln(w, "This relay has no paid plans.")
			case b.CanManage:
				fmt.Fprintf(w, "Price:    %.2f USD per seat per %s. Buy seats with `knoll billing checkout --seats N`.\n", b.SeatPriceUSD, dash(b.Interval))
			default:
				fmt.Fprintln(w, "Only the team owner can change the plan.")
			}
			return nil
		},
	}
	var seats int
	var open bool
	checkout := &cobra.Command{
		Use:   "checkout --seats N",
		Short: "Buy seats (owner): prints the Stripe Checkout link, or changes the seats of the subscription",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if seats < 1 {
				return errors.New("--seats must be 1 or more")
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			u, err := c.Checkout(ctx, team, seats)
			if err != nil {
				return err
			}
			return printURL(cmd, u.URL, open, "Open this link to pay:")
		},
	}
	checkout.Flags().IntVar(&seats, "seats", 0, "number of paid seats")
	checkout.Flags().BoolVar(&open, "open", false, "open the link in the default browser")
	portal := &cobra.Command{
		Use:   "portal",
		Short: "Print the link to the billing portal (owner): invoices, payment method, cancel",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			u, err := c.BillingPortal(ctx, team)
			if err != nil {
				return err
			}
			return printURL(cmd, u.URL, open, "Open this link to manage billing:")
		},
	}
	portal.Flags().BoolVar(&open, "open", false, "open the link in the default browser")
	cmd.AddCommand(show, checkout, portal)
	return cmd
}

func printURL(cmd *cobra.Command, u string, open bool, label string) error {
	if cli.json {
		return printJSON(cmd.OutOrStdout(), model.URLResponse{URL: u})
	}
	if u == "" {
		fmt.Fprintln(cmd.OutOrStdout(), "Done: the subscription now has the new number of seats.")
		return nil
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s\n  %s\n", label, u)
	if open {
		return openBrowser(u)
	}
	return nil
}

package main

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// mb is the MB of the bandwidth flags, as in the UI: 1,000,000 bytes.
const mb = 1_000_000

// limitFlags are the entrance limit flags of `admin entrances set` and `admin teams limits`.
type limitFlags struct {
	bandwidth             float64
	connections, requests int
}

func (l *limitFlags) add(fl *pflag.FlagSet) {
	fl.Float64Var(&l.bandwidth, "bandwidth", 0, "bytes per second of the public and link entrances of a team, in MB/s (1 MB = 1,000,000 bytes); 0: no limit")
	fl.IntVar(&l.connections, "connections", 0, "open connections, UDP flows and HTTP requests in flight of a team; 0: no limit")
	fl.IntVar(&l.requests, "requests-per-min", 0, "HTTP requests of a team per minute; 0: no limit")
}

// apply sets the changed limit flags on base.
func (l *limitFlags) apply(base model.EntranceLimits, changed func(string) bool) (model.EntranceLimits, error) {
	if l.bandwidth < 0 || l.connections < 0 || l.requests < 0 {
		return base, errors.New("a limit must be 0 or more (0: no limit)")
	}
	if changed("bandwidth") {
		base.BandwidthBps = int64(math.Round(l.bandwidth * mb))
	}
	if changed("connections") {
		base.Connections = l.connections
	}
	if changed("requests-per-min") {
		base.RequestsPerMin = l.requests
	}
	return base, nil
}

func limitChanged(changed func(string) bool) bool {
	return changed("bandwidth") || changed("connections") || changed("requests-per-min")
}

// describeLimits is "10 MB/s, 50 connections, 600 requests/min", or "no limits".
func describeLimits(l model.EntranceLimits) string {
	var parts []string
	if l.BandwidthBps > 0 {
		parts = append(parts, strconv.FormatFloat(float64(l.BandwidthBps)/mb, 'f', -1, 64)+" MB/s")
	}
	if l.Connections > 0 {
		parts = append(parts, plural(l.Connections, "connection"))
	}
	if l.RequestsPerMin > 0 {
		parts = append(parts, strconv.Itoa(l.RequestsPerMin)+" requests/min")
	}
	if len(parts) == 0 {
		return "no limits"
	}
	return strings.Join(parts, ", ")
}

func adminEntrancesCmd() *cobra.Command {
	show := adminRun("get", "Show the entrance settings of the relay", cobra.NoArgs, func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
		s, err := c.AdminEntrances(cmd.Context())
		if err != nil {
			return err
		}
		return printEntranceSettings(cmd, s)
	})
	var (
		modes, routesURL, relayPorts string
		lf                           limitFlags
	)
	set := adminRun("set", "Change the entrance modes, the routes URL, the relay port range or the default limits", cobra.NoArgs,
		func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
			changed := cmd.Flags().Changed
			var req model.EntranceSettingsRequest
			if changed("modes") {
				list := nonEmpty(strings.Split(modes, ","))
				for i, m := range list {
					list[i] = strings.TrimSpace(m)
					if !slices.Contains(model.EntranceModes, list[i]) {
						return fmt.Errorf("mode %q: want %s", m, strings.Join(model.EntranceModes, ", "))
					}
				}
				req.Modes = &list
			}
			if changed("routes-url") {
				req.RoutesURL = &routesURL
			}
			if changed("relay-ports") {
				req.RelayPorts = &relayPorts
			}
			if limitChanged(changed) {
				cur, err := c.AdminEntrances(cmd.Context())
				if err != nil {
					return err
				}
				l, err := lf.apply(cur.Limits, changed)
				if err != nil {
					return err
				}
				req.Limits = &l
			}
			if req == (model.EntranceSettingsRequest{}) {
				return errors.New("nothing to change: give --modes, --routes-url, --relay-ports, --bandwidth, --connections or --requests-per-min")
			}
			s, err := c.SetAdminEntrances(cmd.Context(), req)
			if err != nil {
				return err
			}
			return printEntranceSettings(cmd, s)
		})
	set.Long = "Change the entrance settings of the relay, as the Entrances card of the relay settings does. A flag that is\n" +
		"not given keeps its value. The modes public and port let anyone on the internet reach a den port.\n" +
		"--routes-url \"\" and --relay-ports \"\" go back to the --routes-url and --relay-ports flags of the relay."
	set.Example = `  knoll admin entrances set --modes team,link,connect,port --relay-ports 20000-20099
  knoll admin entrances set --routes-url 'https://*.apps.relay.example.org'
  knoll admin entrances set --routes-url https://relay.tail1234.ts.net:28100-28149
  knoll admin entrances set --bandwidth 10 --connections 50 --requests-per-min 600`
	fl := set.Flags()
	fl.StringVar(&modes, "modes", "", "the modes that are on, comma-separated: "+strings.Join(model.EntranceModes, ", ")+" (\"\": none)")
	fl.StringVar(&routesURL, "routes-url", "", "the routes URL: https://*.<domain> (a host for each route) or https://<host>:<from>-<to> (a port for each route) (\"\": the flag of the relay)")
	fl.StringVar(&relayPorts, "relay-ports", "", "the relay port range a-b (\"\": the flag of the relay)")
	lf.add(fl)
	return adminParent("entrances", "Show or change the entrance modes, the routes URL, the relay port range and the default limits", show, set)
}

func printEntranceSettings(cmd *cobra.Command, s *model.EntranceSettings) error {
	if cli.json {
		return printJSON(cmd.OutOrStdout(), s)
	}
	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "Modes:        %s\n", dash(strings.Join(s.Modes, ", ")))
	fmt.Fprintf(w, "Routes URL:   %s (flag: %s)\n", cmp.Or(s.RoutesURL, "none: no routes"), dash(s.RoutesURLFlag))
	if s.RoutesMode == "shared" {
		fmt.Fprintln(w, "              one shared address: routes run only while the relay has one team. Use a host or a port for each route.")
	}
	fmt.Fprintf(w, "Relay ports:  %s (flag: %s)\n", cmp.Or(s.RelayPorts, "none: no relay ports"), dash(s.RelayPortsFlag))
	fmt.Fprintf(w, "Team limits:  %s (default of each team)\n", describeLimits(s.Limits))
	return nil
}

func adminTeamLimitsCmd() *cobra.Command {
	var (
		lf  limitFlags
		def bool
	)
	cmd := adminRun("limits <team>", "Show or set the entrance limits of a team (id or slug)", cobra.ExactArgs(1),
		func(cmd *cobra.Command, c *apiclient.Client, args []string) error {
			ctx, changed := cmd.Context(), cmd.Flags().Changed
			teams, err := c.AdminTeams(ctx)
			if err != nil {
				return err
			}
			i := slices.IndexFunc(teams, func(t model.AdminTeam) bool { return t.ID == args[0] || t.Slug == args[0] })
			if i < 0 {
				return fmt.Errorf("no team %s: list them with `knoll admin teams`", args[0])
			}
			t := &teams[i]
			switch {
			case def && limitChanged(changed):
				return errors.New("give --default or limits, not both")
			case def:
				if t, err = c.AdminSetTeamLimits(ctx, t.ID, nil); err != nil {
					return err
				}
			case limitChanged(changed):
				l, err := lf.apply(*cmp.Or(t.EntranceLimits, &model.EntranceLimits{}), changed)
				if err != nil {
					return err
				}
				if t, err = c.AdminSetTeamLimits(ctx, t.ID, &l); err != nil {
					return err
				}
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), t)
			}
			if t.EntranceLimits != nil {
				fmt.Fprintf(cmd.OutOrStdout(), "Team %s: own limits: %s\n", t.Slug, describeLimits(*t.EntranceLimits))
				return nil
			}
			s, err := c.AdminEntrances(ctx)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Team %s: the relay defaults apply: %s\n", t.Slug, describeLimits(s.Limits))
			return nil
		})
	cmd.Long = "Show the entrance limits of a team: the limits of its public and link entrances, together. With limit\n" +
		"flags, set an override of the relay defaults (a flag that is not given keeps its value). --default removes\n" +
		"the override: the defaults of `knoll admin entrances` apply."
	cmd.Example = `  knoll admin teams limits acme
  knoll admin teams limits acme --bandwidth 5 --requests-per-min 300
  knoll admin teams limits acme --default`
	lf.add(cmd.Flags())
	cmd.Flags().BoolVar(&def, "default", false, "remove the override of the team: the relay defaults apply")
	return cmd
}

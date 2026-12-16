package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

func notFound(format string, a ...any) error {
	return &apiclient.Error{Status: 404, Code: model.ErrNotFound, Message: fmt.Sprintf(format, a...)}
}

// findTeam matches a team by id, slug or name.
func findTeam(ctx context.Context, c *apiclient.Client, ref string) (*model.Team, error) {
	teams, err := c.Teams(ctx)
	if err != nil {
		return nil, err
	}
	for _, match := range []func(model.Team) bool{
		func(t model.Team) bool { return t.ID == ref || t.Slug == ref },
		func(t model.Team) bool { return strings.EqualFold(t.Name, ref) },
	} {
		for i := range teams {
			if match(teams[i]) {
				return &teams[i], nil
			}
		}
	}
	return nil, notFound("team %q not found among your teams", ref)
}

// findMember matches a member by user id or email.
func findMember(members []model.Member, ref string) (*model.Member, error) {
	for i := range members {
		if members[i].User.ID == ref || strings.EqualFold(members[i].User.Email, ref) {
			return &members[i], nil
		}
	}
	return nil, notFound("%q is not a member of this team", ref)
}

func findGroup(groups []model.Group, ref string) (*model.Group, error) {
	for i := range groups {
		if groups[i].ID == ref {
			return &groups[i], nil
		}
	}
	for i := range groups {
		if strings.EqualFold(groups[i].Name, ref) {
			return &groups[i], nil
		}
	}
	return nil, notFound("group %q not found", ref)
}

func teamCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "team",
		Aliases: []string{"teams"},
		Short:   "List, create, select, rename and delete teams on a relay",
	}
	addAccountFlags(cmd)
	cmd.AddCommand(teamLsCmd(), teamCreateCmd(), teamUseCmd(), teamShowCmd(), teamRenameCmd(), teamRmCmd(), teamDefaultsCmd())
	return cmd
}

func teamLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List your teams (* marks the selected team)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, _, err := relayClient(ctx)
			if err != nil {
				return err
			}
			me, err := c.Me(ctx)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), emptyIfNil(me.Teams))
			}
			plans := len(me.Teams) > 0 && me.Teams[0].Plan.On()
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			if plans {
				fmt.Fprintln(tw, "\tID\tSLUG\tNAME\tROLE\tPLAN\tMEMBERS\tNODES\tDENS")
			} else {
				fmt.Fprintln(tw, "\tID\tSLUG\tNAME\tROLE\tMEMBERS\tNODES\tDENS")
			}
			for _, t := range me.Teams {
				cur := ""
				if me.Team != nil && me.Team.ID == t.ID {
					cur = "*"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t", cur, t.ID, t.Slug, t.Name, t.Role)
				if plans {
					fmt.Fprintf(tw, "%s\t", t.Plan.Name)
				}
				p := t.Plan
				fmt.Fprintf(tw, "%s\t%s\t%s\n", used(t.Usage.Members, p.MaxMembers, p), used(t.Usage.Nodes, p.MaxNodes, p), used(t.Usage.Dens, p.MaxDens, p))
			}
			return tw.Flush()
		},
	}
}

func teamCreateCmd() *cobra.Command {
	var slug string
	var use bool
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a team; you become its owner",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, t, err := relayClient(ctx)
			if err != nil {
				return err
			}
			team, err := c.CreateTeam(ctx, model.CreateTeamRequest{Name: args[0], Slug: slug})
			if err != nil {
				return err
			}
			if use {
				if err := setProfileTeam(t, team.ID); err != nil {
					return err
				}
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), team)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created team %s (%s, id %s).\n", team.Name, team.Slug, team.ID)
			if use {
				fmt.Fprintln(cmd.OutOrStdout(), "It is now the team of this profile.")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&slug, "slug", "", "short name used in URLs (default: from the name)")
	cmd.Flags().BoolVar(&use, "use", false, "make it the team of the profile")
	return cmd
}

// setProfileTeam saves the default team of the selected profile.
func setProfileTeam(t *apiclient.Target, teamID string) error {
	if t.Profile == nil || t.Store == nil {
		return errors.New("selecting a team needs a profile: with --url, pass --team on each command")
	}
	p, err := t.Store.Get(t.Profile.Name)
	if err != nil {
		return err
	}
	p.Team = teamID
	return t.Store.Put(p)
}

func teamUseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "use <team>",
		Short: "Make a team (id, slug or name) the default team of the profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, t, err := relayClient(ctx)
			if err != nil {
				return err
			}
			team, err := findTeam(ctx, c, args[0])
			if err != nil {
				return err
			}
			if err := setProfileTeam(t, team.ID); err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), team)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Profile %s now uses team %s (%s).\n", t.Profile.Name, team.Name, team.Slug)
			return nil
		},
	}
}

func teamShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show [team]",
		Short: "Show a team: role, plan, usage and member defaults (default: the selected team)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, ref, err := teamClient(ctx)
			if err != nil {
				return err
			}
			if len(args) == 1 {
				ref = args[0]
			}
			t, err := c.GetTeam(ctx, ref)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), t)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Team:     %s (%s, id %s)\nRole:     %s\n", t.Name, t.Slug, t.ID, t.Role)
			p := t.Plan
			if p.On() {
				fmt.Fprintf(w, "Plan:     %s", p.Name)
				if p.PaidSeats > 0 {
					fmt.Fprintf(w, ", %d paid seats (%d effective), billing %s", p.PaidSeats, p.EffectiveSeats, p.BillingStatus)
				}
				fmt.Fprintln(w)
			}
			fmt.Fprintf(w, "Members:  %s\nNodes:    %s\nDens:  %s\n",
				used(t.Usage.Members, p.MaxMembers, p), used(t.Usage.Nodes, p.MaxNodes, p), used(t.Usage.Dens, p.MaxDens, p))
			fmt.Fprintf(w, "Defaults: members may %s on nodes, %s on the dens of others and %s on secrets\n",
				dash(strings.Join(t.Settings.MemberNodeActions, ", ")), dash(strings.Join(t.Settings.MemberDenActions, ", ")),
				dash(strings.Join(t.Settings.MemberSecretActions, ", ")))
			return nil
		},
	}
}

func teamRenameCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rename <team> <new name>",
		Short: "Rename a team (manager or owner)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, _, err := relayClient(ctx)
			if err != nil {
				return err
			}
			name := args[1]
			t, err := c.UpdateTeam(ctx, args[0], model.UpdateTeamRequest{Name: &name})
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), t)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Team %s is now named %s.\n", t.Slug, t.Name)
			return nil
		},
	}
}

func teamRmCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:     "rm <team>",
		Aliases: []string{"delete"},
		Short:   "Delete a team with its members, rules and node links (owner only)",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, _, err := relayClient(ctx)
			if err != nil {
				return err
			}
			if err := confirm(cmd, yes, fmt.Sprintf("Delete team %s and everything in it?", args[0])); err != nil {
				return err
			}
			if err := c.DeleteTeam(ctx, args[0]); err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]string{"deleted": args[0]})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted team %s.\n", args[0])
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return cmd
}

var nodeActions = []string{model.ActionView, model.ActionUse, model.ActionCreate, model.ActionDelete, model.ActionManage, model.ActionUpgrade}

func checkActions(list []string) error {
	for _, a := range list {
		if !slices.Contains(nodeActions, a) {
			return fmt.Errorf("action %q: use view, use, create, delete, manage or upgrade", a)
		}
	}
	return nil
}

var secretActions = []string{model.ActionList, model.ActionUse, model.ActionRead, model.ActionWrite, model.ActionDelete, model.ActionManage}

func checkSecretActions(list []string) error {
	for _, a := range list {
		if !slices.Contains(secretActions, a) {
			return fmt.Errorf("secret action %q: use list, use, read, write, delete or manage", a)
		}
	}
	return nil
}

func teamDefaultsCmd() *cobra.Command {
	var nodeActs, denActs, secretActs string
	cmd := &cobra.Command{
		Use:   "defaults",
		Short: "Set what members may do without a rule: on nodes, on the dens of others and on secrets",
		Example: `  knoll team defaults --node-actions view,create --den-actions view
  knoll team defaults --den-actions ""     # members see only their own dens
  knoll team defaults --secret-actions list   # members see secrets but may not use them`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, ref, err := teamClient(ctx)
			if err != nil {
				return err
			}
			t, err := c.GetTeam(ctx, ref)
			if err != nil {
				return err
			}
			s := t.Settings
			if cmd.Flags().Changed("node-actions") {
				s.MemberNodeActions = emptyIfNil(splitList(nodeActs))
			}
			if cmd.Flags().Changed("den-actions") {
				s.MemberDenActions = emptyIfNil(splitList(denActs))
			}
			if cmd.Flags().Changed("secret-actions") {
				s.MemberSecretActions = emptyIfNil(splitList(secretActs))
			}
			if err := checkActions(append(slices.Clone(s.MemberNodeActions), s.MemberDenActions...)); err != nil {
				return err
			}
			if err := checkSecretActions(s.MemberSecretActions); err != nil {
				return err
			}
			if cmd.Flags().Changed("node-actions") || cmd.Flags().Changed("den-actions") || cmd.Flags().Changed("secret-actions") {
				if t, err = c.UpdateTeam(ctx, t.ID, model.UpdateTeamRequest{Settings: &s}); err != nil {
					return err
				}
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), t.Settings)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Members may %s on nodes, %s on the dens of others and %s on secrets.\n",
				dash(strings.Join(t.Settings.MemberNodeActions, ", ")), dash(strings.Join(t.Settings.MemberDenActions, ", ")),
				dash(strings.Join(t.Settings.MemberSecretActions, ", ")))
			return nil
		},
	}
	cmd.Flags().StringVar(&nodeActs, "node-actions", "", "comma-separated actions on nodes (view, create, manage)")
	cmd.Flags().StringVar(&denActs, "den-actions", "", "comma-separated actions on the dens of others (view, use, delete, manage)")
	cmd.Flags().StringVar(&secretActs, "secret-actions", "", "comma-separated actions on secrets (list, use, read, write, delete, manage)")
	return cmd
}

func memberCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "member",
		Aliases: []string{"members"},
		Short:   "List members of the selected team, change roles, remove members",
	}
	addAccountFlags(cmd)
	ls := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the members",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			members, err := c.Members(ctx, team)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), members)
			}
			groups, _ := c.Groups(ctx, team) // viewers may not see groups
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tEMAIL\tNAME\tROLE\tGROUPS\tJOINED")
			for _, m := range members {
				var gn []string
				for _, id := range m.Groups {
					if g, err := findGroup(groups, id); err == nil {
						gn = append(gn, g.Name)
					} else {
						gn = append(gn, id)
					}
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", m.User.ID, dash(m.User.Email), dash(m.User.Name), m.Role, dash(strings.Join(gn, ",")), age(m.JoinedAt))
			}
			return tw.Flush()
		},
	}
	role := &cobra.Command{
		Use:   "role <member> <owner|manager|member|viewer>",
		Short: "Change the role of a member (email or user id)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := roleOK(args[1])
			if err != nil {
				return err
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			members, err := c.Members(ctx, team)
			if err != nil {
				return err
			}
			m, err := findMember(members, args[0])
			if err != nil {
				return err
			}
			if m, err = c.UpdateMember(ctx, team, m.User.ID, model.UpdateMemberRequest{Role: r}); err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), m)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is now %s.\n", dash(m.User.Email), m.Role)
			return nil
		},
	}
	var yes bool
	rm := &cobra.Command{
		Use:     "rm <member>",
		Aliases: []string{"remove"},
		Short:   "Remove a member from the team (your own email leaves the team)",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			members, err := c.Members(ctx, team)
			if err != nil {
				return err
			}
			m, err := findMember(members, args[0])
			if err != nil {
				return err
			}
			if err := confirm(cmd, yes, fmt.Sprintf("Remove %s from the team?", dash(m.User.Email))); err != nil {
				return err
			}
			if err := c.RemoveMember(ctx, team, m.User.ID); err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]string{"removed": m.User.ID})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Removed %s.\n", dash(m.User.Email))
			return nil
		},
	}
	rm.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	cmd.AddCommand(ls, role, rm)
	return cmd
}

func inviteCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "invite",
		Aliases: []string{"invites"},
		Short:   "Invite people to the selected team",
	}
	addAccountFlags(cmd)
	ls := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List pending invites",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			invites, err := c.Invites(ctx, team)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), invites)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tEMAIL\tROLE\tEXPIRES\tLINK")
			for _, i := range invites {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", i.ID, i.Email, i.Role, age(i.ExpiresAt), dash(i.Link))
			}
			return tw.Flush()
		},
	}
	var email, role string
	create := &cobra.Command{
		Use:   "create --email <email> [--role member]",
		Short: "Invite an email to the team; the link is emailed when the relay has mail, and printed",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			r, err := roleOK(role)
			if err != nil {
				return err
			}
			if email == "" {
				return errors.New("--email is required")
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			inv, err := c.CreateInvite(ctx, team, model.InviteRequest{Email: email, Role: r})
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), inv)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Invited %s as %s (valid until %s).\n", inv.Email, inv.Role, inv.ExpiresAt.Local().Format(time.DateOnly))
			if inv.Emailed {
				fmt.Fprintln(w, "The relay sent the invite by email.")
			}
			if inv.Link != "" {
				fmt.Fprintf(w, "Invite link: %s\n", inv.Link)
			}
			return nil
		},
	}
	create.Flags().StringVar(&email, "email", "", "email to invite")
	create.Flags().StringVar(&role, "role", string(model.RoleMember), "role: owner, manager, member or viewer")
	rm := &cobra.Command{
		Use:     "rm <invite id>",
		Aliases: []string{"revoke"},
		Short:   "Revoke an invite",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			if err := c.DeleteInvite(ctx, team, args[0]); err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]string{"revoked": args[0]})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Revoked invite %s.\n", args[0])
			return nil
		},
	}
	accept := &cobra.Command{
		Use:   "accept <invite link or token>",
		Short: "Join the team of an invite with the selected profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, _, err := relayClient(ctx)
			if err != nil {
				return err
			}
			tok := inviteToken(args[0])
			info, err := c.InviteInfo(ctx, tok)
			if err != nil {
				return err
			}
			t, err := c.AcceptInvite(ctx, tok)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), t)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "You joined team %s as %s. Select it with `knoll team use %s`.\n", info.TeamName, info.Role, t.Slug)
			return nil
		},
	}
	cmd.AddCommand(ls, create, rm, accept)
	return cmd
}

// inviteToken takes the token out of an invite link (?token= or the last path segment).
func inviteToken(s string) string {
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		if t := u.Query().Get("token"); t != "" {
			return t
		}
		return path.Base(u.Path)
	}
	return s
}

func groupCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "group",
		Aliases: []string{"groups"},
		Short:   "Groups of members, for permission rules (subject group:<name>)",
	}
	addAccountFlags(cmd)
	ls := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List groups",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			groups, err := c.Groups(ctx, team)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), groups)
			}
			members, _ := c.Members(ctx, team)
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tMEMBERS")
			for _, g := range groups {
				fmt.Fprintf(tw, "%s\t%s\t%s\n", g.ID, g.Name, dash(strings.Join(memberNames(members, g.Members), ", ")))
			}
			return tw.Flush()
		},
	}
	var initial []string
	create := &cobra.Command{
		Use:   "create <name> [--member email]...",
		Short: "Create a group",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			req := model.GroupRequest{Name: args[0]}
			if len(initial) > 0 {
				ids, err := memberIDs(ctx, c, team, initial)
				if err != nil {
					return err
				}
				req.Members = &ids
			}
			g, err := c.CreateGroup(ctx, team, req)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), g)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created group %s (%s) with %d members.\n", g.Name, g.ID, len(g.Members))
			return nil
		},
	}
	create.Flags().StringSliceVar(&initial, "member", nil, "member email or user id (repeatable)")
	rm := &cobra.Command{
		Use:     "rm <group>",
		Aliases: []string{"delete"},
		Short:   "Delete a group",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			groups, err := c.Groups(ctx, team)
			if err != nil {
				return err
			}
			g, err := findGroup(groups, args[0])
			if err != nil {
				return err
			}
			if err := c.DeleteGroup(ctx, team, g.ID); err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]string{"deleted": g.ID})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted group %s.\n", g.Name)
			return nil
		},
	}
	cmd.AddCommand(ls, create, rm, groupEditCmd("add", "Add members to a group"), groupEditCmd("remove", "Remove members from a group"))
	return cmd
}

func memberNames(members []model.Member, ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if m, err := findMember(members, id); err == nil && m.User.Email != "" {
			out = append(out, m.User.Email)
		} else {
			out = append(out, id)
		}
	}
	return out
}

func memberIDs(ctx context.Context, c *apiclient.Client, team string, refs []string) ([]string, error) {
	members, err := c.Members(ctx, team)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(refs))
	for _, r := range refs {
		m, err := findMember(members, r)
		if err != nil {
			return nil, err
		}
		ids = append(ids, m.User.ID)
	}
	return ids, nil
}

func groupEditCmd(verb, short string) *cobra.Command {
	return &cobra.Command{
		Use:   verb + " <group> <member>...",
		Short: short + " (members by email or user id)",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			groups, err := c.Groups(ctx, team)
			if err != nil {
				return err
			}
			g, err := findGroup(groups, args[0])
			if err != nil {
				return err
			}
			ids, err := memberIDs(ctx, c, team, args[1:])
			if err != nil {
				return err
			}
			next := slices.Clone(g.Members)
			for _, id := range ids {
				switch {
				case verb == "add" && !slices.Contains(next, id):
					next = append(next, id)
				case verb == "remove":
					next = slices.DeleteFunc(next, func(x string) bool { return x == id })
				}
			}
			next = emptyIfNil(next)
			if g, err = c.UpdateGroup(ctx, team, g.ID, model.GroupRequest{Members: &next}); err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), g)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Group %s has %d members.\n", g.Name, len(g.Members))
			return nil
		},
	}
}

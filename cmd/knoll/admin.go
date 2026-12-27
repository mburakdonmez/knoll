package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

type adminFunc func(cmd *cobra.Command, c *apiclient.Client, args []string) error

// adminRun makes an operator command that calls the relay of the current profile.
func adminRun(use, short string, args cobra.PositionalArgs, f adminFunc) *cobra.Command {
	return &cobra.Command{
		Use: use, Short: short, Args: args,
		RunE: func(cmd *cobra.Command, a []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			cmd.SetContext(ctx)
			c, _, err := relayClient(ctx)
			if err != nil {
				return err
			}
			return f(cmd, c, a)
		},
	}
}

// adminParent is a command group that runs list when it has no subcommand.
// list also stays reachable as "<group> ls".
func adminParent(use, short string, list *cobra.Command, subs ...*cobra.Command) *cobra.Command {
	parent := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: list.RunE}
	parent.AddCommand(append([]*cobra.Command{list}, subs...)...)
	return parent
}

func adminCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "admin",
		Short: "Relay operator commands: users, teams, nodes, signup mode, entrances, usage, secrets",
	}
	addAccountFlags(cmd)
	cmd.AddCommand(adminUsersCmd(), adminSetDisabled("disable", true), adminSetDisabled("enable", false),
		adminTeamsCmd(), adminNodesCmd(), adminSignupCmd(), adminEntrancesCmd(), adminUsageCmd(), adminSecretsCommand())
	return cmd
}

func adminUsersCmd() *cobra.Command {
	list := adminRun("ls", "List every user", cobra.NoArgs, func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
		users, err := c.AdminUsers(cmd.Context())
		if err != nil {
			return err
		}
		if cli.json {
			return printJSON(cmd.OutOrStdout(), users)
		}
		tw := newTable(cmd.OutOrStdout())
		tw.row("ID\tEMAIL\tNAME\tSTATE\tOPERATOR\tTEAMS\tLAST SEEN\tCREATED")
		for _, u := range users {
			state, op, seen := "active", "", "-"
			if u.Disabled {
				state = "disabled"
			}
			if u.Operator {
				op = "yes"
			}
			if u.LastSeenAt != nil {
				seen = age(*u.LastSeenAt)
			}
			tw.row("%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s", u.User.ID, u.User.Email, dash(u.User.Name), state, dash(op), u.Teams, seen, age(u.User.CreatedAt))
		}
		return tw.flush()
	})
	list.Aliases = []string{"list"}
	return adminParent("users", "List every user, or add, delete or reset one", list, adminUserCreateCmd(), adminUserDeleteCmd(), adminUserResetCmd())
}

func adminUserCreateCmd() *cobra.Command {
	var name, team, role string
	cmd := adminRun("create <email>", "Add a user without a password and print a one-time login link", cobra.ExactArgs(1),
		func(cmd *cobra.Command, c *apiclient.Client, args []string) error {
			req := model.AdminUserCreateRequest{Email: args[0], Name: name, Team: team}
			if role != "" {
				if team == "" {
					return fmt.Errorf("--role needs --team")
				}
				r, err := roleOK(role)
				if err != nil {
					return err
				}
				req.Role = r
			}
			l, err := c.AdminCreateUser(cmd.Context(), req)
			if err != nil {
				return err
			}
			return printLoginLink(cmd, l, "Added")
		})
	f := cmd.Flags()
	f.StringVar(&name, "name", "", "display name")
	f.StringVar(&team, "team", "", "join this team (id or slug); default: a new team of the user")
	f.StringVar(&role, "role", "", "role in --team: owner, manager, member (default) or viewer")
	return cmd
}

func printLoginLink(cmd *cobra.Command, l *model.AdminLoginLink, verb string) error {
	if cli.json {
		return printJSON(cmd.OutOrStdout(), l)
	}
	w := cmd.OutOrStdout()
	if l.User != nil {
		say(w, "%s %s (id %s).\n", verb, l.User.User.Email, l.User.User.ID)
	}
	say(w, "Login link (one use, valid until %s):\n%s\n", l.ExpiresAt.Local().Format("2006-01-02 15:04"), l.LoginLink)
	sayln(w, "Send the link to the user. The user sets a password after the sign-in.")
	return nil
}

func adminUserDeleteCmd() *cobra.Command {
	var yes bool
	cmd := adminRun("delete <user id or email>", "Delete a user, and the teams where the user is the only member", cobra.ExactArgs(1),
		func(cmd *cobra.Command, c *apiclient.Client, args []string) error {
			ctx := cmd.Context()
			d, err := c.AdminUser(ctx, args[0])
			if err != nil {
				return err
			}
			if d.Operator {
				return fmt.Errorf("the relay operator cannot be deleted")
			}
			var gone, blocked []string
			for _, t := range d.Teams {
				switch t.OnDelete {
				case model.OnDeleteDelete:
					gone = append(gone, t.Name)
				case model.OnDeleteBlocked:
					blocked = append(blocked, t.Name)
				}
			}
			if len(blocked) > 0 {
				return fmt.Errorf("%s is the last owner of %s: transfer the ownership first (knoll admin teams transfer <team> <user>)",
					d.User.Email, strings.Join(blocked, ", "))
			}
			q := fmt.Sprintf("Delete user %s?", d.User.Email)
			if len(gone) > 0 {
				q = fmt.Sprintf("Delete user %s and the teams %s? The nodes leave these teams, and their dens stay on the machines.",
					d.User.Email, strings.Join(gone, ", "))
			}
			if err := confirm(cmd, yes, q); err != nil {
				return err
			}
			if err := c.AdminDeleteUser(ctx, d.User.ID); err != nil {
				return err
			}
			say(cmd.OutOrStdout(), "Deleted %s.\n", d.User.Email)
			return nil
		})
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return cmd
}

func adminUserResetCmd() *cobra.Command {
	var yes bool
	cmd := adminRun("reset <user id or email>", "End the sessions of a user, clear the password and print a new login link", cobra.ExactArgs(1),
		func(cmd *cobra.Command, c *apiclient.Client, args []string) error {
			if err := confirm(cmd, yes, fmt.Sprintf("Reset %s? The sessions end and the password stops working.", args[0])); err != nil {
				return err
			}
			l, err := c.AdminResetUser(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return printLoginLink(cmd, l, "Reset")
		})
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return cmd
}

func adminSetDisabled(verb string, disabled bool) *cobra.Command {
	short := "Enable a disabled user"
	if disabled {
		short = "Disable a user: sessions end, tokens stop working"
	}
	return adminRun(verb+" <user id or email>", short, cobra.ExactArgs(1), func(cmd *cobra.Command, c *apiclient.Client, args []string) error {
		id, err := adminUserID(cmd.Context(), c, args[0])
		if err != nil {
			return err
		}
		u, err := c.AdminUpdateUser(cmd.Context(), id, model.AdminUserRequest{Disabled: &disabled})
		if err != nil {
			return err
		}
		if cli.json {
			return printJSON(cmd.OutOrStdout(), u)
		}
		say(cmd.OutOrStdout(), "%s: disabled=%v\n", u.User.Email, u.Disabled)
		return nil
	})
}

// adminUserID accepts a user id or an email, like the member commands do.
func adminUserID(ctx context.Context, c *apiclient.Client, arg string) (string, error) {
	if !strings.Contains(arg, "@") {
		return arg, nil
	}
	users, err := c.AdminUsers(ctx)
	if err != nil {
		return "", err
	}
	for _, u := range users {
		if strings.EqualFold(u.User.Email, arg) {
			return u.User.ID, nil
		}
	}
	return "", fmt.Errorf("no user with email %s", arg)
}

func adminTeamsCmd() *cobra.Command {
	list := adminRun("ls", "List every team", cobra.NoArgs, func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
		teams, err := c.AdminTeams(cmd.Context())
		if err != nil {
			return err
		}
		if cli.json {
			return printJSON(cmd.OutOrStdout(), teams)
		}
		plans := len(teams) > 0 && teams[0].Plan.On()
		tw := newTable(cmd.OutOrStdout())
		if plans {
			tw.row("ID\tSLUG\tNAME\tOWNERS\tPLAN\tSEATS\tMEMBERS\tNODES\tDENS\tLIMITS")
		} else {
			tw.row("ID\tSLUG\tNAME\tOWNERS\tMEMBERS\tNODES\tDENS\tLIMITS")
		}
		for _, t := range teams {
			owners := make([]string, 0, len(t.Owners))
			for _, o := range t.Owners {
				owners = append(owners, o.Email)
			}
			limits := "default"
			if t.EntranceLimits != nil {
				limits = describeLimits(*t.EntranceLimits)
			}
			cells := []string{t.ID, t.Slug, t.Name, dash(strings.Join(owners, ","))}
			if plans {
				cells = append(cells, t.Plan.Name, strconv.Itoa(t.Plan.PaidSeats))
			}
			tw.cells(append(cells, strconv.Itoa(t.Usage.Members), strconv.Itoa(t.Usage.Nodes), strconv.Itoa(t.Usage.Dens), limits)...)
		}
		return tw.flush()
	})
	rename := adminRun("rename <team> <name>", "Rename a team (id or slug)", cobra.ExactArgs(2), func(cmd *cobra.Command, c *apiclient.Client, args []string) error {
		t, err := c.AdminRenameTeam(cmd.Context(), args[0], args[1])
		if err != nil {
			return err
		}
		if cli.json {
			return printJSON(cmd.OutOrStdout(), t)
		}
		say(cmd.OutOrStdout(), "Renamed team %s to %s.\n", t.Slug, t.Name)
		return nil
	})
	var yesTransfer bool
	transfer := adminRun("transfer <team> <user id or email>", "Make a user the owner of a team; the other owners become managers", cobra.ExactArgs(2),
		func(cmd *cobra.Command, c *apiclient.Client, args []string) error {
			if err := confirm(cmd, yesTransfer, fmt.Sprintf("Make %s the owner of team %s? The current owners become managers.", args[1], args[0])); err != nil {
				return err
			}
			t, err := c.AdminTransferTeam(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), t)
			}
			owner := args[1]
			if len(t.Owners) > 0 {
				owner = t.Owners[0].Email
			}
			say(cmd.OutOrStdout(), "%s is now the owner of team %s.\n", owner, t.Name)
			return nil
		})
	transfer.Flags().BoolVarP(&yesTransfer, "yes", "y", false, "do not ask for confirmation")
	var yesDelete bool
	del := adminRun("delete <team>", "Delete a team: its nodes leave it, and their dens stay on the machines", cobra.ExactArgs(1),
		func(cmd *cobra.Command, c *apiclient.Client, args []string) error {
			if err := confirm(cmd, yesDelete, fmt.Sprintf(deleteTeamQuestion, args[0])); err != nil {
				return err
			}
			if err := c.AdminDeleteTeam(cmd.Context(), args[0]); err != nil {
				return err
			}
			say(cmd.OutOrStdout(), "Deleted team %s.\n", args[0])
			return nil
		})
	del.Flags().BoolVarP(&yesDelete, "yes", "y", false, "do not ask for confirmation")
	list.Aliases = []string{"list"}
	return adminParent("teams", "List every team, or create, rename, transfer, delete one or set its entrance limits", list,
		adminTeamCreateCmd(), rename, transfer, del, adminTeamLimitsCmd())
}

func adminTeamCreateCmd() *cobra.Command {
	var slug, owner string
	cmd := adminRun("create <name>", "Create a team for a user (default: you); the plan limit of free teams does not apply", cobra.ExactArgs(1),
		func(cmd *cobra.Command, c *apiclient.Client, args []string) error {
			t, err := c.AdminCreateTeam(cmd.Context(), model.AdminTeamCreateRequest{Name: args[0], Slug: slug, OwnerID: owner})
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), t)
			}
			owners := make([]string, 0, len(t.Owners))
			for _, o := range t.Owners {
				owners = append(owners, o.Email)
			}
			say(cmd.OutOrStdout(), "Created team %s (slug %s, id %s), owner %s.\n", t.Name, t.Slug, t.ID, dash(strings.Join(owners, ",")))
			return nil
		})
	f := cmd.Flags()
	f.StringVar(&slug, "slug", "", "team slug: a-z, 0-9 and - (default: from the name)")
	f.StringVar(&owner, "owner", "", "owner: a user id or email (default: you)")
	return cmd
}

func adminNodesCmd() *cobra.Command {
	list := adminRun("ls", "List every node registration", cobra.NoArgs, func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
		nodes, err := c.AdminNodes(cmd.Context())
		if err != nil {
			return err
		}
		if cli.json {
			return printJSON(cmd.OutOrStdout(), nodes)
		}
		tw := newTable(cmd.OutOrStdout())
		tw.row("ID\tNAME\tTEAM\tONLINE\tPLATFORM\tVERSION\tLAST SEEN\tDENS")
		for _, n := range nodes {
			tw.row("%s\t%s\t%s\t%v\t%s/%s\t%s\t%s\t%d", n.ID, n.Name, dash(n.TeamName), n.Online, n.OS, n.Arch, dash(n.Version), age(n.LastSeen), n.Dens.Total)
		}
		return tw.flush()
	})
	var yes bool
	unlink := adminRun("unlink <team> <node>", "Remove a node from a team: the tunnel closes and the node token stops working", cobra.ExactArgs(2),
		func(cmd *cobra.Command, c *apiclient.Client, args []string) error {
			ctx := cmd.Context()
			team, node := args[0], args[1]
			if team == "" {
				return errors.New("the team argument is empty: give a team id, slug or name (`knoll admin teams ls`)")
			}
			if err := nodeArg(node); err != nil {
				return err
			}
			name := node
			teams, teamsErr := c.AdminTeams(ctx)
			nodes, nodesErr := c.AdminNodes(ctx)
			if teamsErr == nil && nodesErr == nil { // else the relay reads the arguments as ids
				id, err := teamID(teams, team)
				if err != nil {
					return err
				}
				inTeam := slices.DeleteFunc(nodes, func(n model.NodeSummary) bool { return n.TeamID != id })
				n, err := apiclient.SelectNode(inTeam, node)
				if err != nil {
					return err
				}
				team, node, name = id, n.ID, n.Name
			}
			if err := confirm(cmd, yes, fmt.Sprintf("Unlink node %s from team %s?", name, args[0])); err != nil {
				return err
			}
			if err := c.AdminUnlinkNode(ctx, team, node); err != nil {
				return err
			}
			say(cmd.OutOrStdout(), "Unlinked node %s from team %s.\n", name, args[0])
			return nil
		})
	unlink.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	list.Aliases = []string{"list"}
	return adminParent("nodes", "List every node registration, or unlink one", list, unlink)
}

// teamID is the id of the team with id ref, else of the only team with the slug or the name ref.
func teamID(teams []model.AdminTeam, ref string) (string, error) {
	var ids []string
	for _, t := range teams {
		if t.ID == ref {
			return ref, nil
		}
		if t.Slug == ref || t.Name == ref {
			ids = append(ids, t.ID)
		}
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("no team has the id, slug or name %q (`knoll admin teams ls`)", ref)
	case 1:
		return ids[0], nil
	}
	for i, id := range ids {
		ids[i] = model.CommandArg(id, "<team id>")
	}
	return "", fmt.Errorf("several teams have the slug or the name %q, use the team id: %s", ref, strings.Join(ids, ", "))
}

func adminSignupCmd() *cobra.Command {
	get := adminRun("get", "Show the signup mode", cobra.NoArgs, func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
		s, err := c.AdminSettings(cmd.Context())
		if err != nil {
			return err
		}
		return printSignup(cmd, s)
	})
	set := adminRun("set open|invite|closed|default", "Set the signup mode; default: back to the --signup flag of the relay", cobra.ExactArgs(1),
		func(cmd *cobra.Command, c *apiclient.Client, args []string) error {
			mode := args[0]
			switch mode {
			case "open", "invite", "closed":
			case "default":
				mode = ""
			default:
				return fmt.Errorf("signup mode %q: use open, invite, closed or default", args[0])
			}
			s, err := c.AdminUpdateSettings(cmd.Context(), model.AdminSettingsRequest{Signup: &mode})
			if err != nil {
				return err
			}
			return printSignup(cmd, s)
		})
	return adminParent("signup", "Show the signup mode, or set it", get, set)
}

func printSignup(cmd *cobra.Command, s *model.AdminSettings) error {
	if cli.json {
		return printJSON(cmd.OutOrStdout(), s)
	}
	from := "the --signup flag"
	if s.SignupStored {
		from = "set by the operator; the --signup flag is " + s.SignupFlag
	}
	say(cmd.OutOrStdout(), "Signup: %s (%s)\n", s.Signup, from)
	return nil
}

func adminUsageCmd() *cobra.Command {
	return adminRun("usage", "Show the totals of the relay", cobra.NoArgs, func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
		ctx := cmd.Context()
		u, err := c.AdminUsage(ctx)
		if err != nil {
			return err
		}
		if cli.json {
			return printJSON(cmd.OutOrStdout(), u)
		}
		info, err := c.RelayInfo(ctx)
		if err != nil {
			return err
		}
		teams := fmt.Sprint(u.Teams)
		if info.Plans.Enabled {
			teams = fmt.Sprintf("%d (%d paid, %d seats)", u.Teams, u.PaidTeams, u.PaidSeats)
		}
		say(cmd.OutOrStdout(), "Users:   %d\nTeams:   %s\nNodes:   %d (%d online)\nDens: %d\n",
			u.Users, teams, u.Nodes, u.OnlineNodes, u.Dens)
		return nil
	})
}

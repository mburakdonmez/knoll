package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/authz"
	"github.com/mburakdonmez/knoll/internal/model"
)

// ruleNames maps rule subject and resource ids to readable names and back.
type ruleNames struct {
	ctx     context.Context
	c       *apiclient.Client
	team    string
	members []model.Member
	groups  []model.Group
	nodes   []model.NodeSummary
	loaded  bool
}

func (n *ruleNames) load() {
	if n.loaded {
		return
	}
	n.loaded = true
	n.members, _ = n.c.Members(n.ctx, n.team)
	n.groups, _ = n.c.Groups(n.ctx, n.team)
	n.nodes, _ = n.c.Nodes(n.ctx)
}

// subject turns "group:ops", "user:ann@example.com", "role:member" or "everyone" into the API form.
func (n *ruleNames) subject(s string) (string, error) {
	kind, ref, _ := strings.Cut(s, ":")
	switch kind {
	case "everyone":
		if ref != "" {
			return "", fmt.Errorf("subject %q: everyone takes no value", s)
		}
		return "everyone", nil
	case "role":
		r, err := roleOK(ref)
		if err != nil {
			return "", err
		}
		return "role:" + string(r), nil
	case "group":
		groups, err := n.c.Groups(n.ctx, n.team)
		if err != nil {
			return "", err
		}
		g, err := findGroup(groups, ref)
		if err != nil {
			return "", err
		}
		return "group:" + g.ID, nil
	case "user":
		members, err := n.c.Members(n.ctx, n.team)
		if err != nil {
			return "", err
		}
		m, err := findMember(members, ref)
		if err != nil {
			return "", err
		}
		return "user:" + m.User.ID, nil
	}
	return "", fmt.Errorf("subject %q: use user:<email>, group:<name>, role:<role> or everyone", s)
}

// resource turns "node:<name>", "den:<node>/<den>", "node-tag:x", "den-tag:x", "nodes:*" or "dens:*" into the API form.
func (n *ruleNames) resource(s string) (string, error) {
	kind, ref, _ := strings.Cut(s, ":")
	switch kind {
	case "nodes", "dens":
		if ref != "*" {
			return "", fmt.Errorf("resource %q: write %s:*", s, kind)
		}
		return s, nil
	case "node-tag", "den-tag", "secret-tag":
		if ref == "" {
			return "", fmt.Errorf("resource %q needs a tag", s)
		}
		return s, nil
	case "node":
		nodes, err := n.c.Nodes(n.ctx)
		if err != nil {
			return "", err
		}
		node, err := apiclient.SelectNode(nodes, ref)
		if err != nil {
			return "", err
		}
		return "node:" + node.ID, nil
	case "den":
		nodeRef, denRef, ok := strings.Cut(ref, "/")
		if !ok || nodeRef == "" || denRef == "" {
			return "", fmt.Errorf("resource %q: write den:<node>/<den>", s)
		}
		nodes, err := n.c.Nodes(n.ctx)
		if err != nil {
			return "", err
		}
		node, err := apiclient.SelectNode(nodes, nodeRef)
		if err != nil {
			return "", err
		}
		b, err := n.c.ResolveDen(n.ctx, node.ID, denRef)
		if err != nil {
			return "", err
		}
		return "den:" + node.ID + "/" + b.ID, nil
	case "secret":
		if ref != "*" && !authz.ValidSecretName(ref) {
			return "", fmt.Errorf("resource %q: write secret:<name> or secret:*", s)
		}
		return s, nil
	}
	return "", fmt.Errorf("resource %q: use node:<node>, den:<node>/<den>, node-tag:<tag>, den-tag:<tag>, nodes:*, dens:*, secret:<name>, secret:* or secret-tag:<tag>", s)
}

// show turns an API subject or resource into its readable form.
func (n *ruleNames) show(s string) string {
	kind, ref, _ := strings.Cut(s, ":")
	switch kind {
	case "group":
		n.load()
		if g, err := findGroup(n.groups, ref); err == nil {
			return "group:" + g.Name
		}
	case "user":
		n.load()
		if m, err := findMember(n.members, ref); err == nil && m.User.Email != "" {
			return "user:" + m.User.Email
		}
	case "node":
		n.load()
		for _, x := range n.nodes {
			if x.ID == ref && x.Name != "" {
				return "node:" + x.Name
			}
		}
	case "den":
		n.load()
		nodeID, b, _ := strings.Cut(ref, "/")
		for _, x := range n.nodes {
			if x.ID == nodeID && x.Name != "" {
				return "den:" + x.Name + "/" + b
			}
		}
	}
	return s
}

func ruleCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "rule",
		Aliases: []string{"rules"},
		Short:   "Permission rules of the selected team",
		Long: `Permission rules allow or deny actions to members, groups and roles.
Owners and managers are not affected. A matching deny wins over an allow.

Subjects:  user:<email>, group:<name>, role:<member|viewer>, everyone
Resources: node:<node>, den:<node>/<den>, node-tag:<tag>, den-tag:<tag>, nodes:*, dens:*
           secret:<name>, secret:*, secret-tag:<tag>
Actions:   view, use, create, delete, manage (nodes and dens)
           list, use, read, write, delete, manage (secrets)`,
	}
	addAccountFlags(cmd)
	ls := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the rules",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			rules, err := c.Rules(ctx, team)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), rules)
			}
			names := &ruleNames{ctx: ctx, c: c, team: team}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tEFFECT\tACTIONS\tSUBJECT\tRESOURCE\tNOTE")
			for _, r := range rules {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Effect, strings.Join(r.Actions, ","), names.show(r.Subject), names.show(r.Resource), r.Note)
			}
			return tw.Flush()
		},
	}
	var subject, resource, allow, deny, note string
	add := &cobra.Command{
		Use:   "add --subject <subject> --resource <resource> (--allow <actions> | --deny <actions>)",
		Short: "Add a rule",
		Example: `  knoll rule add --subject group:ops --resource den-tag:prod --allow view,use
  knoll rule add --subject role:member --resource node:build-box --deny create
  knoll rule add --subject user:ann@example.com --resource den:build-box/dev --allow use
  knoll rule add --subject group:ops --resource secret-tag:prod --allow use`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if (allow == "") == (deny == "") {
				return errors.New("give exactly one of --allow or --deny")
			}
			if subject == "" || resource == "" {
				return errors.New("--subject and --resource are required")
			}
			req := model.RuleRequest{Effect: "allow", Actions: splitList(allow), Note: note}
			if deny != "" {
				req.Effect, req.Actions = "deny", splitList(deny)
			}
			check := checkActions
			if strings.HasPrefix(resource, "secret:") || strings.HasPrefix(resource, "secret-tag:") {
				check = checkSecretActions
			}
			if err := check(req.Actions); err != nil {
				return err
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			names := &ruleNames{ctx: ctx, c: c, team: team}
			if req.Subject, err = names.subject(subject); err != nil {
				return err
			}
			if req.Resource, err = names.resource(resource); err != nil {
				return err
			}
			r, err := c.CreateRule(ctx, team, req)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), r)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Added rule %s: %s %s %s on %s.\n", r.ID, r.Effect, names.show(r.Subject), strings.Join(r.Actions, ","), names.show(r.Resource))
			return nil
		},
	}
	f := add.Flags()
	f.StringVar(&subject, "subject", "", "who: user:<email>, group:<name>, role:<role> or everyone")
	f.StringVar(&resource, "resource", "", "what: node:<node>, den:<node>/<den>, node-tag:<tag>, den-tag:<tag>, nodes:*, dens:*, secret:<name>, secret:*, secret-tag:<tag>")
	f.StringVar(&allow, "allow", "", "comma-separated actions to allow")
	f.StringVar(&deny, "deny", "", "comma-separated actions to deny")
	f.StringVar(&note, "note", "", "why the rule exists")
	rm := &cobra.Command{
		Use:     "rm <rule id>...",
		Aliases: []string{"remove", "delete"},
		Short:   "Remove rules",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, team, err := teamClient(ctx)
			if err != nil {
				return err
			}
			var errs []error
			for _, id := range args {
				if err := c.DeleteRule(ctx, team, id); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", id, err))
				} else if !cli.json {
					fmt.Fprintf(cmd.OutOrStdout(), "Removed rule %s.\n", id)
				}
			}
			return errors.Join(errs...)
		},
	}
	cmd.AddCommand(ls, add, rm)
	return cmd
}

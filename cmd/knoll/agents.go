package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/agents"
	"github.com/mburakdonmez/knoll/internal/buildinfo"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/server"
)

func init() {
	rootCmd.AddCommand(agentsCommand())
}

type agentFlags struct {
	json, all, skillsOnly, mcpOnly, dryRun bool
	command                                string
}

func agentsCommand() *cobra.Command {
	var f agentFlags
	cmd := &cobra.Command{
		Use:     "agents",
		Aliases: []string{"agent"},
		Short:   "Set up AI agents on this machine: the Knoll skills and the Knoll MCP server",
		Long: "Find the AI agent harnesses on this machine (Claude Code, Codex, omp, Cursor, ...) and install the Knoll skills\n" +
			"and the Knoll MCP server into their global configuration, or remove them.\n\n" +
			"Knoll changes only the knoll entry of a config file, and only skill folders with its marker file\n" +
			"(" + agents.MarkerFile + "). Before the first change of a file it saves a copy as <file>.knoll-backup.",
		Example: `  knoll agents status
  knoll agents install claude-code codex
  knoll agents install --all --dry-run
  knoll agents remove omp --mcp-only
  knoll agents update`,
	}
	pf := cmd.PersistentFlags()
	pf.String("home", "", "Knoll home directory (env KNOLL_HOME, default ~/.knoll)")
	pf.BoolVar(&f.json, "json", false, "print JSON")
	pf.StringVar(&f.command, "command", "", "knoll binary that the MCP entries run (default: this knoll, by its stable path)")

	detect := &cobra.Command{
		Use:   "detect",
		Short: "List the AI agents found on this machine",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			l, err := agentList(cmd, f)
			if err != nil {
				return err
			}
			var found []model.AgentHarness
			for _, h := range l.Harnesses {
				if h.Found {
					found = append(found, h)
				}
			}
			if f.json {
				return printJSON(cmd.OutOrStdout(), emptyIfNil(found))
			}
			if len(found) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No AI agents found.")
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tAGENT\tFOUND AT")
			for _, h := range found {
				fmt.Fprintf(tw, "%s\t%s\t%s\n", h.ID, h.Name, h.FoundAt)
			}
			return tw.Flush()
		},
	}

	status := &cobra.Command{
		Use:   "status [agent...]",
		Short: "Show the Knoll skills and MCP state of every AI agent",
		RunE: func(cmd *cobra.Command, args []string) error {
			l, err := agentList(cmd, f)
			if err != nil {
				return err
			}
			if len(args) > 0 {
				var keep []model.AgentHarness
				for _, id := range args {
					if _, ok := agents.HarnessByID(id); !ok {
						return unknownAgent(id)
					}
					for _, h := range l.Harnesses {
						if h.ID == id {
							keep = append(keep, h)
						}
					}
				}
				l.Harnesses = keep
			}
			if f.json {
				return printJSON(cmd.OutOrStdout(), l)
			}
			printAgentStatus(cmd.OutOrStdout(), l)
			return nil
		},
	}

	install := &cobra.Command{
		Use:   "install [agent...]",
		Short: "Install the Knoll skills and MCP server into AI agents (--all: every agent found)",
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := agentManager(cmd, f)
			if err != nil {
				return err
			}
			ids, err := agentIDs(args, f.all, m.Found)
			if err != nil {
				return err
			}
			o, err := agentOptions(f)
			if err != nil {
				return err
			}
			changes, err := m.Install(ids, o)
			return printAgentChanges(cmd, f, m, changes, err)
		},
	}

	remove := &cobra.Command{
		Use:     "remove [agent...]",
		Aliases: []string{"rm", "uninstall"},
		Short:   "Remove the Knoll skills and MCP server that Knoll installed (--all: from every agent)",
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := agentManager(cmd, f)
			if err != nil {
				return err
			}
			ids, err := agentIDs(args, f.all, func() []string {
				var all []string
				for _, h := range agents.Harnesses {
					all = append(all, h.ID)
				}
				return all
			})
			if err != nil {
				return err
			}
			o, err := agentOptions(f)
			if err != nil {
				return err
			}
			changes, err := m.Remove(ids, o)
			return printAgentChanges(cmd, f, m, changes, err)
		},
	}

	update := &cobra.Command{
		Use:   "update",
		Short: "Refresh the skills and MCP entries that Knoll installed, after a Knoll update",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			m, err := agentManager(cmd, f)
			if err != nil {
				return err
			}
			changes, err := m.Update(f.dryRun)
			return printAgentChanges(cmd, f, m, changes, err)
		},
	}

	for _, c := range []*cobra.Command{install, remove} {
		c.Flags().BoolVar(&f.all, "all", false, "every agent: install into the agents found, remove from all")
		c.Flags().BoolVar(&f.skillsOnly, "skills-only", false, "only the skills")
		c.Flags().BoolVar(&f.mcpOnly, "mcp-only", false, "only the MCP server")
	}
	for _, c := range []*cobra.Command{install, remove, update} {
		c.Flags().BoolVar(&f.dryRun, "dry-run", false, "print the planned file changes and write nothing")
	}
	cmd.AddCommand(detect, status, install, remove, update)
	return cmd
}

func unknownAgent(id string) error {
	var ids []string
	for _, h := range agents.Harnesses {
		ids = append(ids, h.ID)
	}
	return fmt.Errorf("unknown agent %q: use %s", id, strings.Join(ids, ", "))
}

func agentManager(cmd *cobra.Command, f agentFlags) (*agents.Manager, error) {
	env, err := agents.DetectEnv()
	if err != nil {
		return nil, err
	}
	home, err := homeDir(cmd)
	if err != nil {
		return nil, err
	}
	command := f.command
	if command == "" {
		command = agents.DefaultCommand(env)
	}
	return &agents.Manager{Env: env, Home: home, Version: buildinfo.Version, Command: command}, nil
}

func agentList(cmd *cobra.Command, f agentFlags) (model.AgentList, error) {
	m, err := agentManager(cmd, f)
	if err != nil {
		return model.AgentList{}, err
	}
	l, err := m.List()
	if err != nil {
		return l, err
	}
	fc, err := server.ReadFileConfig(m.Home)
	if err != nil {
		return l, err
	}
	l.AutoUpdate = fc.AgentsAutoUpdateOn()
	return l, nil
}

func agentIDs(args []string, all bool, allIDs func() []string) ([]string, error) {
	switch {
	case all && len(args) > 0:
		return nil, errors.New("give agents or --all, not both")
	case all:
		ids := allIDs()
		if len(ids) == 0 {
			return nil, errors.New("no AI agents found on this machine: name one, for example knoll agents install claude-code")
		}
		return ids, nil
	case len(args) == 0:
		return nil, errors.New("name the agents (see knoll agents status), or use --all")
	}
	for _, id := range args {
		if _, ok := agents.HarnessByID(id); !ok {
			return nil, unknownAgent(id)
		}
	}
	return args, nil
}

func agentOptions(f agentFlags) (agents.Options, error) {
	if f.skillsOnly && f.mcpOnly {
		return agents.Options{}, errors.New("give --skills-only or --mcp-only, not both")
	}
	return agents.Options{Skills: !f.mcpOnly, MCP: !f.skillsOnly, DryRun: f.dryRun}, nil
}

func printAgentChanges(cmd *cobra.Command, f agentFlags, m *agents.Manager, changes []model.AgentChange, runErr error) error {
	out := cmd.OutOrStdout()
	if f.json {
		res := model.AgentResult{Changes: emptyIfNil(changes)}
		l, err := m.List()
		if err != nil {
			return errors.Join(runErr, err)
		}
		res.List = l
		if err := printJSON(out, res); err != nil {
			return err
		}
		return runErr
	}
	switch {
	case len(changes) == 0 && runErr == nil:
		fmt.Fprintln(out, "Nothing to change.")
	case f.dryRun:
		fmt.Fprintln(out, "Planned changes (nothing is written):")
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for _, c := range changes {
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", c.Harness, c.Action, c.Path, c.Detail)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	return runErr
}

func printAgentStatus(w io.Writer, l model.AgentList) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tAGENT\tFOUND\tSKILLS\tMCP")
	for _, h := range l.Harnesses {
		found := "no"
		if h.Found {
			found = "yes"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", h.ID, h.Name, found, skillsCell(h.Skills), mcpCell(h.MCP))
	}
	_ = tw.Flush()
	fmt.Fprintf(w, "\nSkills of Knoll %s. MCP command: %s mcp. Auto-update: %s.\n", l.Version, l.Command, onOff(l.AutoUpdate))
}

func skillsCell(s *model.AgentSkills) string {
	if s == nil {
		return "not supported"
	}
	if s.Installed == 0 {
		return "none"
	}
	out := fmt.Sprintf("%d/%d %s", s.Installed, s.Total, s.Version)
	if s.State == model.AgentSkillsOutdated {
		out += " (outdated)"
	}
	if !s.Owned {
		out += " (shared folder)"
	}
	return out
}

func mcpCell(m *model.AgentMCP) string {
	switch {
	case m == nil:
		return "not supported"
	case m.State == model.AgentMCPError:
		return "error: " + m.Error
	case m.State == model.AgentMCPDiffers && m.Owned:
		return "outdated: " + m.Command
	case m.State == model.AgentMCPDiffers:
		return "set by you: " + m.Command
	}
	return m.State
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

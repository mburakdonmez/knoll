package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// statsInterval is the refresh of --watch; tests shorten it.
var statsInterval = 2 * time.Second

// clearScreen moves the cursor home and clears a terminal.
const clearScreen = "\033[H\033[2J"

// watchStats runs render once, or every statsInterval until Ctrl-C with
// watch. It clears the screen before each round only on a terminal.
func watchStats(ctx context.Context, out io.Writer, watch bool, render func(io.Writer) error) error {
	tty := watch && isTerminal(out)
	for {
		if tty {
			fmt.Fprint(out, clearScreen)
		}
		if err := render(out); err != nil {
			return err
		}
		if !watch {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(statsInterval):
		}
		if !tty {
			sayln(out)
		}
	}
}

// humanBytes is a size in binary units: "512 B", "1.5 MiB".
func humanBytes(n int64) string {
	const units = "KMGTPE"
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " B"
	}
	f, i := float64(n)/1024, 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	return trimZero(f) + " " + units[i:i+1] + "iB"
}

// humanRate is a rate in decimal units, as docker stats: "950 B/s", "1.2 kB/s".
func humanRate(bps float64) string {
	units := []string{"B/s", "kB/s", "MB/s", "GB/s", "TB/s"}
	i := 0
	for bps >= 1000 && i < len(units)-1 {
		bps /= 1000
		i++
	}
	if i == 0 {
		return strconv.Itoa(int(bps+0.5)) + " B/s"
	}
	return trimZero(bps) + " " + units[i]
}

// trimZero formats with one decimal and drops ".0".
func trimZero(f float64) string {
	return strings.TrimSuffix(strconv.FormatFloat(f, 'f', 1, 64), ".0")
}

func percent(part, whole float64) string {
	if whole <= 0 {
		return "-"
	}
	return strconv.FormatFloat(part/whole*100, 'f', 1, 64) + "%"
}

func cores(f float64) string { return strconv.FormatFloat(f, 'f', 2, 64) }

// cpuLimit is the CPU limit of a den in cores: its limit, else the CPUs of its engine.
func cpuLimit(u model.DenUsage) float64 {
	if u.CPULimit > 0 {
		return u.CPULimit
	}
	return float64(u.NodeCPUs)
}

// noteMissing reports whether a note says that the metric has no value.
func noteMissing(notes []model.MetricNote, metric string) bool {
	for _, n := range notes {
		if n.Metric == metric && n.Missing {
			return true
		}
	}
	return false
}

// statsCells are the usage columns of a den row.
func statsCells(u model.DenUsage) []string {
	if u.At.IsZero() {
		return []string{"-", "-", "-", "-", "-", "-", "-", "-"}
	}
	limit := cpuLimit(u)
	cells := []string{
		percent(u.CPU, limit),
		cores(u.CPU) + " / " + trimZero(limit),
		humanBytes(u.Memory) + " / " + humanBytes(u.MemoryLimit),
		percent(float64(u.Memory), float64(u.MemoryLimit)),
		humanRate(u.NetRxRate) + " / " + humanRate(u.NetTxRate),
		humanRate(u.BlockReadRate) + " / " + humanRate(u.BlockWriteRate),
		strconv.Itoa(u.PIDs),
		humanBytes(u.DiskRW + u.DiskHome),
	}
	for i, m := range []string{model.MetricCPU, model.MetricCPU, model.MetricMemory, model.MetricMemory, model.MetricNetwork, model.MetricBlockIO, model.MetricPIDs, model.MetricDisk} {
		if noteMissing(u.Notes, m) {
			cells[i] = "-"
		}
	}
	if u.DiskAt == nil {
		cells[7] = "-"
	}
	return cells
}

var statsHeader = []string{"CPU %", "CORES", "MEM USAGE / LIMIT", "MEM %", "NET RX / TX", "BLOCK R / W", "PIDS", "DISK"}

func printNotes(w io.Writer, notes []model.MetricNote) {
	for _, n := range notes {
		say(w, "Note (%s): %s\n", n.Metric, n.Text)
	}
}

// denStats is the JSON of knoll den stats.
type denStats struct {
	NodeRef   string                  `json:"node_ref"`
	Usage     model.DenUsage          `json:"usage"`
	Range     string                  `json:"range,omitempty"`
	Summary   *apiclient.UsageSummary `json:"summary,omitempty"`
	History   *model.MetricHistory    `json:"history,omitempty"`
	Processes *model.ProcessList      `json:"processes,omitempty"`
}

func denStatsCmd() *cobra.Command {
	var watch, processes bool
	var rangeName string
	cmd := &cobra.Command{
		Use:   "stats <den>",
		Short: "Show the CPU, memory, network, disk and process usage of a den",
		Long: "Show the latest usage of a den. --range adds the average and the highest value over that range.\n" +
			"--processes adds the top processes (needs use on the den).",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var length time.Duration
			var step int
			if rangeName != "" {
				var err error
				if length, step, err = apiclient.MetricsRange(rangeName); err != nil {
					return err
				}
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, b, err := target(ctx, c, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			node := apiclient.NodeRef(n)
			load := func() (*denStats, error) {
				cur, err := c.NodeMetricsCurrent(ctx, node)
				if err != nil {
					return nil, err
				}
				st := &denStats{NodeRef: node, Usage: model.DenUsage{DenID: b.ID, Name: b.Name, State: b.State}}
				for _, u := range cur.Dens {
					if u.DenID == b.ID {
						st.Usage = u
					}
				}
				if rangeName != "" {
					to := time.Now()
					h, err := c.DenMetricsHistory(ctx, node, b.ID, to.Add(-length), to, step)
					if err != nil {
						return nil, err
					}
					sum := apiclient.SummarizeHistory(h)
					st.Range, st.Summary, st.History = rangeName, &sum, h
				}
				if processes && st.Usage.State == model.StateRunning {
					if st.Processes, err = c.DenProcesses(ctx, node, b.ID, 10); err != nil {
						return nil, err
					}
				}
				return st, nil
			}
			return watchStats(ctx, cmd.OutOrStdout(), watch, func(w io.Writer) error {
				st, err := load()
				if err != nil {
					return err
				}
				if cli.json {
					return printJSON(w, st)
				}
				return printDenStats(w, n.Name, st)
			})
		},
	}
	f := cmd.Flags()
	f.BoolVar(&watch, "watch", false, "refresh every 2 seconds until Ctrl-C")
	f.StringVar(&rangeName, "range", "", "add a summary over 1h, 24h, 7d, 30d or 1y")
	f.BoolVar(&processes, "processes", false, "add the top processes of a running den")
	return cmd
}

func printDenStats(w io.Writer, nodeName string, st *denStats) error {
	u := st.Usage
	say(w, "%s (%s) on %s: %s\n", u.Name, u.DenID, dash(nodeName), u.State)
	tw := newTable(w)
	tw.cells(statsHeader...)
	tw.cells(statsCells(u)...)
	if err := tw.flush(); err != nil {
		return err
	}
	if st.Summary != nil {
		printSummary(w, st.Range, st.Summary)
	}
	if st.Processes != nil {
		printProcesses(w, st.Processes)
	}
	printNotes(w, u.Notes)
	return nil
}

func printSummary(w io.Writer, rangeName string, s *apiclient.UsageSummary) {
	say(w, "\nLast %s (step %s, %d points)\n", rangeName, duration(time.Duration(s.Step)*time.Second), s.Points)
	if s.Points == 0 {
		sayln(w, "No data in this range.")
		return
	}
	tw := newTable(w)
	tw.row("METRIC\tAVG\tMAX")
	cpu := func(f float64) string {
		if s.CPULimit > 0 {
			return cores(f) + " cores (" + percent(f, s.CPULimit) + ")"
		}
		return cores(f) + " cores"
	}
	tw.row("CPU\t%s\t%s", cpu(s.CPU.Avg), cpu(s.CPU.Max))
	tw.row("Memory\t%s\t%s", humanBytes(int64(s.Memory.Avg)), humanBytes(int64(s.Memory.Max)))
	tw.row("Net rx\t%s\t%s", humanRate(s.NetRxRate.Avg), humanRate(s.NetRxRate.Max))
	tw.row("Net tx\t%s\t%s", humanRate(s.NetTxRate.Avg), humanRate(s.NetTxRate.Max))
	tw.row("Block read\t%s\t%s", humanRate(s.BlockRead.Avg), humanRate(s.BlockRead.Max))
	tw.row("Block write\t%s\t%s", humanRate(s.BlockWrite.Avg), humanRate(s.BlockWrite.Max))
	tw.row("PIDs\t%s\t%d", trimZero(s.PIDs.Avg), int(s.PIDs.Max))
	tw.row("Disk (last)\t%s\t", humanBytes(s.Disk))
	tw.flush()
}

func printProcesses(w io.Writer, p *model.ProcessList) {
	say(w, "\nTop processes (%d of %d)\n", len(p.Processes), p.Total)
	tw := newTable(w)
	tw.row("PID\tUSER\tCPU\tMEM\tCOMMAND")
	for _, pr := range p.Processes {
		command := cmp.Or(pr.Command, pr.Name)
		if len(command) > 80 {
			command = command[:77] + "..."
		}
		tw.row("%d\t%s\t%s\t%s\t%s", pr.PID, dash(pr.User), cores(pr.CPU), humanBytes(pr.Memory), command)
	}
	tw.flush()
}

func nodeStatsCmd() *cobra.Command {
	var watch bool
	cmd := &cobra.Command{
		Use:   "stats [node]",
		Short: "Show the CPU, memory, disk and network usage of a node",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			ref := cli.node
			if len(args) == 1 {
				if err := nodeArg(args[0]); err != nil {
					return err
				}
				ref = args[0]
			}
			n, err := c.ResolveNode(ctx, ref, apiclient.EffectOther)
			if err != nil {
				return err
			}
			return watchStats(ctx, cmd.OutOrStdout(), watch, func(w io.Writer) error {
				cur, err := c.NodeMetricsCurrent(ctx, apiclient.NodeRef(n))
				if err != nil {
					return err
				}
				if cli.json {
					return printJSON(w, cur)
				}
				return printNodeStats(w, n.Name, cur)
			})
		},
	}
	cmd.Flags().BoolVar(&watch, "watch", false, "refresh every 2 seconds until Ctrl-C")
	return cmd
}

func printNodeStats(w io.Writer, name string, cur *model.MetricsCurrent) error {
	u := cur.Node
	say(w, "%s: %d CPUs, %s, up %s\n", dash(name), u.CPUs, dash(u.OS), duration(time.Duration(u.UptimeSec)*time.Second))
	tw := newTable(w)
	cpu := cores(u.CPU) + " cores (" + percent(u.CPU, float64(u.CPUs)) + ")"
	if noteMissing(u.Notes, model.MetricHostCPU) {
		cpu = "-"
	}
	tw.row("CPU\t%s\tload %.2f %.2f %.2f", cpu, u.Load1, u.Load5, u.Load15)
	tw.row("Memory\t%s / %s\t%s", humanBytes(u.Memory), humanBytes(u.MemoryTotal), percent(float64(u.Memory), float64(u.MemoryTotal)))
	tw.row("Disk\t%s free of %s\t%s used", humanBytes(u.DiskFree), humanBytes(u.DiskTotal), percent(float64(u.DiskTotal-u.DiskFree), float64(u.DiskTotal)))
	tw.row("Net\trx %s\ttx %s", humanRate(u.NetRxRate), humanRate(u.NetTxRate))
	tw.row("Dens\t%d running\t%s cores, %s", u.Dens, cores(u.DensCPU), humanBytes(u.DensMemory))
	tw.row("Engine\t%s cores\t%s", cores(u.EngineCPU), humanBytes(u.EngineMemory))
	tw.row("Knoll\t%s cores\t%s", cores(u.KnollCPU), humanBytes(u.KnollMemory))
	for _, e := range u.Engines {
		tw.row("Runtime %s\t%d dens, %s cores, %s\timages %s, containers %s, volumes %s",
			e.ID, e.Dens, cores(e.CPU), humanBytes(e.MemoryUsed), humanBytes(e.Images), humanBytes(e.Containers), humanBytes(e.Volumes))
	}
	if err := tw.flush(); err != nil {
		return err
	}
	printNotes(w, u.Notes)
	return nil
}

func statsCommand() *cobra.Command {
	var watch bool
	var sortBy string
	cmd := &cobra.Command{
		Use:   "stats",
		Short: "Show the usage of the running dens on every node (--node: of one node)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if sortBy != "cpu" && sortBy != "memory" {
				return fmt.Errorf("unknown --sort %q: use cpu or memory", sortBy)
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			ref := ""
			if cli.node != "" {
				n, err := c.ResolveNode(ctx, cli.node, apiclient.EffectOther)
				if err != nil {
					return err
				}
				ref = apiclient.NodeRef(n)
			}
			return watchStats(ctx, cmd.OutOrStdout(), watch, func(w io.Writer) error {
				list, err := c.MetricsCurrent(ctx, ref)
				if err != nil {
					return err
				}
				list.Dens = runningUsage(list.Dens, sortBy)
				if cli.json {
					return printJSON(w, list)
				}
				return printStatsList(w, list)
			})
		},
	}
	addClientFlags(cmd, true)
	cmd.Flags().BoolVar(&watch, "watch", false, "refresh every 2 seconds until Ctrl-C")
	cmd.Flags().StringVar(&sortBy, "sort", "cpu", "sort by cpu or memory")
	return cmd
}

// runningUsage keeps the dens with a sample, highest CPU or memory first.
func runningUsage(in []model.DenUsageEntry, sortBy string) []model.DenUsageEntry {
	out := make([]model.DenUsageEntry, 0, len(in))
	for _, e := range in {
		if !e.Usage.At.IsZero() {
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b model.DenUsageEntry) int {
		if sortBy == "memory" {
			return cmp.Compare(b.Usage.Memory, a.Usage.Memory)
		}
		return cmp.Compare(b.Usage.CPU, a.Usage.CPU)
	})
	return out
}

func printStatsList(w io.Writer, list model.MetricsList) error {
	tw := newTable(w)
	tw.cells(append([]string{"ID", "NAME", "NODE"}, statsHeader...)...)
	for _, e := range list.Dens {
		tw.cells(append([]string{e.Usage.DenID, e.Usage.Name, dash(e.NodeName)}, statsCells(e.Usage)...)...)
	}
	if err := tw.flush(); err != nil {
		return err
	}
	if len(list.Dens) == 0 {
		sayln(w, "No running dens.")
	}
	for _, e := range list.Errors {
		say(w, "node %s (%s): %s\n", dash(e.NodeName), e.NodeRef, e.Error)
	}
	return nil
}

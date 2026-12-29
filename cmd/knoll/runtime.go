package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

func runtimeCommand() *cobra.Command {
	runtimeCmd := &cobra.Command{
		Use:     "runtime",
		Aliases: []string{"runtimes"},
		Short:   "Set up where dens run: Docker or the built-in gVisor runtime",
		Long: "A runtime is where the dens of a node run. \"docker\" uses a Docker-compatible engine that is already on the machine. " +
			"\"builtin\" is a runtime with gVisor that Knoll installs and runs itself. A node can run both: new dens use the default runtime " +
			"unless `knoll den create --runtime` names another.",
	}
	addClientFlags(runtimeCmd, true)
	runtimeCmd.AddCommand(
		runtimeLsCmd(),
		runtimeActionCmd(model.EngineActionSetDefault, "Make a runtime the default of new dens (installs and starts it when needed)", true, true),
		runtimeActionCmd(model.EngineActionInstall, "Download and set up the built-in runtime without starting it", false, true),
		runtimeActionCmd(model.EngineActionStart, "Start a runtime", false, true),
		runtimeActionCmd(model.EngineActionStop, "Stop a runtime (its dens stop)", false, false),
		runtimeActionCmd(model.EngineActionCancel, "Stop a running install or start of the built-in runtime (downloads stay for the next try)", false, false),
		runtimeActionCmd(model.EngineActionRemove, "Remove the built-in runtime and its data (dens on it are lost)", false, false),
		runtimeActionCmd(model.EngineActionRefresh, "Look for the runtime again, for example after you start Docker", true, false),
		runtimeGVisorCmd(),
		runtimeIsolationCmd(),
	)
	return runtimeCmd
}

// runtimeVerb is the CLI word of an engine action: set_default is `knoll runtime default`.
func runtimeVerb(action string) string {
	switch action {
	case model.EngineActionSetDefault:
		return "default"
	case model.EngineActionSetIsolation:
		return "isolation"
	}
	for verb, a := range gvisorActions {
		if a == action {
			return "gvisor " + verb
		}
	}
	return action
}

func runtimeLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the runtimes of a node",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, err := c.ResolveNode(ctx, cli.node, apiclient.EffectOther)
			if err != nil {
				return err
			}
			engines, err := c.ListEngines(ctx, apiclient.NodeRef(n))
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if cli.json {
				if engines == nil {
					engines = []model.Engine{}
				}
				return printJSON(out, engines)
			}
			node := ""
			if !n.Local {
				node = apiclient.NodeRef(n)
			}
			printEngines(out, engines, node)
			return nil
		},
	}
}

func engineStatus(e model.Engine) string {
	if e.NoAnswerSince != nil {
		return "does not answer"
	}
	return string(e.Status)
}

// printEngines shows the runtimes of node, "" for the local one.
func printEngines(out io.Writer, engines []model.Engine, node string) {
	tw := newTable(out)
	tw.row("ID\tNAME\tSTATUS\tDEFAULT\tISOLATIONS\tDENS\tACTIONS")
	for _, e := range engines {
		def := ""
		if e.Default {
			def = "yes"
		}
		status := engineStatus(e)
		if e.Progress != nil {
			status += " (" + progressText(e.Progress) + ")"
		}
		actions := make([]string, len(e.Actions))
		for i, a := range e.Actions {
			actions[i] = runtimeVerb(a)
		}
		tw.row("%s\t%s\t%s\t%s\t%s\t%d/%d\t%s", e.ID, e.Name, status, def, dash(strings.Join(e.Isolations, ",")),
			e.Dens.Running, e.Dens.Total, dash(strings.Join(actions, ",")))
	}
	_ = tw.flush()
	for _, e := range engines {
		unmet := unmetRequirements(e)
		if e.Detail == "" && len(e.Help) == 0 && e.Endpoint == "" && unmet == "" && e.DefaultIsolation == "" && e.GVisor == nil && len(e.OtherEngines) == 0 {
			continue
		}
		say(out, "\n%s:\n", e.ID)
		if e.Endpoint != "" {
			say(out, "  endpoint: %s\n", e.Endpoint)
		}
		if e.Detail != "" {
			say(out, "  %s\n", e.Detail)
		}
		if e.NoAnswerSince != nil {
			say(out, "  no answer for %s\n", age(*e.NoAnswerSince))
		}
		if unmet != "" {
			say(out, "  needs: %s\n", unmet)
		}
		printOtherEngines(out, e, node)
		printEngineExtras(out, e)
		printHelp(out, e.Help)
	}
}

// printOtherEngines tells which dens wait for another engine than the one in use, and what to do. The values come
// from the node, and a user copies the command into a shell: commandLine quotes them, and a value that it cannot
// quote gives no command, and so does an id or a ref that is not plain.
func printOtherEngines(out io.Writer, e model.Engine, node string) {
	for _, o := range e.OtherEngines {
		where := "Its endpoint is not known"
		if o.Endpoint != "" {
			where = "Its last endpoint was " + o.Endpoint
		} else if node != "" {
			where = "Ask the operator of the node to select that engine"
		}
		say(out, "  %s in another engine than the one in use. %s\n", plural(o.Dens, "den"), where)
		if o.Endpoint == "" || o.Endpoint == e.Endpoint || !model.PlainArg(e.ID) || node != "" && !model.PlainArg(node) {
			continue
		}
		cmd, missing := commandLine(runtime.GOOS, "knoll runtime refresh", [][2]string{{"", e.ID}, {"--endpoint", o.Endpoint}, {"--node", node}})
		if cmd != "" && missing == "" {
			say(out, "    to use that engine: %s\n", cmd)
		}
	}
	if len(e.OtherEngines) > 0 {
		sayln(out, "    if that engine was reset or removed: knoll den rm --forget <den>...")
	}
}

// unmetRequirements lists the requirements this node does not meet.
func unmetRequirements(e model.Engine) string {
	var out []string
	for _, r := range e.Requirements {
		if r.Met != nil && !*r.Met {
			out = append(out, r.Label)
		}
	}
	return strings.Join(out, ", ")
}

// printHelp prints the ways to fix an engine, one short line each.
func printHelp(out io.Writer, help []model.HelpItem) {
	for _, h := range help {
		switch h.Kind {
		case model.HelpLink:
			say(out, "  - %s: %s\n", h.Label, h.URL)
		case model.HelpCommand:
			say(out, "  - %s: %s\n", h.Label, h.Command)
		case model.HelpAction:
			say(out, "  - %s: knoll runtime %s %s\n", h.Label, model.CommandArg(runtimeVerb(h.Action), "<action>"), model.CommandArg(h.Engine, "<runtime>"))
		}
	}
}

// progressText is one short line: percent, downloaded bytes, speed, time
// left, and the active steps.
func progressText(p *model.Progress) string {
	var parts []string
	if p.Percent > 0 {
		parts = append(parts, fmt.Sprintf("%.0f%%", p.Percent))
	}
	if p.BytesTotal > 0 && p.BytesDone < p.BytesTotal {
		parts = append(parts, fmt.Sprintf("%d/%d MB", p.BytesDone>>20, p.BytesTotal>>20))
		if p.BytesPerSec > 0 {
			parts = append(parts, fmt.Sprintf("%.1f MB/s", float64(p.BytesPerSec)/(1<<20)))
		}
		if p.EtaSec > 0 {
			parts = append(parts, fmt.Sprintf("%d:%02d left", p.EtaSec/60, p.EtaSec%60))
		}
	}
	if p.Step != "" {
		parts = append(parts, p.Step)
	}
	return strings.Join(parts, " · ")
}

// progressPrinter shows progress lines: one rewritten line on a terminal, else one line per change.
type progressPrinter struct {
	w    io.Writer
	tty  bool
	last string
}

// newProgress prints progress on stderr, nothing with --json.
func newProgress(cmd *cobra.Command) *progressPrinter {
	p := &progressPrinter{w: cmd.ErrOrStderr(), tty: isTerminal(cmd.ErrOrStderr())}
	if cli.json {
		p.w = io.Discard
	}
	return p
}

// progressLine is "<name>: <status> - <progress>".
func progressLine(name, status string, pr *model.Progress) string {
	line := name + ": " + status
	if pr != nil {
		if t := progressText(pr); t != "" {
			line += " - " + t
		}
	}
	return line
}

func (p *progressPrinter) show(line string) {
	if line == p.last {
		return
	}
	p.last = line
	if p.tty {
		say(p.w, "\r\033[K%s", line)
		return
	}
	sayln(p.w, line)
}

func (p *progressPrinter) engine(e model.Engine) {
	p.show(progressLine(e.ID, string(e.Status), e.Progress))
}

func (p *progressPrinter) done() {
	if p.tty && p.last != "" {
		sayln(p.w)
	}
	p.last = ""
}

// pollInterval is how often commands poll a long action. Tests shorten it.
var pollInterval = time.Second

// nextSignal is ctx without the signal that ended it. It ends on the next Ctrl-C or SIGTERM.
func nextSignal(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.WithoutCancel(ctx), os.Interrupt, syscall.SIGTERM)
}

// askCancel asks whether Ctrl-C cancels the action. An earlier Ctrl-C is the reason for the question, so ctx is that of
// nextSignal. The error is that of a signal in ctx. Tests replace it.
var askCancel = func(ctx context.Context, cmd *cobra.Command, question string) (bool, error) {
	err := askYes(ctx, cmd, question)
	if _, ended := errors.AsType[*exitError](err); ended {
		return false, err
	}
	return err == nil, nil
}

// waitInterruptible runs wait until it ends or times out, or until a signal ends ctx. It returns this signal. ctx is that
// of commandContext: it sees Ctrl-C and SIGTERM from the start of the command, so a signal from before the wait counts.
func waitInterruptible(ctx context.Context, timeout time.Duration, wait func(context.Context) error) (os.Signal, error) {
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := wait(wctx)
	if err == nil {
		return nil, nil
	}
	return endedBy(ctx), err
}

// errTerminated is the error of a command that SIGTERM ends while an action goes on.
func errTerminated() error { return signalError(syscall.SIGTERM, "ended by SIGTERM") }

// follow waits until the runtime leaves a busy status. On Ctrl-C it asks to cancel an install or start. After the answer
// no, SIGTERM or a signal at that question, the action goes on in the background.
func follow(ctx context.Context, cmd *cobra.Command, c *apiclient.Client, node string, e *model.Engine, timeout time.Duration, p *progressPrinter) (*model.Engine, error) {
	last := e
	p.engine(*e)
	s, err := waitInterruptible(ctx, timeout, func(wctx context.Context) error {
		got, err := c.WaitEngine(wctx, node, e.ID, pollInterval, p.engine)
		if got != nil {
			last = got
		}
		return err
	})
	if s == nil {
		p.done()
		return last, err
	}
	next, stop := nextSignal(ctx) // before the next text
	defer stop()
	p.done()
	stderr := cmd.ErrOrStderr()
	what := "install"
	if last.Status == model.EngineStarting {
		what = "start"
	}
	var yes bool
	err = nil // the interrupted wait
	if s == syscall.SIGTERM {
		err = errTerminated()
	} else if slices.Contains(last.Actions, model.EngineActionCancel) {
		yes, err = askCancel(next, cmd, fmt.Sprintf("Cancel the %s of runtime %s? Downloads stay for the next try.", what, last.ID))
	}
	if !yes {
		say(stderr, "Runtime %s is still %s in the background. Follow it with: knoll runtime ls\n", last.ID, last.Status)
		return last, err
	}
	got, err := c.EngineAction(next, node, last.ID, model.EngineActionRequest{Action: model.EngineActionCancel})
	if err == nil {
		p.engine(*got)
		s, err = waitInterruptible(next, 3*time.Minute, func(wctx context.Context) (err error) {
			got, err = c.WaitEngine(wctx, node, last.ID, pollInterval, p.engine)
			return err
		})
		p.done()
	} else {
		got, s = last, endedBy(next)
	}
	if s != nil {
		say(stderr, "The cancel of runtime %s can go on in the background. See the runtime with: knoll runtime ls\n", last.ID)
		return last, signalError(s, "canceled")
	}
	if err == nil {
		sayln(stderr, "Canceled.")
	}
	return got, err
}

func runtimeActionCmd(action, short string, docker, builtin bool) *cobra.Command {
	var (
		endpoint    string
		cpus        int
		memory      string
		disk        int
		noWait      bool
		yes         bool
		waitTimeout time.Duration
	)
	verb := runtimeVerb(action)
	use := verb + " <docker|builtin>"
	args := cobra.ExactArgs(1)
	defaultID := model.EngineDocker
	switch action {
	case model.EngineActionRefresh:
		use = action + " [docker|builtin]"
		args = cobra.MaximumNArgs(1)
	case model.EngineActionCancel:
		use = action + " [builtin]"
		args = cobra.MaximumNArgs(1)
		defaultID = model.EngineBuiltin
	}
	cmd := &cobra.Command{
		Use:       use,
		Short:     short,
		Args:      args,
		ValidArgs: []string{model.EngineDocker, model.EngineBuiltin},
		RunE: func(cmd *cobra.Command, a []string) error {
			id := defaultID
			if len(a) == 1 {
				id = a[0]
			}
			if id != model.EngineDocker && id != model.EngineBuiltin {
				return fmt.Errorf("unknown runtime %q: use docker or builtin", id)
			}
			var err error
			req := model.EngineActionRequest{Action: action, Endpoint: endpoint}
			if req.Endpoint != "" && id != model.EngineDocker {
				return errors.New("--endpoint applies to the docker runtime only")
			}
			if req.Resources, err = engineResources(id, cpus, memory, disk); err != nil {
				return err
			}

			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			eff := apiclient.EffectOther
			if action == model.EngineActionRemove {
				eff = apiclient.EffectDestroy // of every den on it
			}
			n, err := c.ResolveNode(ctx, cli.node, eff)
			if err != nil {
				return err
			}
			if action == model.EngineActionRemove {
				if err := confirm(cmd, yes, fmt.Sprintf("Remove the %s runtime of node %s and all dens on it?", id, n.Name)); err != nil {
					return err
				}
			}
			e, err := c.EngineAction(ctx, apiclient.NodeRef(n), id, req)
			if err != nil {
				return err
			}
			if !noWait && apiclient.EngineBusy(e.Status) {
				p := newProgress(cmd)
				if e, err = follow(ctx, cmd, c, apiclient.NodeRef(n), e, waitTimeout, p); err != nil {
					return err
				}
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), e)
			}
			state := engineStatus(*e)
			if e.Default {
				state += ", default"
			}
			say(cmd.OutOrStdout(), "Runtime %s on node %s: %s\n", e.ID, n.Name, state)
			if e.Detail != "" {
				say(cmd.OutOrStdout(), "  %s\n", e.Detail)
			}
			printHelp(cmd.OutOrStdout(), e.Help)
			return nil
		},
	}
	f := cmd.Flags()
	if docker {
		f.StringVar(&endpoint, "endpoint", "", "docker: Docker endpoint to use, like DOCKER_HOST (unix:///path/docker.sock, tcp://host:2376)")
	}
	if builtin {
		f.IntVar(&cpus, "cpus", 0, "builtin on macOS: CPUs of the VM (default: the current size, else 4)")
		f.StringVar(&memory, "memory", "", "builtin on macOS: VM memory in MiB or with a unit: 2048, 4g")
		f.IntVar(&disk, "disk", 0, "builtin on macOS: VM disk size in GB")
	}
	if action == model.EngineActionRemove {
		f.BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	}
	f.BoolVar(&noWait, "no-wait", false, "return at once while the runtime installs or starts")
	f.DurationVar(&waitTimeout, "wait-timeout", 30*time.Minute, "how long to wait for the runtime")
	return cmd
}

// engineResources reads the --cpus, --memory and --disk flags of the builtin runtime.
func engineResources(id string, cpus int, memory string, disk int) (*model.EngineResources, error) {
	mem, err := parseMemoryMB(memory)
	if err != nil {
		return nil, err
	}
	if cpus < 0 || disk < 0 {
		return nil, errors.New("--cpus and --disk cannot be negative")
	}
	if cpus == 0 && mem == 0 && disk == 0 {
		return nil, nil
	}
	if id != model.EngineBuiltin {
		return nil, errors.New("--cpus, --memory and --disk apply to the builtin runtime only")
	}
	return &model.EngineResources{CPUs: cpus, MemoryMB: mem, DiskGB: disk}, nil
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

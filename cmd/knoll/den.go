package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// target resolves a den argument with the --node flag for a command with effect eff.
func target(ctx context.Context, c *apiclient.Client, ref string, eff apiclient.Effect) (*model.NodeSummary, *model.Den, error) {
	return c.FindDen(ctx, cli.node, ref, eff)
}

func denCommand() *cobra.Command {
	denCmd := &cobra.Command{
		Use:     "den",
		Aliases: []string{"dens", "b"},
		Short:   "Create, use and remove dens",
	}
	addClientFlags(denCmd, true)
	denCmd.AddCommand(
		denLsCmd(), denCreateCmd(), denCloneCmd(), denExportCmd(), denImportCmd(), denRmCmd(), denStartCmd(), denStopCmd(), denRestartCmd(), denSetCmd(),
		denExecCmd(), denShellCmd(), denCpCmd(), denScreenshotCmd(), denInputCmd(), denRecordCmd(), denLogsCmd(), denTagCmd(), denStatsCmd(), denActivityCmd(),
	)
	denCmd.AddCommand(denForwardCmd(), denExposeCmd(), denForwardsCmd(), denPortsCmd(), denSecretsCmd(), denSecretCmd())
	for _, sub := range denCmd.Commands() {
		withRuntimeHint(sub)
	}
	return denCmd
}

// withRuntimeHint adds the next step to the 503 a node without a ready runtime answers.
func withRuntimeHint(cmd *cobra.Command) {
	run := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return runtimeHint(run(cmd, args))
	}
}

func runtimeHint(err error) error {
	if !apiclient.IsUnavailable(err) || !strings.Contains(strings.ToLower(err.Error()), "runtime") {
		return err
	}
	return withHint(err, "Set one up: run `knoll runtime ls%s`, then `knoll node prepare --runtime docker%s` or `knoll node prepare --runtime builtin%s`",
		nodeFlag(), nodeFlag(), nodeFlag())
}

func denLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the dens of every node (--node: of one node)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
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
			list, err := c.AllDens(ctx, ref)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if cli.json {
				list.Missing = nil // they are in errors too
				return printJSON(out, list)
			}
			for _, e := range list.Errors {
				if e.Profile != "" { // NodeName is "profile work" or "team Ops of profile work"
					say(cmd.ErrOrStderr(), "%s: %s\n", e.NodeName, e.Error)
					continue
				}
				say(cmd.ErrOrStderr(), "node %s (%s): %s\n", e.NodeName, e.NodeRef, e.Error)
			}
			lost, err := lostLinksOf(ctx, c, list.Dens)
			if err != nil {
				say(cmd.ErrOrStderr(), "Knoll cannot look for lost links: %v\n", err)
			}
			tw := newTable(out)
			tw.row("ID\tNAME\tNODE\tTEAM\tSTATE\tKIND\tRUNTIME\tAGE")
			var notes []string // the long text of dens in another engine, one time each
			for _, e := range list.Dens {
				b := e.Den
				state := string(b.State)
				if b.EngineOther {
					state += ": in another engine"
					if !slices.Contains(notes, b.Error) {
						notes = append(notes, b.Error)
					}
				} else if b.Error != "" {
					state += ": " + b.Error
				}
				tw.row("%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s", b.ID, b.Name, dash(e.NodeName), entryTeam(e, lost), state, b.Kind, dash(b.Engine), age(b.CreatedAt))
			}
			if err := tw.flush(); err != nil {
				return err
			}
			for _, note := range notes {
				say(cmd.ErrOrStderr(), "in another engine: %s\n", note)
			}
			return nil
		},
	}
}

// localLink is the node link of a den that the list has only from this machine, "" for a local den.
func localLink(e model.DenEntry) string {
	if e.TeamName != "" || e.Via != "local" {
		return ""
	}
	return e.Den.Labels[backend.LabelLink]
}

// lostLinksOf gets the lost links of this machine, when a den of the list can belong to one.
func lostLinksOf(ctx context.Context, c *apiclient.Client, dens []model.DenEntry) ([]model.LostLink, error) {
	if !slices.ContainsFunc(dens, func(e model.DenEntry) bool { return localLink(e) != "" }) {
		return nil, nil
	}
	return lostLinks(ctx, c, "")
}

// entryTeam is the TEAM column: the team, "lost link" for a den whose link config.json does not have, or
// "local" for another den that comes only from this machine.
func entryTeam(e model.DenEntry, lost []model.LostLink) string {
	if e.TeamName != "" {
		return e.TeamName
	}
	if link := localLink(e); link != "" && slices.ContainsFunc(lost, func(l model.LostLink) bool { return l.ID == link }) {
		return "lost link"
	}
	if e.Via == "local" {
		return "local"
	}
	return dash(e.TeamID)
}

var memoryPattern = regexp.MustCompile(`^(\d+(?:\.\d+)?)\s*([kmgt]?)(?:i?b)?$`)

// parseMemoryMB reads "512", "512m", "2g" or "2GiB" as MiB. A bare number is MiB.
func parseMemoryMB(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	m := memoryPattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(s)))
	if m == nil {
		return 0, fmt.Errorf("memory %q: use MiB (512) or a unit (512m, 2g)", s)
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, fmt.Errorf("memory %q: %w", s, err)
	}
	switch m[2] {
	case "k":
		v /= 1024
	case "g":
		v *= 1024
	case "t":
		v *= 1024 * 1024
	}
	if v < 1 {
		return 0, fmt.Errorf("memory %q is less than 1 MiB", s)
	}
	return int(v), nil
}

func parseDisplay(s string) (*model.Display, error) {
	if s == "" {
		return nil, nil
	}
	w, h, ok := strings.Cut(strings.ToLower(s), "x")
	width, err1 := strconv.Atoi(w)
	height, err2 := strconv.Atoi(h)
	if !ok || err1 != nil || err2 != nil || width <= 0 || height <= 0 {
		return nil, fmt.Errorf("display %q: use WIDTHxHEIGHT, for example 1280x800", s)
	}
	return &model.Display{Width: width, Height: height}, nil
}

func parseKeyValues(kind string, pairs []string) (map[string]string, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(pairs))
	for _, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("%s %q: use KEY=VALUE", kind, p)
		}
		out[k] = v
	}
	return out, nil
}

func denCreateCmd() *cobra.Command {
	var (
		req         model.CreateDenRequest
		kind        string
		memory      string
		display     string
		env, labels []string
		secretEnv   []string
		secretFile  []string
		noWait      bool
		prepare     bool
		source      string
		waitTimeout time.Duration
		local       bool
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a den and wait until it runs",
		Long: `Create a den and wait until it runs.

A local den is in no team, and team secrets cannot attach to it. When this node is in a team and you
give no --local, --node, --team or --profile, the command asks where to make the den. For this
question, stdin and stderr must be terminals. Without the question, it writes a warning to stderr
before it makes a local den.

--team selects the team of the den, by the same rules as in knoll den import. When several nodes can
create, with or without --team, the command asks for the node. This question needs only stdin as a
terminal: when stderr is a file, the question goes to the file, and the command waits for the answer.
With --json, or when stdin is not a terminal, the command never asks. Then --team gives the den to this
machine if it can create in the team, else choose with --node.

A team needs a signed-in profile: when there is none, the command makes no den and shows the commands to
run.`,
		Example: `  knoll den create --kind shell --name dev --node laptop
  knoll den create --kind shell --name dev --team acme
  knoll den create --kind shell --name dev --local
  knoll den create --kind desktop --cpus 2 --memory 4g --display 1440x900
  knoll den create --kind desktop --runtime builtin --prepare --source release`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			req.Kind = model.DenKind(kind)
			if req.Kind != model.KindDesktop && req.Kind != model.KindShell {
				return fmt.Errorf("--kind %q: use desktop or shell", kind)
			}
			if err := checkEngine(req.Engine); err != nil {
				return err
			}
			switch source {
			case "", model.ImageSourceRelease, model.ImageSourceBuild:
			default:
				return fmt.Errorf("--source %q: use release or build", source)
			}
			if source != "" && !prepare {
				return errors.New("--source works with --prepare")
			}
			switch req.Isolation {
			case "", model.RuntimeAuto, model.RuntimeRunc, model.RuntimeRunsc:
			default:
				return fmt.Errorf("--isolation %q: use auto, runc or runsc", req.Isolation)
			}
			var err error
			if req.Resources.MemoryMB, err = parseMemoryMB(memory); err != nil {
				return err
			}
			if req.Display, err = parseDisplay(display); err != nil {
				return err
			}
			if req.Env, err = parseKeyValues("--env", env); err != nil {
				return err
			}
			if req.Secrets, err = parseSecretRefs(secretEnv, secretFile); err != nil {
				return err
			}
			if req.Labels, err = parseKeyValues("--label", labels); err != nil {
				return err
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			t, err := placeTarget(ctx, local)
			if err != nil {
				return err
			}
			c := t.Client
			// The question for one of several nodes needs only stdin as a terminal, as in the versions before --local.
			pl := &placer{placeWords: createWords, cmd: cmd, t: t, goos: runtime.GOOS, ask: !cli.json && inputTTY(cmd)}
			n, err := pl.node(ctx, local)
			if err != nil {
				return err
			}
			b, err := c.CreateDen(ctx, apiclient.NodeRef(n), req)
			if kind, engine, ok := apiclient.IsImageMissing(err); ok {
				if !prepare {
					return missingImageError(ctx, c, n, kind, engine)
				}
				if !cli.json {
					say(cmd.ErrOrStderr(), "Preparing the %s image on runtime %s of node %s first...\n", kind, engine, n.Name)
				}
				preq := model.PrepareRequest{Images: []model.DenKind{kind}, Source: source}
				if engine != n.DefaultEngine {
					preq.Engine = &model.PrepareEngine{ID: engine}
				}
				jobs, perr := queuePrepare(ctx, cmd, c, n, preq, true, nodePrepareLine(n, kind, engine, ""))
				if perr != nil {
					return perr
				}
				jobs, detached, perr := followJobs(ctx, cmd, c, n, jobs, time.Hour)
				switch {
				case detached && perr == nil:
					perr = errors.New("the jobs go on")
				case perr == nil:
					perr = jobsError(jobs)
				}
				if perr != nil {
					return fmt.Errorf("den not created: the %s image is not ready: %w", kind, perr)
				}
				b, err = c.CreateDen(ctx, apiclient.NodeRef(n), req)
			}
			if err != nil {
				return err
			}
			wait := !noWait && b.State == model.StateCreating
			if !cli.json && (wait || n.TeamID != "") { // a team den always says its team and relay
				say(cmd.ErrOrStderr(), "Creating den %s (%s) on %s...\n", b.Name, b.ID, pl.place(n))
			}
			if wait {
				wctx, wcancel := context.WithTimeout(ctx, waitTimeout)
				defer wcancel()
				if b, err = c.WaitDen(wctx, apiclient.NodeRef(n), b.ID, time.Second); err != nil {
					return err
				}
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), b)
			}
			say(cmd.OutOrStdout(), "Den %s (%s) on node %s is %s: %s.\n", b.Name, b.ID, n.Name, b.State, formatResources(b.Resources))
			if b.DeleteOnStop {
				say(cmd.OutOrStdout(), "It is deleted when it stops (--rm). Keep it: knoll den set %s --rm=false\n", model.CommandArg(b.Name, b.ID))
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&kind, "kind", string(model.KindDesktop), "desktop (XFCE desktop over VNC) or shell (no display)")
	f.StringVar(&req.Name, "name", "", "name, [a-z0-9-]{1,40}, unique on the node (default: generated)")
	f.StringVar(&req.Engine, "runtime", "", "docker or builtin (default: the default runtime of the node)")
	f.StringVar(&req.Isolation, "isolation", "", "auto, runsc (gVisor) or runc (default: the node setting)")
	f.BoolVar(&prepare, "prepare", false, "when the den image is missing on the runtime, prepare it first, with progress")
	f.StringVar(&source, "source", "", "with --prepare: release (download) or build (build on the node); default: the image_source setting of the node")
	f.StringVar(&req.Image, "image", "", "container image (default: the Knoll image of the kind)")
	f.Float64Var(&req.Resources.CPUs, "cpus", 0, "CPU limit, for example 1.5 (default: desktop 2, shell 1, at most the node CPUs)")
	f.StringVar(&memory, "memory", "", "memory limit in MiB or with a unit: 2048, 512m, 4g (default: desktop 4g, shell 2g)")
	f.StringVar(&display, "display", "", "desktop size WIDTHxHEIGHT (default 1280x800)")
	f.StringArrayVarP(&env, "env", "e", nil, "environment variable KEY=VALUE (repeatable)")
	f.StringArrayVar(&labels, "label", nil, "label KEY=VALUE (repeatable)")
	addSecretRefFlags(cmd, &secretEnv, &secretFile)
	f.BoolVar(&req.DeleteOnStop, "rm", false, "delete the den when it stops: a stop, the end of its main process, a stop by the runtime or a failed start (restart keeps it)")
	f.BoolVar(&noWait, "no-wait", false, "return at once, while the den is still creating")
	f.DurationVar(&waitTimeout, "wait-timeout", 15*time.Minute, "how long to wait for the den to run")
	f.BoolVar(&local, "local", false, localUsage)
	return cmd
}

// formatResources shows the limits of a den, for example "2 CPUs, 4 GB memory".
func formatResources(r model.Resources) string {
	cpus := "no CPU limit"
	if r.CPUs > 0 {
		cpus = strconv.FormatFloat(r.CPUs, 'f', -1, 64) + " CPUs"
		if r.CPUs == 1 {
			cpus = "1 CPU"
		}
	}
	mem := "no memory limit"
	switch {
	case r.MemoryMB >= 1024:
		mem = strconv.FormatFloat(float64(r.MemoryMB)/1024, 'f', 1, 64)
		mem = strings.TrimSuffix(mem, ".0") + " GB memory"
	case r.MemoryMB > 0:
		mem = strconv.Itoa(r.MemoryMB) + " MB memory"
	}
	return cpus + ", " + mem
}

// denAction is a command that does one thing to each den it gets: rm, start,
// stop or restart.
type denAction struct {
	verb   string // for "could not <verb> a, b"
	effect apiclient.Effect
	call   func(c *apiclient.Client, ctx context.Context, node string, b *model.Den) (*model.Den, error)
	line   func(b *model.Den) string // the output line of a den that call returned

	// question is what to ask before the first call; nil or "" asks nothing.
	question func(dens []*model.Den) string
	yes      bool // do not ask
	// recheck runs directly before call when time went by since the command read
	// the den: it asked, or it handled another den. An error is a failure of the
	// den. With yes it does not run.
	recheck func(c *apiclient.Client, ctx context.Context, node string, b *model.Den) error

	// rm prints no JSON, and names a failed den on stderr also when it gets only one name.
	rm bool
}

// runDenAction resolves every ref, asks at most once, then does a to each den
// in argument order. It goes on after a failure and names the refs that failed.
func runDenAction(cmd *cobra.Command, refs []string, a denAction) error {
	ctx, cancel := commandContext(cmd)
	defer cancel()
	// The number of arguments picks the form of the output and of the errors.
	one := len(refs) == 1
	fail := func(m *apiclient.DenMatch) {
		say(cmd.ErrOrStderr(), "%s: %v\n", m.Ref, m.Err)
	}
	done := []*model.Den{}
	printDone := func() error {
		switch {
		case !cli.json || a.rm:
		case !one:
			return printJSON(cmd.OutOrStdout(), done)
		case len(done) == 1:
			return printJSON(cmd.OutOrStdout(), done[0])
		}
		return nil
	}

	c, err := newClient(ctx)
	if err != nil {
		return errors.Join(err, printDone())
	}
	found := c.FindDens(ctx, cli.node, refs, a.effect)
	type key struct{ node, den string }
	seen := map[key]bool{}
	var todo []*apiclient.DenMatch // each den and each bad ref once
	var dens []*model.Den
	for i := range found {
		m := &found[i]
		k := key{den: m.Ref}
		if m.Err == nil {
			k = key{apiclient.NodeRef(m.Node), m.Den.ID}
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		todo = append(todo, m)
		switch {
		case m.Err == nil:
			dens = append(dens, m.Den)
		case one && !a.rm:
			return visibleError{m.Err}
		default:
			fail(m)
		}
	}
	stale := false // time went by since the command read the dens
	if len(dens) > 0 && a.question != nil && !a.yes {
		if q := a.question(dens); q != "" {
			if err := confirm(cmd, false, q); err != nil {
				return errors.Join(err, printDone())
			}
			stale = true
		}
	}

	var failed []string
	for _, m := range todo {
		if m.Err == nil {
			node, b := apiclient.NodeRef(m.Node), m.Den
			if stale && a.recheck != nil && !a.yes {
				m.Err = a.recheck(c, ctx, node, b)
			}
			stale = true
			if m.Err == nil {
				b, m.Err = a.call(c, ctx, node, b)
			}
			if m.Err == nil {
				done = append(done, b)
				if !cli.json {
					sayln(cmd.OutOrStdout(), a.line(b))
				}
				continue
			}
			if one && !a.rm {
				return visibleError{m.Err}
			}
			fail(m)
		}
		failed = append(failed, m.Ref)
	}
	if len(failed) > 0 {
		err = fmt.Errorf("could not %s %s", a.verb, visible(strings.Join(failed, ", ")))
	}
	return errors.Join(err, printDone())
}

// denLabel is "dev (4f1c2a9b7d3e)". Dens of two nodes can have the same name,
// so the id is there too.
func denLabel(b *model.Den) string { return label(b.Name) + " (" + label(b.ID) + ")" }

func denLabels(dens []*model.Den) string {
	labels := make([]string, len(dens))
	for i, b := range dens {
		labels[i] = denLabel(b)
	}
	return strings.Join(labels, ", ")
}

func denRmCmd() *cobra.Command {
	var yes, forget bool
	cmd := &cobra.Command{
		Use:     "rm <den>...",
		Aliases: []string{"remove", "delete"},
		Short:   "Remove dens and everything in them",
		Long: `Remove dens and everything in them. You cannot undo this.

On a terminal, the command asks once and names every den that it removes. --yes skips the question.
Without a terminal, the command removes the dens without a question, also without --yes.

When Knoll uses another engine than the one that has the container of a den, the command refuses and
deletes nothing. Select that engine again (knoll runtime ls shows its last endpoint). If that engine was
reset or removed, use --forget. It removes only the entry of the den in Knoll, with its ports and
entrances, and it deletes no files. Secret values stay in the den. If its engine is used again, the den
comes back as a den of this computer only, not in the team. --forget refuses a den that Knoll can delete.

When the runtime of a den does not answer, the command also refuses and deletes nothing. Try again when it
answers. If it does not come back, use --forget.`,
		Example: `  knoll den rm dev
  knoll den rm dev desk --yes
  knoll den rm --forget dev desk`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := denAction{
				verb:   "remove",
				effect: apiclient.EffectDestroy,
				call: func(c *apiclient.Client, ctx context.Context, node string, b *model.Den) (*model.Den, error) {
					return b, c.DeleteDen(ctx, node, b.ID)
				},
				line:     func(b *model.Den) string { return "Removed " + denLabel(b) },
				question: rmQuestion,
				// v0.3.1 had no question: scripts without a terminal keep working without --yes.
				yes: yes || !inputTTY(cmd),
				rm:  true,
			}
			if forget {
				a.call = func(c *apiclient.Client, ctx context.Context, node string, b *model.Den) (*model.Den, error) {
					return b, c.ForgetDen(ctx, node, b.ID)
				}
				a.line = func(b *model.Den) string { return "Removed " + denLabel(b) + " from Knoll only" }
				a.question = forgetQuestion
			}
			return runDenAction(cmd, args, a)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask before the command removes the dens")
	cmd.Flags().BoolVar(&forget, "forget", false, "remove dens whose engine is gone from Knoll only: delete no files")
	return cmd
}

func forgetQuestion(dens []*model.Den) string {
	if len(dens) == 1 {
		return fmt.Sprintf("Den %s: its files are not deleted, and secret values stay in the den. If its engine is used again, the den comes back "+
			"as a den of this computer only, not in the team. Remove it from Knoll only?", denLabels(dens))
	}
	return fmt.Sprintf("Dens %s: their files are not deleted, and secret values stay in the dens. If their engine is used again, the dens come back "+
		"as dens of this computer only, not in the team. Remove these %d dens from Knoll only?", denLabels(dens), len(dens))
}

func rmQuestion(dens []*model.Den) string {
	if len(dens) == 1 {
		return fmt.Sprintf("Remove den %s and everything in it?", denLabels(dens))
	}
	return fmt.Sprintf("Remove these %d dens and everything in them: %s?", len(dens), denLabels(dens))
}

// denCall is a client call that changes the state of one den.
type denCall func(c *apiclient.Client, ctx context.Context, node, id string) (*model.Den, error)

func (f denCall) onDen(c *apiclient.Client, ctx context.Context, node string, b *model.Den) (*model.Den, error) {
	return f(c, ctx, node, b.ID)
}

func stateLine(done string, b *model.Den) string {
	return fmt.Sprintf("%s %s: %s", done, denLabel(b), b.State)
}

func denStateCmd(verb, short, done string, eff apiclient.Effect, call denCall) *cobra.Command {
	return &cobra.Command{
		Use:   verb + " <den>...",
		Short: short,
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDenAction(cmd, args, denAction{
				verb:   verb,
				effect: eff,
				call:   call.onDen,
				line:   func(b *model.Den) string { return stateLine(done, b) },
			})
		},
	}
}

func denStartCmd() *cobra.Command {
	return denStateCmd("start", "Start stopped dens", "Started", apiclient.EffectOther, (*apiclient.Client).StartDen)
}

func denStopCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "stop <den>...",
		Short: "Stop running dens (files are kept; a den made with --rm is deleted)",
		Long: `Stop running dens. The files are kept, but a den made with --rm is deleted with its files.

When a den was made with --rm, the command asks once before it stops the first den. Without a
terminal, it needs --yes. If the answer is not yes, the command stops no den.`,
		Example: `  knoll den stop dev desk
  knoll den stop dev job --yes`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDenAction(cmd, args, denAction{
				verb:   "stop",
				effect: apiclient.EffectStop,
				call:   denCall((*apiclient.Client).StopDen).onDen,
				line: func(b *model.Den) string {
					if b.Deleted {
						return "Stopped and deleted " + denLabel(b)
					}
					return stateLine("Stopped", b)
				},
				question: stopQuestion,
				yes:      yes,
				recheck:  stillKept,
			})
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask before a stop deletes a den (--rm)")
	return cmd
}

// stillKept fails when a stop now deletes b and no question named b: someone
// can turn on DeleteOnStop after the command read the dens.
func stillKept(c *apiclient.Client, ctx context.Context, node string, b *model.Den) error {
	if b.DeleteOnStop {
		return nil // the question named it
	}
	now, err := c.Den(ctx, node, b.ID)
	if err != nil {
		return err
	}
	if now.DeleteOnStop {
		return errors.New("not stopped: a stop now deletes this den (--rm), and no question named it. Run the command again")
	}
	return nil
}

// stopQuestion names the dens that a stop deletes; "" when there is none.
func stopQuestion(dens []*model.Den) string {
	var temp []*model.Den
	for _, b := range dens {
		if b.DeleteOnStop {
			temp = append(temp, b)
		}
	}
	switch {
	case len(temp) == 0:
		return ""
	case len(dens) == 1:
		return fmt.Sprintf("Den %s is deleted when it stops (--rm), with its files. Stop and delete it?", label(temp[0].Name))
	case len(temp) == 1:
		return fmt.Sprintf("Den %s is deleted when it stops (--rm), with its files. Stop %d dens and delete 1 of them?", denLabel(temp[0]), len(dens))
	}
	return fmt.Sprintf("Dens %s are deleted when they stop (--rm), with their files. Stop %d dens and delete %d of them?", denLabels(temp), len(dens), len(temp))
}

func denRestartCmd() *cobra.Command {
	return denStateCmd("restart", "Stop dens and start them again (a den made with --rm stays)", "Restarted", apiclient.EffectStop, (*apiclient.Client).RestartDen)
}

func denSetCmd() *cobra.Command {
	var rm bool
	cmd := &cobra.Command{
		Use:   "set <den>",
		Short: "Change a setting of a den",
		Example: `  knoll den set dev --rm=false   # keep the den when it stops, also a den in the state error
  knoll den set dev --rm         # delete it when it stops (it must run)`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !cmd.Flags().Changed("rm") {
				return errors.New("give a setting: --rm or --rm=false")
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			eff := apiclient.EffectOther
			if rm {
				eff = apiclient.EffectDestroy
			}
			n, b, err := target(ctx, c, args[0], eff)
			if err != nil {
				return err
			}
			if b, err = c.SetDeleteOnStop(ctx, apiclient.NodeRef(n), b.ID, rm); err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), b)
			}
			if b.DeleteOnStop {
				say(cmd.OutOrStdout(), "%s (%s) is deleted when it stops.\n", b.Name, b.ID)
			} else {
				say(cmd.OutOrStdout(), "%s (%s) stays when it stops.\n", b.Name, b.ID)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&rm, "rm", false, "delete the den when it stops (--rm=false: keep it)")
	return cmd
}

type execOptions struct {
	script  string
	stdin   bool
	workdir string
	user    string
	env     []string
	timeout int
}

// runExec runs one exec and writes its output. It returns the exit code for the process.
func runExec(ctx context.Context, c *apiclient.Client, ref string, argv []string, o execOptions, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if (len(argv) == 0) == (o.script == "") {
		return 0, errors.New("give a command after the den (knoll den exec <den> -- cmd args) or --sh 'script', not both")
	}
	env, err := parseKeyValues("--env", o.env)
	if err != nil {
		return 0, err
	}
	req := model.ExecRequest{Cmd: argv, Shell: o.script, Workdir: o.workdir, User: o.user, Env: env, TimeoutSec: o.timeout}
	if o.stdin {
		data, err := io.ReadAll(stdin)
		if err != nil {
			return 0, fmt.Errorf("read stdin: %w", err)
		}
		req.Stdin = string(data)
	}
	n, b, err := target(ctx, c, ref, apiclient.EffectSend)
	if err != nil {
		return 0, err
	}
	r, err := c.Exec(ctx, apiclient.NodeRef(n), b.ID, req)
	if err != nil {
		return 0, err
	}
	if cli.json {
		if err := printJSON(stdout, r); err != nil {
			return 0, err
		}
	} else {
		if _, err := io.WriteString(stdout, r.Stdout); err != nil {
			return 0, err
		}
		if _, err := io.WriteString(stderr, r.Stderr); err != nil {
			return 0, err
		}
	}
	if r.TimedOut {
		say(stderr, "knoll: command timed out after %d ms\n", r.DurationMS)
		return 124, nil
	}
	if r.ExitCode < 0 || r.ExitCode > 255 {
		return 1, nil
	}
	return r.ExitCode, nil
}

func denExecCmd() *cobra.Command {
	var o execOptions
	cmd := &cobra.Command{
		Use:   "exec <den> [-- command args...]",
		Short: "Run a command in a den; the exit code is passed through",
		Example: `  knoll den exec dev -- ls -la /home/knoll
  knoll den exec dev --sh 'cd /tmp && make test'
  echo hi | knoll den exec dev -i -- cat`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			code, err := runExec(ctx, c, args[0], args[1:], o, newInput(ctx, cmd), cmd.OutOrStdout(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if code != 0 {
				exit(code)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.script, "sh", "", "run this script with /bin/bash -lc instead of a command")
	f.BoolVarP(&o.stdin, "stdin", "i", false, "send this process's standard input to the command")
	f.StringVarP(&o.workdir, "workdir", "w", "", "working directory in the den")
	f.StringVarP(&o.user, "user", "u", "", "user to run as (default knoll)")
	f.StringArrayVarP(&o.env, "env", "e", nil, "environment variable KEY=VALUE (repeatable)")
	f.IntVar(&o.timeout, "timeout", 0, "kill the command after this many seconds (default: the node default)")
	return cmd
}

func denShellCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "shell <den>",
		Short: "Open an interactive shell (bash -l as user knoll) in a den",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, b, err := target(ctx, c, args[0], apiclient.EffectSend)
			if err != nil {
				return err
			}
			return runShell(ctx, c, apiclient.NodeRef(n), b.ID)
		},
	}
}

func runShell(ctx context.Context, c *apiclient.Client, node, id string) error {
	inFd := int(os.Stdin.Fd())
	outFd := int(os.Stdout.Fd())
	interactive := term.IsTerminal(inFd)
	cols, rows := 80, 24
	if w, h, err := term.GetSize(outFd); err == nil && w > 0 && h > 0 {
		cols, rows = w, h
	}
	t, err := c.Terminal(ctx, node, id, cols, rows)
	if err != nil {
		return err
	}
	defer t.Close()
	if interactive {
		old, err := term.MakeRaw(inFd)
		if err != nil {
			return fmt.Errorf("raw terminal: %w", err)
		}
		defer func() { _ = term.Restore(inFd, old) }()
	}

	// The PTY sends its first size to the shell only on a resize on some runtimes.
	_ = t.Resize(cols, rows)

	done := make(chan struct{})
	defer close(done)
	out := &activityWriter{w: os.Stdout}
	out.touch()
	go func() {
		if _, err := io.Copy(t, os.Stdin); err == nil && !interactive {
			sendEOFWhenIdle(t, out, done)
		}
	}()
	// Polling works on every OS; SIGWINCH does not exist on Windows.
	go func() {
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				w, h, err := term.GetSize(outFd)
				if err != nil || w <= 0 || h <= 0 || (w == cols && h == rows) {
					continue
				}
				cols, rows = w, h
				if t.Resize(w, h) != nil {
					return
				}
			}
		}
	}()

	_, err = io.Copy(out, t)
	if err != nil && ctx.Err() != nil {
		return nil
	}
	return err
}

// activityWriter records when output last arrived.
type activityWriter struct {
	w    io.Writer
	last atomic.Int64
}

func (a *activityWriter) touch() { a.last.Store(time.Now().UnixNano()) }

func (a *activityWriter) idle() time.Duration {
	return time.Since(time.Unix(0, a.last.Load()))
}

func (a *activityWriter) Write(p []byte) (int, error) {
	a.touch()
	return a.w.Write(p)
}

// sendEOFWhenIdle ends piped input with Ctrl-D once the shell output is quiet.
// A Ctrl-D sent before bash shows its prompt is lost, so it waits for quiet
// output and sends again after each later quiet period until the session ends.
func sendEOFWhenIdle(w io.Writer, out *activityWriter, done <-chan struct{}) {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	quiet := 500 * time.Millisecond
	var sentAt time.Time
	for {
		select {
		case <-done:
			return
		case <-tick.C:
		}
		if out.idle() < quiet || (!sentAt.IsZero() && time.Since(sentAt) < 2*time.Second) {
			continue
		}
		if _, err := w.Write([]byte{4}); err != nil {
			return
		}
		sentAt = time.Now()
	}
}

func denScreenshotCmd() *cobra.Command {
	var out, remote string
	cmd := &cobra.Command{
		Use:   "screenshot <den>",
		Short: "Save a PNG screenshot of a desktop den (--remote: on the node)",
		Example: `  knoll den screenshot dev -o dev.png
  knoll den screenshot dev --remote /data/shots`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("remote") {
				if remote == "" {
					return errors.New("--remote needs a folder on the node")
				}
				if out != "" {
					return errors.New("use -o or --remote, not both")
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
			if remote != "" {
				saved, err := c.SaveScreenshot(ctx, apiclient.NodeRef(n), b.ID, model.ScreenshotSaveRequest{Dir: remote})
				if err != nil {
					return folderError(ctx, c, n, remote, err)
				}
				if cli.json {
					return printJSON(cmd.OutOrStdout(), saved)
				}
				say(cmd.OutOrStdout(), "Saved on node %s: %s\n", n.Name, saved.Path)
				return nil
			}
			data, err := c.Screenshot(ctx, apiclient.NodeRef(n), b.ID)
			if err != nil {
				return err
			}
			if out == "-" {
				_, err := cmd.OutOrStdout().Write(data)
				return err
			}
			if out == "" {
				out = b.Name + ".png"
			}
			if _, err := writeFileAtomic(out, bytes.NewReader(data), 0o644); err != nil {
				return err
			}
			cfg, err := png.DecodeConfig(bytes.NewReader(data))
			if err != nil {
				return fmt.Errorf("screenshot saved to %s but is not a valid PNG: %w", out, err)
			}
			// A node before 0.2.15 answers 404; the screenshot is saved anyway.
			path, _ := filepath.Abs(out)
			_ = c.ReportActivity(ctx, apiclient.NodeRef(n), b.ID, model.ActivityReport{Action: "screenshot.local", Target: path,
				Details: map[string]any{"path": path, "bytes": len(data)}})
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]any{"path": out, "width": cfg.Width, "height": cfg.Height, "bytes": len(data)})
			}
			say(cmd.OutOrStdout(), "Saved %s (%dx%d)\n", out, cfg.Width, cfg.Height)
			return nil
		},
	}
	cmd.Flags().StringVarP(&out, "output", "o", "", "output file, - for standard output (default <den name>.png)")
	cmd.Flags().StringVar(&remote, "remote", "", "save the PNG on the node, in this folder (it must be inside the node's record folders)")
	return cmd
}

func denLogsCmd() *cobra.Command {
	var tail int
	cmd := &cobra.Command{
		Use:   "logs <den>",
		Short: "Print the container logs of a den",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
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
			logs, err := c.Logs(ctx, apiclient.NodeRef(n), b.ID, tail)
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.OutOrStdout(), logs)
			return err
		},
	}
	cmd.Flags().IntVar(&tail, "tail", 200, "number of lines from the end")
	return cmd
}

// tagFlags edit a tag list: positional tags replace it, --add and --remove change it.
type tagFlags struct {
	add, remove []string
	clear       bool
}

func (f *tagFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringSliceVar(&f.add, "add", nil, "add these tags (comma separated or repeated)")
	cmd.Flags().StringSliceVar(&f.remove, "remove", nil, "remove these tags")
	cmd.Flags().BoolVar(&f.clear, "clear", false, "remove every tag")
}

// apply returns the new tags and whether anything was asked to change.
func (f *tagFlags) apply(current, set []string) ([]string, bool) {
	if len(set) == 0 && len(f.add) == 0 && len(f.remove) == 0 && !f.clear {
		return current, false
	}
	out := []string{}
	if len(set) == 0 && !f.clear {
		out = append(out, current...)
	}
	for _, t := range append(set, f.add...) {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	out = slices.DeleteFunc(out, func(t string) bool { return slices.Contains(f.remove, t) })
	return out, true
}

func denTagCmd() *cobra.Command {
	var tf tagFlags
	cmd := &cobra.Command{
		Use:   "tag <den> [tag...]",
		Short: "Show or set the tags of a den (on a relay); permission rules match den-tag:<tag>",
		Example: `  knoll den tag dev                 # show the tags
  knoll den tag dev prod gpu        # set exactly these tags
  knoll den tag dev --add prod --remove test`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			t, err := newTarget(ctx)
			if err != nil {
				return err
			}
			eff := apiclient.EffectOther
			if _, changes := tf.apply(nil, args[1:]); changes {
				eff = apiclient.EffectSend
			}
			n, b, err := target(ctx, t.Client, args[0], eff)
			if err != nil {
				return err
			}
			tags, changed := tf.apply(b.Tags, args[1:])
			if changed {
				rc, err := t.RelayFor(n)
				if err != nil {
					return err
				}
				if b, err = rc.UpdateDenTags(ctx, n.ID, b.ID, tags); err != nil {
					return err
				}
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), emptyIfNil(b.Tags))
			}
			say(cmd.OutOrStdout(), "%s: %s\n", b.Name, dash(strings.Join(b.Tags, ", ")))
			return nil
		},
	}
	tf.register(cmd)
	return cmd
}

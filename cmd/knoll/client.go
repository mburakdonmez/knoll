package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/buildinfo"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

// clientFlags are the connection flags of the client commands.
type clientFlags struct {
	url     string
	token   string
	home    string
	node    string
	profile string // global --profile
	team    string // global --team
	json    bool
}

var cli clientFlags

// exit ends the process with a code; tests replace it.
var exit = os.Exit

func init() {
	addGlobalFlags(rootCmd)
	rootCmd.AddCommand(clientCommands()...)
}

// clientCommands builds the client command trees. Tests build fresh ones.
func clientCommands() []*cobra.Command {
	return []*cobra.Command{
		denCommand(), nodeCommand(), statsCommand(), runtimeCommand(), imageCommand(), jobCommand(), mcpCommand(),
		loginCommand(), logoutCommand(), profileCommand(), loginTokenCommand(),
		teamCommand(), memberCommand(), inviteCommand(), groupCommand(), ruleCommand(), secretCommand(),
		tokenCommand(), sessionCommand(), linkCommand(), pairCommand(), billingCommand(), adminCommand(), relayCommand(), upgradeCommand(), connectCmd(),
	}
}

// addGlobalFlags adds --profile and --team to the root command.
func addGlobalFlags(root *cobra.Command) {
	pf := root.PersistentFlags()
	pf.StringVar(&cli.profile, "profile", "", "profile to use (env KNOLL_PROFILE, default: the current profile)")
	pf.StringVar(&cli.team, "team", "", "team id or slug; for nodes, dens and links also its name (default: the team of the profile)")
}

func addClientFlags(cmd *cobra.Command, withJSON bool) {
	pf := cmd.PersistentFlags()
	pf.StringVar(&cli.url, "url", "", "hub or relay base URL (default: the local `knoll serve`, else the profile's relay)")
	pf.StringVar(&cli.token, "token", "", "bearer token for --url: local token, session or API token (env KNOLL_TOKEN)")
	pf.StringVar(&cli.home, "home", "", "Knoll home directory (env KNOLL_HOME, default ~/.knoll)")
	pf.StringVar(&cli.node, "node", "", "node ref, id or name (default: the local node, or the only node)")
	if withJSON {
		pf.BoolVar(&cli.json, "json", false, "print JSON")
	}
}

// addAccountFlags are the flags of commands that talk to a relay account.
func addAccountFlags(cmd *cobra.Command) {
	pf := cmd.PersistentFlags()
	pf.StringVar(&cli.url, "url", "", "relay base URL, used with --token instead of a profile")
	pf.StringVar(&cli.token, "token", "", "session or API token for --url (env KNOLL_TOKEN)")
	pf.StringVar(&cli.home, "home", "", "Knoll home directory (env KNOLL_HOME, default ~/.knoll)")
	pf.BoolVar(&cli.json, "json", false, "print JSON")
}

func homePath() (string, error) {
	if cli.home != "" {
		return cli.home, nil
	}
	return apiclient.DefaultHome()
}

func profileName() string {
	if cli.profile != "" {
		return cli.profile
	}
	return os.Getenv("KNOLL_PROFILE")
}

func options() (apiclient.Options, error) {
	home, err := homePath()
	if err != nil {
		return apiclient.Options{}, err
	}
	token := cli.token
	if token == "" {
		token = os.Getenv("KNOLL_TOKEN")
	}
	return apiclient.Options{URL: cli.url, Token: token, Home: home, Profile: profileName(), Team: cli.team}, nil
}

// newTarget resolves where commands go: --url, else the local hub, else the profile's relay.
func newTarget(ctx context.Context) (*apiclient.Target, error) {
	o, err := options()
	if err != nil {
		return nil, err
	}
	return apiclient.Resolve(ctx, o)
}

// newClient returns the client of node and den calls.
func newClient(ctx context.Context) (*apiclient.Client, error) {
	t, err := newTarget(ctx)
	if err != nil {
		return nil, err
	}
	return t.Client, nil
}

// relayClient returns the client of account and team calls. It never uses the local hub.
func relayClient(ctx context.Context) (*apiclient.Client, *apiclient.Target, error) {
	o, err := options()
	if err != nil {
		return nil, nil, err
	}
	o.NoLocal = true
	t, err := apiclient.Resolve(ctx, o)
	if errors.Is(err, apiclient.ErrNoTarget) {
		return nil, nil, profiles.ErrNoProfile
	}
	if err != nil {
		return nil, nil, err
	}
	c, err := t.Relay()
	return c, t, err
}

// teamClient returns the relay client and the team id or slug of team paths.
func teamClient(ctx context.Context) (*apiclient.Client, string, error) {
	c, _, err := relayClient(ctx)
	if err != nil {
		return nil, "", err
	}
	team, err := apiclient.TeamRef(ctx, c)
	return c, team, err
}

// commandContext ends on Ctrl-C or SIGTERM. The warnings of den and node lookups go to stderr.
func commandContext(cmd *cobra.Command) (context.Context, context.CancelFunc) {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = apiclient.WithWarnings(ctx, func(msg string) { say(cmd.ErrOrStderr(), "%s\n", msg) })
	return signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
}

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func age(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	if d < 0 {
		return "in " + duration(-d)
	}
	return duration(d)
}

func duration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// inputIsTerminal reports whether the command reads from a terminal.
func inputIsTerminal(cmd *cobra.Command) bool {
	f, ok := cmd.InOrStdin().(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// readSecret reads env first, else prompts without echo on a terminal, else reads one line of stdin.
func readSecret(cmd *cobra.Command, env, prompt string) (string, error) {
	if v := os.Getenv(env); v != "" {
		return v, nil
	}
	if !inputIsTerminal(cmd) {
		return readLine(cmd)
	}
	fmt.Fprint(cmd.ErrOrStderr(), prompt)
	b, err := term.ReadPassword(int(cmd.InOrStdin().(*os.File).Fd()))
	sayln(cmd.ErrOrStderr())
	if err != nil {
		return "", fmt.Errorf("read password: %w", err)
	}
	return string(b), nil
}

// lineReaders keeps one buffered reader per input so several prompts share it.
var lineReaders = map[io.Reader]*bufio.Reader{}

func lineReader(cmd *cobra.Command) *bufio.Reader {
	in := cmd.InOrStdin()
	r, ok := lineReaders[in]
	if !ok {
		r = bufio.NewReader(in)
		lineReaders[in] = r
	}
	return r
}

func readLine(cmd *cobra.Command) (string, error) {
	return readLineFrom(lineReader(cmd))
}

type answer struct {
	line string
	err  error
}

// startLine is readLine in the background: Ctrl-C does not stop a read.
func startLine(cmd *cobra.Command) <-chan answer {
	r, got := lineReader(cmd), make(chan answer, 1)
	go func() {
		line, err := readLineFrom(r)
		got <- answer{line, err}
	}()
	return got
}

// readLineContext is readLine that ends with ctx.
func readLineContext(ctx context.Context, cmd *cobra.Command) (string, error) {
	select {
	case a := <-startLine(cmd):
		return a.line, a.err
	case <-ctx.Done():
		sayln(cmd.ErrOrStderr())
		return "", errors.New("canceled")
	}
}

func readLineFrom(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if err != nil && line == "" {
		return "", errors.New("no input on stdin")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// prompt asks for a value on a terminal; without one it fails with the flag to use.
func prompt(cmd *cobra.Command, question, flag string) (string, error) {
	if !inputIsTerminal(cmd) {
		return "", fmt.Errorf("%s is required", flag)
	}
	fmt.Fprint(cmd.ErrOrStderr(), question)
	return readLine(cmd)
}

// readAnswer is readLine that also ends on a Ctrl-C or SIGTERM that comes after
// its start. It does not use the context of the command: an earlier Ctrl-C can
// be the reason for the question (askCancel), and it ended that context.
func readAnswer(cmd *cobra.Command) (string, error) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	got := startLine(cmd)
	select {
	case a := <-got:
		return a.line, a.err
	case <-sig:
	}
	select {
	case a := <-got: // the answer came first
		return a.line, a.err
	default:
		sayln(cmd.ErrOrStderr())
		return "", errors.New("canceled")
	}
}

// confirm asks before a destructive action. The question is one line. --yes skips it; without a terminal it is required.
func confirm(cmd *cobra.Command, yes bool, question string) error {
	if yes {
		return nil
	}
	if !inputTTY(cmd) {
		return errors.New("add --yes to confirm: " + question)
	}
	say(cmd.ErrOrStderr(), "%s [y/N] ", question)
	a, err := readAnswer(cmd)
	if err != nil {
		return err
	}
	if a = strings.ToLower(strings.TrimSpace(a)); a != "y" && a != "yes" {
		return errors.New("canceled")
	}
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func clientName() string {
	host, _ := os.Hostname()
	return "cli: knoll " + buildinfo.Version + " on " + host
}

// emptyIfNil makes JSON lists print as [] instead of null.
func emptyIfNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func limit(n int) string {
	if n == 0 {
		return "∞"
	}
	return fmt.Sprint(n)
}

// used is "n/max" when the relay has plans on, else the plain count.
func used(n, max int, p model.TeamPlan) string {
	if !p.On() {
		return fmt.Sprint(n)
	}
	return fmt.Sprintf("%d/%s", n, limit(max))
}

func roleOK(r string) (model.Role, error) {
	switch model.Role(r) {
	case model.RoleOwner, model.RoleManager, model.RoleMember, model.RoleViewer:
		return model.Role(r), nil
	}
	return "", fmt.Errorf("role %q: use owner, manager, member or viewer", r)
}

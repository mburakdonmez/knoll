package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/mburakdonmez/knoll/internal/buildinfo"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/roothelper"
	"github.com/mburakdonmez/knoll/internal/update"
)

func init() {
	c := &cobra.Command{
		Use:   "root-helper",
		Short: "The Knoll root helper: root access without a password after one setup",
		Long: `The root helper is a small service that runs as root (LocalSystem on Windows) and does a
closed list of operations for Knoll: install a signed Knoll release, restart Knoll services, and
the root steps of the built-in engine and of gVisor. Knoll itself stays unprivileged.

Set it up once with ` + "`knoll root-helper setup`" + `: sudo, polkit, the macOS administrator dialog or
UAC asks for a password one time. After that, Knoll never asks again.`,
	}
	setup := &cobra.Command{
		Use:   "setup",
		Short: "Set up the root helper for this user (asks for a password once)",
		Args:  cobra.NoArgs,
		RunE:  runRootHelperSetup,
	}
	setup.Flags().StringArray("binary", nil, "also let the helper replace this knoll binary (a system install)")
	setup.Flags().StringArray("env", nil, "KEY=VALUE for the service (tests)")
	addPathFlags(setup)
	for _, f := range []string{"env", "config", "socket", "exe", "service"} {
		setup.Flags().MarkHidden(f) // a test helper next to the real one
	}
	status := &cobra.Command{
		Use:   "status",
		Short: "Show whether the root helper answers this user",
		Args:  cobra.NoArgs,
		RunE:  runRootHelperStatus,
	}
	status.Flags().Bool("json", false, "print JSON")
	serve := &cobra.Command{
		Use:    "serve",
		Short:  "Run the root helper (started by systemd, launchd or the Windows service manager)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE:   runRootHelperServe,
	}
	serve.Flags().String("config", roothelper.DefaultPaths().Config, "the root-owned config of the helper")
	install := &cobra.Command{
		Use:    "install",
		Short:  "Install the root helper as root (knoll root-helper setup runs this with sudo, pkexec or UAC)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE:   runRootHelperInstall,
	}
	f := install.Flags()
	f.String("user", "", "the uid (Windows: SID) that may call the helper")
	f.String("name", "", "the name of that user")
	f.StringArray("binary", nil, "a knoll binary that the helper may replace")
	f.StringArray("unit", nil, "a system service that the helper may restart")
	f.StringArray("env", nil, "KEY=VALUE for the service (tests)")
	f.Bool("refresh", false, "copy this knoll into an existing helper and restart it")
	addPathFlags(install)
	uninstall := &cobra.Command{
		Use:    "uninstall",
		Short:  "Remove the root helper (as root)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return roothelper.Uninstall(cmd.Context(), helperPaths(cmd))
		},
	}
	addPathFlags(uninstall)
	c.AddCommand(setup, status, serve, install, uninstall)
	rootCmd.AddCommand(c)
}

func addPathFlags(c *cobra.Command) {
	d := roothelper.DefaultPaths()
	f := c.Flags()
	f.String("config", d.Config, "the config of the helper")
	f.String("socket", d.Socket, "the socket (pipe) of the helper")
	f.String("exe", d.Exe, "where the helper binary goes")
	f.String("service", d.Service, "the systemd unit, launchd label or Windows service of the helper")
}

func helperPaths(cmd *cobra.Command) roothelper.Paths {
	f := cmd.Flags()
	var p roothelper.Paths
	p.Config, _ = f.GetString("config")
	p.Socket, _ = f.GetString("socket")
	p.Exe, _ = f.GetString("exe")
	p.Service, _ = f.GetString("service")
	return p
}

// rootHandlers are the operations of this build of the helper.
func rootHandlers() roothelper.Handlers {
	h := roothelper.Handlers{}
	update.RootOps{}.Add(h)
	engine.RootOps{}.Add(h)
	return h
}

func runRootHelperServe(cmd *cobra.Command, _ []string) error {
	path, _ := cmd.Flags().GetString("config")
	log := slog.New(slog.NewTextHandler(os.Stderr, nil)).With("component", "roothelper")
	serve := func(ctx context.Context) error {
		return roothelper.Serve(ctx, path, rootHandlers(), buildinfo.Version, log)
	}
	if handled, err := roothelper.RunService(roothelper.DefaultPaths().Service, serve); handled || err != nil {
		return err
	}
	err := serve(cmd.Context())
	if errors.Is(err, roothelper.ErrRestart) {
		log.Info("the helper binary changed: exit for a restart")
		return nil
	}
	return err
}

func runRootHelperInstall(cmd *cobra.Command, _ []string) error {
	f := cmd.Flags()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	o := roothelper.InstallOptions{Paths: helperPaths(cmd), Source: exe, Log: cmd.ErrOrStderr()}
	o.Binaries, _ = f.GetStringArray("binary")
	o.Units, _ = f.GetStringArray("unit")
	o.Env, _ = f.GetStringArray("env")
	o.Refresh, _ = f.GetBool("refresh")
	o.NoRestart = os.Getenv(update.InHelperEnv) == "1"
	if !o.Refresh {
		user, _ := f.GetString("user")
		if user == "" {
			return errors.New("--user is required (or --refresh)")
		}
		o.User.Name, _ = f.GetString("name")
		if uid, err := strconv.Atoi(user); err == nil {
			o.User.UID = uid
		} else if strings.HasPrefix(user, "S-1-") {
			o.User.SID = user
		} else {
			return fmt.Errorf("--user %q is not a uid or a SID", user)
		}
	}
	if err := roothelper.Install(cmd.Context(), o); err != nil {
		return err
	}
	fmt.Fprintln(cmd.OutOrStdout(), "The Knoll root helper is set up.")
	return nil
}

// systemBinaries is the binary of this installation when root owns it (a system install): the helper must be allowed to replace it.
func systemBinaries() []string {
	if env, err := update.HostEnv(false, ""); err == nil {
		if p := update.Detect(env); p.Method == model.UpdateMethodSystem {
			return []string{p.Target}
		}
	}
	return nil
}

func runRootHelperSetup(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	binaries, _ := cmd.Flags().GetStringArray("binary")
	binaries = append(binaries, systemBinaries()...)
	tty := term.IsTerminal(int(os.Stdin.Fd()))
	p, d := helperPaths(cmd), roothelper.DefaultPaths()
	o := roothelper.SetupOptions{Binaries: binaries, Prompt: true, Terminal: tty, Client: roothelper.Default()}
	if p != d {
		o.Install = []string{"--config", p.Config, "--socket", p.Socket, "--exe", p.Exe, "--service", p.Service}
		o.Client = &roothelper.Client{Path: p.Socket}
	}
	env, _ := cmd.Flags().GetStringArray("env")
	for _, e := range env {
		o.Install = append(o.Install, "--env", e)
	}
	way, err := roothelper.Setup(ctx, o)
	if err != nil {
		return err
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "Set up with %s.\n", way)
	fmt.Fprintln(cmd.OutOrStdout(), "Root access is set up: Knoll does not ask for a password again.")
	return nil
}

func runRootHelperStatus(cmd *cobra.Command, _ []string) error {
	st := (&update.Root{}).Status(cmd.Context(), systemBinaries())
	if j, _ := cmd.Flags().GetBool("json"); j {
		return printJSON(cmd.OutOrStdout(), st)
	}
	switch st.State {
	case model.RootHelperReady:
		fmt.Fprintf(cmd.OutOrStdout(), "Ready: the root helper %s answers this user.\n", st.Version)
	case model.RootHelperMissing:
		fmt.Fprintln(cmd.OutOrStdout(), "Not set up for this user and this installation. Run: knoll root-helper setup")
		if st.Reason != "" {
			fmt.Fprintln(cmd.OutOrStdout(), st.Reason)
		}
	default:
		fmt.Fprintln(cmd.OutOrStdout(), st.Reason)
	}
	return nil
}

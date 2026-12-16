package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/buildinfo"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/server"
	"github.com/mburakdonmez/knoll/internal/update"
)

// newUpdateRunCmd is `knoll update run`: the updater process. The app or the server starts it,
// detached, for one staged update ($KNOLL_HOME/updates/run/<job>.json).
func newUpdateRunCmd() *cobra.Command {
	c := &cobra.Command{
		Use:    "run",
		Short:  "Install a staged update, start the new version, roll back on failure (started by Knoll)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE:   runUpdateRun,
	}
	f := c.Flags()
	f.String("job", "", "the update run (the app_update job id)")
	f.String("home", "", "the Knoll home")
	f.Bool("protocol", false, "print the run file protocol of this updater and exit")
	f.Bool("foreground", false, "print the steps, and stop on Ctrl-C (`knoll update`)")
	return c
}

func runUpdateRun(cmd *cobra.Command, _ []string) error {
	if p, _ := cmd.Flags().GetBool("protocol"); p {
		fmt.Fprintln(cmd.OutOrStdout(), update.RunProtocol)
		return nil
	}
	if update.BrokenUpdaterForTest(buildinfo.Version) {
		os.Exit(3)
	}
	id, _ := cmd.Flags().GetString("job")
	foreground, _ := cmd.Flags().GetBool("foreground")
	home, err := homeDir(cmd)
	if err != nil {
		return err
	}
	f, err := update.ReadRun(home, id)
	if err != nil {
		return err
	}
	log, closeLog, err := openUpdaterLog(home)
	if err != nil {
		return err
	}
	defer closeLog()
	log = log.With("run", id)
	ctx := cmd.Context()
	if !foreground {
		// The app quits and the server restarts while the updater runs: it must not stop with them.
		signal.Ignore(syscall.SIGHUP, os.Interrupt)
		ctx = context.WithoutCancel(ctx)
	}
	settings, _ := update.LoadSettings(home)
	token := settings.Token
	if token == "" {
		token = os.Getenv(update.TokenEnv)
	}
	u := &update.Updater{Home: home, Req: f.Request, Token: token, Log: log, Sys: update.UpdaterSys{Health: localHealth(home)},
		Exe: executable(), Version: buildinfo.Version}
	if foreground {
		errOut := cmd.ErrOrStderr()
		u.Print = func(s string) { fmt.Fprintln(errOut, s) }
	}
	if runtime.GOOS == "darwin" && ((f.Request.Window && !f.Request.Hidden) || os.Getenv(update.SnapshotsEnv) != "") {
		u.Window = update.ProgressWindow
	}
	if err := u.Run(ctx); err != nil {
		log.Error("update run failed", "err", err)
		return err
	}
	return nil
}

// executable is the path of this binary, links resolved; "" when unknown.
func executable() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		return r
	}
	return exe
}

// openUpdaterLog opens $KNOLL_HOME/logs/updater.log for appending.
func openUpdaterLog(home string) (*slog.Logger, func(), error) {
	if err := os.MkdirAll(filepath.Join(home, "logs"), 0o700); err != nil {
		return nil, nil, err
	}
	lf, err := os.OpenFile(update.UpdaterLog(home), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, err
	}
	return slog.New(slog.NewTextHandler(lf, nil)).With("component", "updater"), func() { lf.Close() }, nil
}

// localHealth is the version that the local API of home answers (GET /api/v1/me).
func localHealth(home string) func(ctx context.Context) (string, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	return func(ctx context.Context) (string, error) {
		fc, err := server.ReadFileConfig(home)
		if err != nil {
			return "", err
		}
		token, err := server.ReadLocalToken(home)
		if err != nil {
			return "", err
		}
		listen := fc.Listen
		if listen == "" {
			listen = server.DefaultListen
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.LocalURLFor(listen)+"/api/v1/me", nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("GET /api/v1/me: %s", resp.Status)
		}
		var me model.Me
		if err := json.NewDecoder(resp.Body).Decode(&me); err != nil {
			return "", err
		}
		if me.Version == "" {
			return "", errors.New("no version in /api/v1/me")
		}
		return me.Version, nil
	}
}

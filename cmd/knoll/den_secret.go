package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// defaultSecretFile is the value of a bare --file: the node picks SecretUseFilePrefix + the secret.
const defaultSecretFile = model.SecretUseFilePrefix + "<secret>"

type secretUseFlags struct {
	clipboard, typ          bool
	file, team, value       string
	clearAfter, deleteAfter time.Duration
}

func denSecretCmd() *cobra.Command {
	var f secretUseFlags
	cmd := &cobra.Command{
		Use:   "secret <den> <secret> [path]",
		Short: "Put a team secret into a running den: the clipboard, a file or typed keys",
		Long: `Put the value of a team secret into a running den. The value goes from the relay to the
den. It never comes to this machine and never shows here.
You need use on the den and use on the secret. You do not need read.

Give exactly one action:
  --clipboard   put the value in the den clipboard (desktop dens). --clear-after
                clears it (default 30s, 0 keeps it).
  --file        write the value to a file, mode 0600, owner knoll. Give the path with
                --file=<path> or as the third argument. Default: ` + model.SecretUseFilePrefix + `<secret>.
                Other paths: /run/knoll/secrets/<name>, or a path in /tmp/ or /home/knoll/.
                --delete-after deletes the file (default 10m, 0 keeps it).
  --type        type the value on the den display (desktop dens).
Times are 0, or 5s to 24h.

For a TOTP secret, --value chooses what goes in. Plain secrets ignore it.
  otp           the current code (default). --clipboard and --type give the code, --file
                writes the code. Knoll clears the clipboard and deletes the file when the
                code expires, or after the given time if that is sooner.
  secret        the stored otpauth URI (the seed).`,
		Example: `  knoll den secret desk db-password --clipboard
  knoll den secret desk db-password --clipboard --clear-after 1m
  knoll den secret dev db-password --file
  knoll den secret dev db-password --file /home/knoll/.pgpass --delete-after 0
  knoll den secret dev tls-key --file=/run/knoll/secrets/tls.key
  knoll den secret desk db-password --type
  knoll den secret desk github-otp --type
  knoll den secret dev github-otp --file --value secret`,
		Args: cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			req, err := secretUseRequest(args[1:], f, cmd.Flags().Changed)
			if err != nil {
				return err
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, b, err := target(ctx, c, args[0])
			if err != nil {
				return err
			}
			res, err := c.UseSecretInDen(ctx, apiclient.NodeRef(n), b.ID, req)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), res)
			}
			printSecretUse(cmd.OutOrStdout(), b.Name, res, time.Now())
			return nil
		},
	}
	fl := cmd.Flags()
	fl.BoolVar(&f.clipboard, "clipboard", false, "put the value in the den clipboard")
	fl.StringVar(&f.file, "file", "", "write the value to a file in the den (optional path)")
	fl.Lookup("file").NoOptDefVal = defaultSecretFile
	fl.BoolVar(&f.typ, "type", false, "type the value on the den display")
	fl.DurationVar(&f.clearAfter, "clear-after", 30*time.Second, "--clipboard: clear the clipboard after this time, 0 keeps it")
	fl.DurationVar(&f.deleteAfter, "delete-after", 10*time.Minute, "--file: delete the file after this time, 0 keeps it")
	fl.StringVar(&f.team, "team", "", "team of the secret (default: the team of the den)")
	fl.StringVar(&f.value, "value", model.SecretValueOTP, "TOTP secrets: otp (the current code) or secret (the otpauth URI)")
	return cmd
}

// secretUseRequest reads <secret> [path] and the flags.
func secretUseRequest(args []string, f secretUseFlags, changed func(string) bool) (model.SecretUseRequest, error) {
	req := model.SecretUseRequest{Secret: args[0], Team: f.team}
	if req.Secret == "" {
		return req, errors.New("give the name of a secret")
	}
	isFile := changed("file")
	actions := 0
	for _, on := range []bool{f.clipboard, isFile, f.typ} {
		if on {
			actions++
		}
	}
	if actions != 1 {
		return req, errors.New("give exactly one of --clipboard, --file and --type")
	}
	if len(args) == 2 && !isFile {
		return req, errors.New("a path works only with --file")
	}
	if changed("clear-after") && !f.clipboard {
		return req, errors.New("--clear-after works only with --clipboard")
	}
	if changed("delete-after") && !isFile {
		return req, errors.New("--delete-after works only with --file")
	}
	if f.value != model.SecretValueOTP && f.value != model.SecretValueSecret {
		return req, fmt.Errorf("--value %q: give otp or secret", f.value)
	}
	// The relay default is otp. Send it only when asked, for older relays.
	if changed("value") {
		req.Value = f.value
	}
	var err error
	switch {
	case f.clipboard:
		req.Action = model.SecretUseClipboard
		req.ClearAfterSec, err = secretUseDelay("--clear-after", f.clearAfter)
	case f.typ:
		req.Action = model.SecretUseType
	default:
		req.Action = model.SecretUseFile
		if f.file != defaultSecretFile {
			req.Path = f.file
		}
		if len(args) == 2 {
			if req.Path != "" {
				return req, errors.New("give the path once: --file=<path> or a third argument")
			}
			req.Path = args[1]
		}
		if req.Path != "" && !strings.HasPrefix(req.Path, "/") {
			return req, fmt.Errorf("--file %q: give an absolute path", req.Path)
		}
		req.DeleteAfterSec, err = secretUseDelay("--delete-after", f.deleteAfter)
	}
	return req, err
}

// secretUseDelay converts a delay flag to seconds: 0, or 5s to 24h.
func secretUseDelay(flag string, d time.Duration) (int, error) {
	if d == 0 {
		return 0, nil
	}
	if d < model.SecretUseMinDelay*time.Second || d > model.SecretUseMaxDelay*time.Second {
		return 0, fmt.Errorf("%s must be 0, or from 5s to 24h", flag)
	}
	return int(d / time.Second), nil
}

// secretEnvName is the env variable of a secret: upper case, [A-Z0-9_] only, no leading digit.
func secretEnvName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(name) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	s := b.String()
	if s == "" || (s[0] >= '0' && s[0] <= '9') {
		s = "_" + s
	}
	return s
}

// secretUseAt reads a delete or clear time, for example "15:04:05 (in 10m0s)".
func secretUseAt(t *time.Time, now time.Time) string {
	return fmt.Sprintf("%s (in %s)", t.Local().Format(time.TimeOnly), t.Sub(now).Round(time.Second))
}

func printSecretUse(w io.Writer, den string, res *model.SecretUseResult, now time.Time) {
	what := fmt.Sprintf("secret %s (version %d)", res.Secret, res.Version)
	switch res.Action {
	case model.SecretUseClipboard:
		fmt.Fprintf(w, "Secret %s (version %d): In the den clipboard. Press Ctrl+V in the den.\n", res.Secret, res.Version)
		printSecretUseValue(w, res, now)
		if res.ClearAt != nil {
			fmt.Fprintf(w, "Knoll clears the clipboard at %s.\n", secretUseAt(res.ClearAt, now))
		} else {
			fmt.Fprintln(w, "The clipboard keeps the value.")
		}
	case model.SecretUseType:
		fmt.Fprintf(w, "Typed %s in den %s: %d keys.\n", what, den, res.Keys)
		printSecretUseValue(w, res, now)
	default:
		fmt.Fprintf(w, "Wrote %s to %s in den %s.\n", what, res.Path, den)
		printSecretUseValue(w, res, now)
		fmt.Fprintf(w, "Mode %s, owner %s.\n", res.Mode, res.Owner)
		if res.DeleteAt != nil {
			fmt.Fprintf(w, "Knoll deletes the file at %s.\n", secretUseAt(res.DeleteAt, now))
		} else {
			fmt.Fprintln(w, "The file stays until you delete it.")
		}
		fmt.Fprintf(w, "Use it in the den:\n  export %s=\"$(cat %s)\"\n", secretEnvName(res.Secret), res.Path)
	}
}

// printSecretUseValue names what a TOTP secret put in: the code or the secret.
func printSecretUseValue(w io.Writer, res *model.SecretUseResult, now time.Time) {
	switch res.Value {
	case model.SecretValueOTP:
		if res.ExpiresAt != nil {
			fmt.Fprintf(w, "Value: code, expires in %d s.\n", int(res.ExpiresAt.Sub(now).Round(time.Second)/time.Second))
		} else {
			fmt.Fprintln(w, "Value: code.")
		}
	case model.SecretValueSecret:
		fmt.Fprintln(w, "Value: secret (the otpauth URI).")
	}
}

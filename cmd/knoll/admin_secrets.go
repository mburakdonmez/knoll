package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

const backupWarning = "Keep this file and its passphrase apart. Without the master key or a backup, nobody can read the secrets, the relay operator included."

// minPassphrase is the shortest backup passphrase the relay takes.
const minPassphrase = 12

func adminSecretsRun(f func(cmd *cobra.Command, c *apiclient.Client, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		ctx, cancel := commandContext(cmd)
		defer cancel()
		cmd.SetContext(ctx)
		c, _, err := relayClient(ctx)
		if err != nil {
			return err
		}
		return f(cmd, c, args)
	}
}

func printSecretsStatus(w io.Writer, s *model.SecretsStoreStatus) {
	from := "the --secrets-store flag"
	if s.SettingStored {
		from = "stored on the relay; the flag is " + dash(s.SettingFlag)
	}
	fmt.Fprintf(w, "Enabled:  %v\nStore:    %s (setting %s, %s)\nHealth:   %s\n", s.Enabled, dash(s.Store), dash(s.Setting), from, dash(s.Health))
	if s.Location != "" {
		fmt.Fprintf(w, "Where:    %s\n", s.Location)
	}
	if s.Detail != "" && s.Detail != "The master key is in "+s.Location+"." {
		fmt.Fprintf(w, "Detail:   %s\n", s.Detail)
	}
	day := func(t *time.Time, none string) string {
		if t == nil {
			return none
		}
		return t.Local().Format("2006-01-02")
	}
	made := s.KeyMade
	if made == nil {
		made = s.Created
	}
	fmt.Fprintf(w, "Key:      %s (%d in the ring, made %s, last rotation %s)\nSecrets:  %d (%d versions)\n",
		dash(s.KeyID), s.Keys, day(made, "-"), day(s.Rotated, "never"), s.Secrets, s.Versions)
	if s.Warning != "" {
		fmt.Fprintf(w, "\nWARNING: %s\n", s.Warning)
	}
}

// readPassphrase reads the first line of file, else asks on the terminal
// without echo (twice when confirm is true), else reads the first line of stdin.
func readPassphrase(cmd *cobra.Command, file, label string, confirm bool) ([]byte, error) {
	var p []byte
	if file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		line, _, _ := bytes.Cut(raw, []byte("\n"))
		p = bytes.Clone(bytes.TrimSuffix(line, []byte("\r")))
		clear(raw)
	} else if !inputIsTerminal(cmd) {
		line, err := bufio.NewReader(io.LimitReader(cmd.InOrStdin(), 4096)).ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("read the passphrase from stdin: %w", err)
		}
		p = bytes.TrimRight(line, "\r\n")
		if len(p) == 0 {
			return nil, errors.New("no passphrase: pipe it on stdin, or use --passphrase-file <path>")
		}
	} else {
		fd := int(cmd.InOrStdin().(*os.File).Fd())
		fmt.Fprintf(cmd.ErrOrStderr(), "%s (hidden): ", label)
		var err error
		p, err = term.ReadPassword(fd)
		fmt.Fprintln(cmd.ErrOrStderr())
		if err != nil {
			return nil, fmt.Errorf("read the passphrase: %w", err)
		}
		if confirm {
			fmt.Fprint(cmd.ErrOrStderr(), "Type the passphrase again: ")
			again, err := term.ReadPassword(fd)
			fmt.Fprintln(cmd.ErrOrStderr())
			if err != nil {
				clear(p)
				return nil, fmt.Errorf("read the passphrase: %w", err)
			}
			same := bytes.Equal(p, again)
			clear(again)
			if !same {
				clear(p)
				return nil, errors.New("the two passphrases are not the same")
			}
		}
	}
	if len(p) < minPassphrase {
		clear(p)
		return nil, fmt.Errorf("the passphrase needs %d characters or more", minPassphrase)
	}
	return p, nil
}

func adminSecretsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "secrets",
		Short: "The master key of the team secrets: status, rotation, store, backups",
		Long: `The relay encrypts every team secret with a master key. The key lives in a key store on the relay host:
the macOS keychain, Windows DPAPI, the Secret Service, systemd credentials, or a file.

` + backupWarning,
	}
	status := &cobra.Command{
		Use:   "status",
		Short: "Show the key store, its health and the secret counts",
		Args:  cobra.NoArgs,
		RunE: adminSecretsRun(func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
			s, err := c.AdminSecrets(cmd.Context())
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), s)
			}
			printSecretsStatus(cmd.OutOrStdout(), s)
			return nil
		}),
	}
	var yes bool
	rotate := &cobra.Command{
		Use:   "rotate-key",
		Short: "Make a new master key and encrypt every secret version again with it",
		Long: `Make a new master key and encrypt every secret version again with it. The old key is then removed.
Old backups do not open the secrets after this. Make a new backup with export-backup.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := confirm(cmd, yes, "Rotate the master key? Old backups stop working."); err != nil {
				return err
			}
			return adminSecretsRun(func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
				s, err := c.AdminRotateSecretsKey(cmd.Context())
				if err != nil {
					return err
				}
				if cli.json {
					return printJSON(cmd.OutOrStdout(), s)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "The master key is now %s. Make a new backup: knoll admin secrets export-backup --out <file>\n", s.KeyID)
				return nil
			})(cmd, args)
		},
	}
	rotate.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")

	var to, relayPassFile string
	migrate := &cobra.Command{
		Use:   "migrate --to <store>",
		Short: "Move the master key to another key store",
		Long: `Move the master key to another key store on the relay host. The relay saves the key in the new store,
reads it back, and only then removes it from the old store.

Stores: auto, file, file:plain, keychain, dpapi, secret-service, systemd-creds.
The file store needs a passphrase file on the relay host: give its path with --passphrase-file.`,
		Example: `  knoll admin secrets migrate --to keychain
  knoll admin secrets migrate --to file --passphrase-file /etc/knoll/secrets.pass`,
		Args: cobra.NoArgs,
		RunE: adminSecretsRun(func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
			if to == "" {
				return errors.New("--to is required")
			}
			s, err := c.AdminMigrateSecrets(cmd.Context(), model.SecretsMigrateRequest{To: to, PassphraseFile: relayPassFile})
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), s)
			}
			printSecretsStatus(cmd.OutOrStdout(), s)
			return nil
		}),
	}
	migrate.Flags().StringVar(&to, "to", "", "the new key store")
	migrate.Flags().StringVar(&relayPassFile, "passphrase-file", "", "path ON THE RELAY HOST of the passphrase file for the file store")

	var out, passFile string
	var force bool
	export := &cobra.Command{
		Use:   "export-backup --out <file>",
		Short: "Write the master key, sealed with a passphrase, to a file",
		Long: `Write the master key ring, sealed with a passphrase (Argon2id and AES-256-GCM), to a file.
The prompt asks for the passphrase twice. --passphrase-file reads it from the first line of a local file.

` + backupWarning,
		Example: `  knoll admin secrets export-backup --out knoll-secrets.backup`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if out == "" {
				return errors.New("--out is required")
			}
			flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
			if force {
				flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
			} else if _, err := os.Stat(out); err == nil {
				return fmt.Errorf("%s exists: choose another file or add --force", out)
			}
			pass, err := readPassphrase(cmd, passFile, "Backup passphrase", true)
			if err != nil {
				return err
			}
			defer clear(pass)
			return adminSecretsRun(func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
				b, err := c.AdminExportSecrets(cmd.Context(), string(pass))
				if err != nil {
					return err
				}
				data, err := json.MarshalIndent(b, "", "  ")
				if err != nil {
					return err
				}
				f, err := os.OpenFile(out, flags, 0o600)
				if err != nil {
					return err
				}
				if _, err := f.Write(append(data, '\n')); err != nil {
					f.Close()
					return err
				}
				if err := f.Close(); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Wrote the backup of %d master key(s) to %s.\n%s\n", len(b.KeyIDs), out, backupWarning)
				return nil
			})(cmd, args)
		},
	}
	export.Flags().StringVarP(&out, "out", "o", "", "backup file to write (mode 0600)")
	export.Flags().StringVar(&passFile, "passphrase-file", "", "read the passphrase from the first line of this local file")
	export.Flags().BoolVar(&force, "force", false, "replace an existing file")

	var importPassFile string
	imp := &cobra.Command{
		Use:   "import-backup <file>",
		Short: "Load a backup into the key store of the relay",
		Long: `Load a backup into the key store of the relay. Use it when the master key is missing,
for example on a new host with a copy of relay.db. The relay checks that the backup opens every secret.`,
		Example: `  knoll admin secrets import-backup knoll-secrets.backup`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			var b model.SecretsBackup
			if err := json.Unmarshal(raw, &b); err != nil || !strings.HasPrefix(b.Format, "knoll-secrets-backup-") {
				return fmt.Errorf("%s is not a Knoll secrets backup", args[0])
			}
			pass, err := readPassphrase(cmd, importPassFile, "Backup passphrase", false)
			if err != nil {
				return err
			}
			defer clear(pass)
			return adminSecretsRun(func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
				s, err := c.AdminImportSecrets(cmd.Context(), model.SecretsImportRequest{Backup: b, Passphrase: string(pass)})
				if err != nil {
					return err
				}
				if cli.json {
					return printJSON(cmd.OutOrStdout(), s)
				}
				fmt.Fprintln(cmd.OutOrStdout(), "Imported the backup.")
				printSecretsStatus(cmd.OutOrStdout(), s)
				return nil
			})(cmd, args)
		},
	}
	imp.Flags().StringVar(&importPassFile, "passphrase-file", "", "read the passphrase from the first line of this local file")

	var team, secret string
	var limit int
	audit := &cobra.Command{
		Use:   "audit",
		Short: "Show the secret audit log of the whole relay",
		Args:  cobra.NoArgs,
		RunE: adminSecretsRun(func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
			entries, err := c.AdminSecretAudit(cmd.Context(), team, secret, limit)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), entries)
			}
			return printSecretAudit(cmd.OutOrStdout(), entries)
		}),
	}
	audit.Flags().StringVar(&team, "team-id", "", "only this team (id)")
	audit.Flags().StringVar(&secret, "secret", "", "only this secret name")
	audit.Flags().IntVar(&limit, "limit", 0, "entries to show, newest first")

	cmd.AddCommand(status, adminSecretsStoresCmd(), adminSecretsUseCmd(), adminSecretsUnlockCmd(), adminSecretsLockCmd(), rotate, migrate, export, imp, audit)
	return cmd
}

func adminSecretsStoresCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stores",
		Short: "List the key stores of the relay host, and whether each one works there",
		Args:  cobra.NoArgs,
		RunE: adminSecretsRun(func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
			ctx := cmd.Context()
			list, err := c.AdminSecretsStores(ctx)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), list)
			}
			st, err := c.AdminSecrets(ctx)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "STORE\tIN USE\tAVAILABLE\tNOTE")
			for _, o := range list.Stores {
				use, avail, note := "", "yes", o.Note
				if st.Setting == o.Kind || st.Setting != "auto" && o.Kind == st.Store {
					use = "yes"
				}
				if !o.Available {
					avail, note = "no", o.Reason
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", o.Kind, dash(use), avail, note)
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			for _, o := range list.Stores {
				if o.HostSteps != nil {
					fmt.Fprintf(w, "\n%s: %s\n%s\n", o.Kind, o.HostSteps.Text, o.HostSteps.Commands)
				}
			}
			return nil
		}),
	}
}

func adminSecretsUseCmd() *cobra.Command {
	var useFlag, yes bool
	var passFile string
	cmd := &cobra.Command{
		Use:   "use <store>",
		Short: "Choose the key store of the master key; the relay keeps the choice and moves the key",
		Long: `Choose the key store of the master key. The relay stores the choice, and it replaces the --secrets-store flag.
--flag removes the stored choice, so the flag applies again.

When the relay has a master key, the key moves: the relay saves it in the new store, reads it back and
compares it. Only then does it remove the key from the old store.

The file store without --secrets-passphrase-file on the relay asks for a new passphrase (twice on a terminal,
else the first line of --passphrase-file or of stdin). After each restart of the relay, secrets stay locked
until an operator unlocks them (knoll admin secrets unlock).`,
		Example: `  knoll admin secrets use systemd-creds
  knoll admin secrets use file
  knoll admin secrets use --flag`,
		Args: cobra.MaximumNArgs(1),
		RunE: adminSecretsRun(func(cmd *cobra.Command, c *apiclient.Client, args []string) error {
			ctx := cmd.Context()
			if len(args) == 1 == useFlag {
				return errors.New("name a store, or give --flag to use the --secrets-store flag again")
			}
			st, err := c.AdminSecrets(ctx)
			if err != nil {
				return err
			}
			list, err := c.AdminSecretsStores(ctx)
			if err != nil {
				return err
			}
			req := model.SecretsStoreRequest{}
			kind := st.SettingFlag
			if !useFlag {
				req.Store, kind = args[0], args[0]
			} else if kind == "" {
				kind = "auto"
			}
			var opt *model.SecretsStoreOption
			for i := range list.Stores {
				if list.Stores[i].Kind == kind {
					opt = &list.Stores[i]
				}
			}
			if opt == nil {
				return fmt.Errorf("unknown store %q (see knoll admin secrets stores)", kind)
			}
			if !opt.Available {
				if opt.HostSteps != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "%s\n%s\n\n", opt.HostSteps.Text, opt.HostSteps.Commands)
				}
				return fmt.Errorf("the %s store does not work on the relay host: %s", kind, opt.Reason)
			}
			target := kind
			if kind == "auto" {
				target = opt.Picks
			}
			q := fmt.Sprintf("Use the %s store?", kind)
			switch {
			case st.Enabled:
				q = fmt.Sprintf("Move the master key from %s to %s? The relay removes it from %s only after it reads it back from %s.", st.Store, target, st.Store, target)
			case st.Secrets > 0:
				q = fmt.Sprintf("The relay has %d secrets and no loaded key. %s starts without the key: restore a backup after this. Go on?", st.Secrets, target)
			}
			if target == "file:plain" {
				q = "WARNING: file:plain stores the master key without encryption. Anyone who can read the relay data folder can read every secret. " + q
				req.ConfirmPlain = "file:plain"
			}
			if err := confirm(cmd, yes, q); err != nil {
				return err
			}
			req.Confirm = true
			if opt.Passphrase {
				pass, err := readPassphrase(cmd, passFile, "New passphrase of the file store", true)
				if err != nil {
					return err
				}
				defer clear(pass)
				req.Passphrase = string(pass)
			}
			s, err := c.AdminUseSecretsStore(ctx, req)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), s)
			}
			printSecretsStatus(cmd.OutOrStdout(), s)
			return nil
		}),
	}
	cmd.Flags().BoolVar(&useFlag, "flag", false, "remove the stored choice: the --secrets-store flag applies again")
	cmd.Flags().StringVar(&passFile, "passphrase-file", "", "read the new file store passphrase from the first line of this local file")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return cmd
}

func adminSecretsUnlockCmd() *cobra.Command {
	var passFile string
	cmd := &cobra.Command{
		Use:   "unlock",
		Short: "Unlock the secrets after a restart: type the passphrase of the file store",
		Long: `Unlock the secrets of a relay that keeps the master key in the file store with a typed passphrase.
The passphrase comes from the terminal (hidden), the first line of --passphrase-file, or the first line of stdin.`,
		Args: cobra.NoArgs,
		RunE: adminSecretsRun(func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
			pass, err := readPassphrase(cmd, passFile, "Passphrase of the file store", false)
			if err != nil {
				return err
			}
			defer clear(pass)
			s, err := c.AdminUnlockSecrets(cmd.Context(), string(pass))
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), s)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Unlocked.")
			printSecretsStatus(cmd.OutOrStdout(), s)
			return nil
		}),
	}
	cmd.Flags().StringVar(&passFile, "passphrase-file", "", "read the passphrase from the first line of this local file")
	return cmd
}

func adminSecretsLockCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "lock",
		Short: "Remove the master key from the relay memory until an operator unlocks it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := confirm(cmd, yes, "Lock the secrets? Dens that use secrets do not start until someone unlocks."); err != nil {
				return err
			}
			return adminSecretsRun(func(cmd *cobra.Command, c *apiclient.Client, _ []string) error {
				s, err := c.AdminLockSecrets(cmd.Context())
				if err != nil {
					return err
				}
				if cli.json {
					return printJSON(cmd.OutOrStdout(), s)
				}
				fmt.Fprintln(cmd.OutOrStdout(), "Locked. Unlock with: knoll admin secrets unlock")
				return nil
			})(cmd, args)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return cmd
}

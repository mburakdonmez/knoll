package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/authz"
	"github.com/mburakdonmez/knoll/internal/model"
)

// secretRun wraps a secret subcommand: it resolves the relay client and team.
func secretRun(f func(cmd *cobra.Command, c *apiclient.Client, team string, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		ctx, cancel := commandContext(cmd)
		defer cancel()
		cmd.SetContext(ctx)
		c, team, err := teamClient(ctx)
		if err != nil {
			return err
		}
		return f(cmd, c, team, args)
	}
}

func secretCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "secret",
		Aliases: []string{"secrets"},
		Short:   "Team secrets: store values on the relay and attach them to dens",
		Long: `Team secrets keep passwords, tokens and keys on the relay, encrypted with its master key.
Attach a secret to a den with knoll den create --secret-env or --secret-file.
The value goes to the den at each start. It never shows in lists.

A TOTP secret keeps a TOTP seed. knoll secret otp shows its current code.

Actions: list, use (attach, use in a den, show a TOTP code), read (reveal the value), write, delete, manage (rules and audit).`,
	}
	addAccountFlags(cmd)
	cmd.AddCommand(secretLsCmd(), secretShowCmd(), secretGetCmd(), secretSetCmd(), secretRmCmd(),
		secretVersionsCmd(), secretRestoreCmd(), secretAccessCmd(), secretAuditCmd(), secretOTPCmd())
	return cmd
}

// secretKind is the kind of a secret for people: plain, or TOTP with its metadata.
func secretKind(s model.Secret) string {
	if s.Kind != model.SecretKindTOTP {
		return model.SecretKindPlain
	}
	if s.TOTP == nil {
		return "TOTP"
	}
	who := s.TOTP.Account
	if s.TOTP.Issuer != "" {
		who = strings.TrimSuffix(s.TOTP.Issuer+": "+who, ": ")
	}
	if who != "" {
		who += ", "
	}
	return fmt.Sprintf("TOTP (%s%d digits, %d s)", who, s.TOTP.Digits, s.TOTP.Period)
}

func secretExpiry(s model.Secret) string {
	if s.ExpiresAt == nil {
		return "-"
	}
	if time.Until(*s.ExpiresAt) < 0 {
		return "expired " + age(*s.ExpiresAt) + " ago"
	}
	return s.ExpiresAt.Local().Format("2006-01-02")
}

func secretLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the secrets you may see (never their values)",
		Args:    cobra.NoArgs,
		RunE: secretRun(func(cmd *cobra.Command, c *apiclient.Client, team string, _ []string) error {
			list, err := c.Secrets(cmd.Context(), team)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), list)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tKIND\tVERSION\tTAGS\tUPDATED\tEXPIRES\tUSABLE BY\tYOU MAY")
			for _, s := range list {
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\t%d\t%s\n", s.Name, secretKind(s), s.Version, dash(strings.Join(s.Tags, ",")), age(s.UpdatedAt),
					secretExpiry(s), s.UsableBy, dash(strings.Join(s.Allowed, ",")))
			}
			return tw.Flush()
		}),
	}
}

func secretShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Show the metadata of a secret",
		Args:  cobra.ExactArgs(1),
		RunE: secretRun(func(cmd *cobra.Command, c *apiclient.Client, team string, args []string) error {
			s, err := c.GetSecret(cmd.Context(), team, args[0])
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), s)
			}
			kind := "text"
			if s.Binary {
				kind = "binary"
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Name:        %s\nDescription: %s\nTags:        %s\n", s.Name, dash(s.Description), dash(strings.Join(s.Tags, ", ")))
			fmt.Fprintf(w, "Version:     %d (%d kept)\nValue:       %d bytes, %s\nExpires:     %s\n", s.Version, s.Versions, s.Size, kind, secretExpiry(*s))
			fmt.Fprintf(w, "Kind:        %s\n", secretKind(*s))
			fmt.Fprintf(w, "Updated:     %s ago%s\nUsable by:   %d members\nYou may:     %s\n", age(s.UpdatedAt), byWhom(s.UpdatedBy), s.UsableBy, dash(strings.Join(s.Allowed, ", ")))
			return nil
		}),
	}
}

func byWhom(u *model.User) string {
	if u == nil || u.Email == "" {
		return ""
	}
	return " by " + u.Email
}

func secretGetCmd() *cobra.Command {
	var (
		reveal  bool
		version int
		out     string
	)
	cmd := &cobra.Command{
		Use:   "get <name> --reveal",
		Short: "Show the value of a secret (needs --reveal, writes an audit entry)",
		Example: `  knoll secret get db-password --reveal
  knoll secret get tls-key --reveal --out tls.key
  knoll secret get db-password --reveal --version 3`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !reveal {
				return fmt.Errorf("add --reveal to show the value of secret %s. The relay writes an audit entry. To give a den the value, attach the secret instead: knoll den secrets <den> --secret-env NAME=%s", args[0], args[0])
			}
			return secretRun(func(cmd *cobra.Command, c *apiclient.Client, team string, args []string) error {
				v, err := c.RevealSecret(cmd.Context(), team, args[0], version)
				if err != nil {
					return err
				}
				var value []byte
				if v.Encoding == model.EncodingBase64 {
					if value, err = base64.StdEncoding.DecodeString(v.Value); err != nil {
						return fmt.Errorf("decode the value of secret %s: %w", v.Name, err)
					}
				} else {
					value = []byte(v.Value)
				}
				defer clear(value)
				if out != "" {
					if err := writePrivateFile(out, value); err != nil {
						return err
					}
					fmt.Fprintf(cmd.ErrOrStderr(), "Wrote version %d of secret %s to %s (%d bytes).\n", v.Version, v.Name, out, len(value))
					return nil
				}
				tty := isTerminal(cmd.OutOrStdout())
				if v.Encoding == model.EncodingBase64 && tty {
					return fmt.Errorf("secret %s is binary: add --out <file>, or send the output to a file or a pipe", v.Name)
				}
				if _, err := cmd.OutOrStdout().Write(value); err != nil {
					return err
				}
				if tty {
					fmt.Fprintln(cmd.OutOrStdout())
				}
				return nil
			})(cmd, args)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&reveal, "reveal", false, "show the value (the relay writes an audit entry)")
	f.IntVar(&version, "version", 0, "version to show (default: the current one)")
	f.StringVarP(&out, "out", "o", "", "write the value to this file (mode 0600) instead of stdout")
	return cmd
}

// writePrivateFile writes data to a new file only the user may read.
func writePrivateFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// parseExpiry reads 2027-01-01 or a duration in days like 30d.
func parseExpiry(s string, now time.Time) (time.Time, error) {
	if d, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(d)
		if err != nil || n <= 0 {
			return time.Time{}, fmt.Errorf("--expires %q: write a date like 2027-01-01 or days like 30d", s)
		}
		return now.Add(time.Duration(n) * 24 * time.Hour).UTC(), nil
	}
	t, err := time.ParseInLocation("2006-01-02", s, time.Local)
	if err != nil {
		return time.Time{}, fmt.Errorf("--expires %q: write a date like 2027-01-01 or days like 30d", s)
	}
	if !t.After(now) {
		return time.Time{}, fmt.Errorf("--expires %s is not in the future", s)
	}
	return t.UTC(), nil
}

// generateValue makes a random URL-safe value of length characters.
func generateValue(length int) ([]byte, error) {
	if length < 16 || length > 4096 {
		return nil, errors.New("--length must be between 16 and 4096")
	}
	raw := make([]byte, (length*3+3)/4)
	defer clear(raw)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	out := make([]byte, base64.RawURLEncoding.EncodedLen(len(raw)))
	base64.RawURLEncoding.Encode(out, raw)
	return out[:length], nil
}

// readValue reads the value of secret set: --file, else a hidden prompt on a
// terminal, else all of stdin. ok is false when there is no value to set.
func readValue(cmd *cobra.Command, file string, required bool) (value []byte, ok bool, err error) {
	switch {
	case file != "":
		value, err = os.ReadFile(file)
		if err != nil {
			return nil, false, err
		}
	case inputIsTerminal(cmd):
		if !required {
			return nil, false, nil
		}
		fmt.Fprint(cmd.ErrOrStderr(), "Value (hidden): ")
		value, err = term.ReadPassword(int(cmd.InOrStdin().(*os.File).Fd()))
		fmt.Fprintln(cmd.ErrOrStderr())
		if err != nil {
			return nil, false, fmt.Errorf("read the value: %w", err)
		}
	default:
		value, err = io.ReadAll(io.LimitReader(cmd.InOrStdin(), model.SecretMaxValue+2))
		if err != nil {
			return nil, false, fmt.Errorf("read the value from stdin: %w", err)
		}
		// One trailing newline comes from echo or a heredoc, not from the value.
		if v, cut := bytes.CutSuffix(value, []byte("\n")); cut {
			value, _ = bytes.CutSuffix(v, []byte("\r"))
		}
	}
	if len(value) == 0 {
		if required {
			return nil, false, errors.New("the value is empty: pipe it on stdin or use --file <path> or --generate")
		}
		return nil, false, nil
	}
	if len(value) > model.SecretMaxValue {
		clear(value)
		return nil, false, fmt.Errorf("the value is larger than %d KiB", model.SecretMaxValue>>10)
	}
	return value, true, nil
}

// encodeValue returns the request form of value: text, or base64 for binary.
func encodeValue(value []byte) (string, string) {
	if utf8.Valid(value) && !bytes.ContainsRune(value, 0) {
		return string(value), model.EncodingText
	}
	return base64.StdEncoding.EncodeToString(value), model.EncodingBase64
}

func secretSetCmd() *cobra.Command {
	var (
		file, desc, expires string
		tags                []string
		generate, clearExp  bool
		totp, plain         bool
		length              int
	)
	cmd := &cobra.Command{
		Use:   "set <name>",
		Short: "Create a secret or give it a new version. The value comes from stdin, --file or --generate",
		Long: `Create a secret, or give an existing secret a new version or new metadata.

The value never goes on the command line, so it does not stay in the shell history or the process list.
Give it on stdin, with --file <path>, or make a random value with --generate.
On a terminal, set asks for the value without showing it. One trailing newline on stdin is removed.

With --totp the value is a TOTP seed: an otpauth://totp/ URI or a base32 seed.
The relay checks it and keeps it as an otpauth URI (default SHA1, 6 digits, 30 s).
--plain makes a TOTP secret plain again on a new version.`,
		Example: `  printf %s "$DB_PASSWORD" | knoll secret set db-password --tag prod
  knoll secret set tls-key --file ./tls.key --expires 2027-01-01
  knoll secret set api-token --generate --length 40
  knoll secret set db-password --description "Main database" --expires 90d
  printf %s "$TOTP_URI" | knoll secret set github-otp --totp`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return errors.New("secret set takes no value argument: the value would stay in the shell history. Pipe it on stdin, or use --file <path> or --generate")
			}
			if len(args) == 0 {
				return errors.New("give the name of the secret")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if !authz.ValidSecretName(name) {
				return fmt.Errorf("secret name %q: use 1 to 64 letters, digits, '.', '_' or '-'", name)
			}
			if totp && plain {
				return errors.New("give only one of --totp or --plain")
			}
			if totp && generate {
				return errors.New("--totp needs a TOTP seed from stdin or --file, not --generate")
			}
			kind := ""
			switch {
			case totp:
				kind = model.SecretKindTOTP
			case plain:
				kind = model.SecretKindPlain
			}
			if generate && file != "" {
				return errors.New("give only one of --generate or --file")
			}
			if clearExp && expires != "" {
				return errors.New("give only one of --expires or --clear-expiry")
			}
			var expAt *time.Time
			if expires != "" {
				t, err := parseExpiry(expires, time.Now())
				if err != nil {
					return err
				}
				expAt = &t
			}
			return secretRun(func(cmd *cobra.Command, c *apiclient.Client, team string, _ []string) error {
				ctx := cmd.Context()
				_, err := c.GetSecret(ctx, team, name)
				exists := err == nil
				if err != nil && !apiclient.IsNotFound(err) {
					return err
				}
				metaChanged := cmd.Flags().Changed("description") || cmd.Flags().Changed("tag") || expAt != nil || clearExp
				var value []byte
				var hasValue bool
				if generate {
					if value, err = generateValue(length); err != nil {
						return err
					}
					hasValue = true
				} else if value, hasValue, err = readValue(cmd, file, !exists || !metaChanged || kind != ""); err != nil {
					return err
				}
				defer clear(value)
				var s *model.Secret
				if !exists {
					v, enc := encodeValue(value)
					s, err = c.CreateSecret(ctx, team, model.SecretCreateRequest{Name: name, Description: desc, Tags: tags, Value: v, Encoding: enc, ExpiresAt: expAt, Kind: kind})
				} else {
					req := model.SecretUpdateRequest{ExpiresAt: expAt, ClearExpiry: clearExp}
					if cmd.Flags().Changed("description") {
						req.Description = &desc
					}
					if cmd.Flags().Changed("tag") {
						t := emptyIfNil(tags)
						req.Tags = &t
					}
					if hasValue {
						v, enc := encodeValue(value)
						req.Value, req.Encoding, req.Kind = &v, enc, kind
					}
					s, err = c.UpdateSecret(ctx, team, name, req)
				}
				if err != nil {
					return err
				}
				if cli.json {
					return printJSON(cmd.OutOrStdout(), s)
				}
				switch {
				case !exists && s.Kind == model.SecretKindTOTP:
					fmt.Fprintf(cmd.OutOrStdout(), "Created TOTP secret %s (version %d). Show a code with: knoll secret otp %s\n", s.Name, s.Version, s.Name)
				case !exists:
					fmt.Fprintf(cmd.OutOrStdout(), "Created secret %s (version %d, %d bytes).\n", s.Name, s.Version, s.Size)
				case hasValue && s.Kind == model.SecretKindTOTP:
					fmt.Fprintf(cmd.OutOrStdout(), "TOTP secret %s has a new version %d.\n", s.Name, s.Version)
				case hasValue:
					fmt.Fprintf(cmd.OutOrStdout(), "Secret %s has a new version %d (%d bytes). Running dens get it at their next start.\n", s.Name, s.Version, s.Size)
				default:
					fmt.Fprintf(cmd.OutOrStdout(), "Updated the metadata of secret %s.\n", s.Name)
				}
				if generate {
					fmt.Fprintf(cmd.OutOrStdout(), "The value is a random %d-character value. Show it with: knoll secret get %s --reveal\n", length, s.Name)
				}
				return nil
			})(cmd, args)
		},
	}
	f := cmd.Flags()
	f.StringVar(&file, "file", "", "read the value from this file")
	f.BoolVar(&generate, "generate", false, "make a random URL-safe value (it is not printed)")
	f.IntVar(&length, "length", 32, "characters of the --generate value")
	f.StringVar(&desc, "description", "", "what the secret is for")
	f.StringArrayVar(&tags, "tag", nil, "tag (repeatable). Rules on secret-tag:<tag> match it")
	f.StringVar(&expires, "expires", "", "expiry: a date like 2027-01-01 or days like 30d")
	f.BoolVar(&clearExp, "clear-expiry", false, "remove the expiry")
	f.BoolVar(&totp, "totp", false, "the value is a TOTP seed: an otpauth://totp/ URI or a base32 seed")
	f.BoolVar(&plain, "plain", false, "make a TOTP secret plain again (needs a new value)")
	return cmd
}

func secretOTPCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "otp <name>",
		Short: "Show the current code of a TOTP secret (needs use, writes an audit entry)",
		Long: `Show the current code of a TOTP secret. It needs the use action, not read: you get a short-lived code, never the seed.
The relay writes an audit entry (otp_show).

stdout gets only the code, for scripts. stderr tells how long the code stays valid.
With fewer than 3 s left, the relay waits for the next code.`,
		Example: `  knoll secret otp github-otp
  CODE=$(knoll secret otp github-otp)
  knoll secret otp github-otp --json`,
		Args: cobra.ExactArgs(1),
		RunE: secretRun(func(cmd *cobra.Command, c *apiclient.Client, team string, args []string) error {
			o, err := c.SecretOTP(cmd.Context(), team, args[0])
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), o)
			}
			fmt.Fprintln(cmd.OutOrStdout(), o.Code)
			fmt.Fprintf(cmd.ErrOrStderr(), "valid for %d s\n", o.ExpiresIn)
			return nil
		}),
	}
}

func secretRmCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:     "rm <name>",
		Aliases: []string{"remove", "delete"},
		Short:   "Delete a secret and all its versions",
		Long: `Delete a secret and all its versions. Dens that use it cannot start until you attach another secret.
Type the name of the secret to confirm, or add --yes.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if !yes {
				if !inputIsTerminal(cmd) {
					return fmt.Errorf("add --yes to delete secret %s", name)
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "This deletes secret %s and all its versions. Dens that use it cannot start.\nType the name of the secret to confirm: ", name)
				a, err := readLine(cmd)
				if err != nil {
					return err
				}
				if strings.TrimSpace(a) != name {
					return errors.New("canceled: the name does not match")
				}
			}
			return secretRun(func(cmd *cobra.Command, c *apiclient.Client, team string, _ []string) error {
				if err := c.DeleteSecret(cmd.Context(), team, name); err != nil {
					return err
				}
				if !cli.json {
					fmt.Fprintf(cmd.OutOrStdout(), "Deleted secret %s.\n", name)
				}
				return nil
			})(cmd, args)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return cmd
}

func secretVersionsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "versions <name>",
		Short: "List the kept versions of a secret",
		Args:  cobra.ExactArgs(1),
		RunE: secretRun(func(cmd *cobra.Command, c *apiclient.Client, team string, args []string) error {
			vs, err := c.SecretVersions(cmd.Context(), team, args[0])
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), vs)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "VERSION\tSIZE\tCREATED\tBY\tCURRENT")
			for _, v := range vs {
				by := "-"
				if v.CreatedBy != nil {
					by = v.CreatedBy.Email
				}
				cur := ""
				if v.Current {
					cur = "*"
				}
				fmt.Fprintf(tw, "%d\t%d\t%s\t%s\t%s\n", v.Version, v.Size, age(v.CreatedAt), by, cur)
			}
			return tw.Flush()
		}),
	}
}

func secretRestoreCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "restore <name> <version>",
		Short:   "Make a new version with the value of an old version",
		Example: `  knoll secret restore db-password 3`,
		Args:    cobra.ExactArgs(2),
		RunE: secretRun(func(cmd *cobra.Command, c *apiclient.Client, team string, args []string) error {
			v, err := strconv.Atoi(args[1])
			if err != nil || v < 1 {
				return fmt.Errorf("version %q: give a number like 3", args[1])
			}
			s, err := c.RestoreSecret(cmd.Context(), team, args[0], v)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), s)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Secret %s has a new version %d with the value of version %d.\n", s.Name, s.Version, v)
			return nil
		}),
	}
}

// ruleSentence reads a rule as a sentence, for example "group:ops: allow use on secret:db".
func ruleSentence(n *ruleNames, r model.Rule) string {
	return fmt.Sprintf("%s: %s %s on %s", n.show(r.Subject), r.Effect, strings.Join(r.Actions, ", "), n.show(r.Resource))
}

func secretAccessCmd() *cobra.Command {
	var subject, allow, deny, remove, note string
	cmd := &cobra.Command{
		Use:   "access <name>",
		Short: "Show who may do what with a secret, or change its rules",
		Long: `Without flags, access shows the rules that match the secret and the actions of each member.
--allow or --deny with --subject adds a rule on secret:<name>. --remove <rule id> removes one.
Owners and managers may do everything. A matching deny wins over an allow.`,
		Example: `  knoll secret access db-password
  knoll secret access db-password --allow use --subject group:ops
  knoll secret access db-password --deny read --subject user:bob@example.com
  knoll secret access db-password --remove r12`,
		Args: cobra.ExactArgs(1),
		RunE: secretRun(func(cmd *cobra.Command, c *apiclient.Client, team string, args []string) error {
			ctx, name := cmd.Context(), args[0]
			names := &ruleNames{ctx: ctx, c: c, team: team}
			w := cmd.OutOrStdout()
			switch {
			case remove != "":
				if allow != "" || deny != "" {
					return errors.New("give --remove alone")
				}
				if err := c.DeleteSecretRule(ctx, team, name, remove); err != nil {
					return err
				}
				if !cli.json {
					fmt.Fprintf(w, "Removed rule %s.\n", remove)
				}
				return nil
			case allow != "" || deny != "":
				if allow != "" && deny != "" {
					return errors.New("give only one of --allow or --deny")
				}
				if subject == "" {
					return errors.New("--subject is required: user:<email>, group:<name>, role:<role> or everyone")
				}
				req := model.RuleRequest{Effect: "allow", Actions: splitList(allow), Resource: "secret:" + name, Note: note}
				if deny != "" {
					req.Effect, req.Actions = "deny", splitList(deny)
				}
				if err := checkSecretActions(req.Actions); err != nil {
					return err
				}
				var err error
				if req.Subject, err = names.subject(subject); err != nil {
					return err
				}
				r, err := c.CreateSecretRule(ctx, team, name, req)
				if err != nil {
					return err
				}
				if cli.json {
					return printJSON(w, r)
				}
				fmt.Fprintf(w, "Added rule %s: %s.\n", r.ID, ruleSentence(names, *r))
				return nil
			}
			a, err := c.SecretAccess(ctx, team, name)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(w, a)
			}
			fmt.Fprintf(w, "Member defaults on secrets: %s\n\nRules:\n", dash(strings.Join(a.Defaults, ", ")))
			if len(a.Rules) == 0 {
				fmt.Fprintln(w, "  none")
			}
			for _, r := range a.Rules {
				fmt.Fprintf(w, "  %s  %s\n", r.ID, ruleSentence(names, r))
			}
			fmt.Fprintln(w, "\nMembers:")
			tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "  EMAIL\tROLE\tGROUPS\tMAY")
			names.load()
			for _, m := range a.Members {
				groups := make([]string, len(m.Groups))
				for i, id := range m.Groups {
					groups[i] = id
					for _, g := range names.groups {
						if g.ID == id {
							groups[i] = g.Name
						}
					}
				}
				fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", m.User.Email, m.Role, dash(strings.Join(groups, ",")), dash(strings.Join(m.Actions, ",")))
			}
			return tw.Flush()
		}),
	}
	f := cmd.Flags()
	f.StringVar(&subject, "subject", "", "who: user:<email>, group:<name>, role:<role> or everyone")
	f.StringVar(&allow, "allow", "", "comma-separated actions to allow: list, use, read, write, delete, manage")
	f.StringVar(&deny, "deny", "", "comma-separated actions to deny")
	f.StringVar(&remove, "remove", "", "id of a rule on this secret to remove")
	f.StringVar(&note, "note", "", "why the rule exists")
	return cmd
}

func printSecretAudit(w io.Writer, entries []model.SecretAuditEntry) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "WHEN\tSECRET\tACTION\tVERSION\tBY\tDEN\tDETAIL")
	for _, e := range entries {
		by := dash(e.NodeID)
		if e.User != nil {
			by = e.User.Email
		}
		ver := "-"
		if e.Version > 0 {
			ver = strconv.Itoa(e.Version)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", e.At.Local().Format("2006-01-02 15:04:05"), e.Secret, e.Action, ver, by, dash(e.DenID), dash(e.Detail))
	}
	return tw.Flush()
}

func secretAuditCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "audit [name]",
		Short: "Show the audit log of a secret, or of all secrets of the team (owner or manager)",
		Args:  cobra.MaximumNArgs(1),
		RunE: secretRun(func(cmd *cobra.Command, c *apiclient.Client, team string, args []string) error {
			var (
				entries []model.SecretAuditEntry
				err     error
			)
			if len(args) == 1 {
				entries, err = c.SecretAudit(cmd.Context(), team, args[0], limit)
			} else {
				entries, err = c.TeamSecretAudit(cmd.Context(), team, limit)
			}
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), entries)
			}
			return printSecretAudit(cmd.OutOrStdout(), entries)
		}),
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "entries to show, newest first (default 200, at most 1000)")
	return cmd
}

// parseSecretEnv reads NAME=secret[@version].
func parseSecretEnv(s string) (model.SecretRef, error) {
	env, ref, ok := strings.Cut(s, "=")
	if !ok || env == "" || ref == "" {
		return model.SecretRef{}, fmt.Errorf("--secret-env %q: write NAME=secret or NAME=secret@version", s)
	}
	r, err := parseSecretVersion("--secret-env", ref)
	r.Env = env
	return r, err
}

// parseSecretFile reads secret[@version][:filename].
func parseSecretFile(s string) (model.SecretRef, error) {
	ref, file, _ := strings.Cut(s, ":")
	r, err := parseSecretVersion("--secret-file", ref)
	if err != nil {
		return r, err
	}
	if file == "" {
		file = r.Secret
	}
	if !authz.ValidSecretName(file) {
		return r, fmt.Errorf("--secret-file %q: the file name %q may have letters, digits, '.', '_' and '-' only", s, file)
	}
	r.File = file
	return r, nil
}

func parseSecretVersion(flag, s string) (model.SecretRef, error) {
	name, ver, hasVer := strings.Cut(s, "@")
	if !authz.ValidSecretName(name) {
		return model.SecretRef{}, fmt.Errorf("%s: %q is not a valid secret name", flag, name)
	}
	r := model.SecretRef{Secret: name}
	if hasVer {
		v, err := strconv.Atoi(ver)
		if err != nil || v < 1 {
			return r, fmt.Errorf("%s: version %q of secret %s is not a number like 3", flag, ver, name)
		}
		r.Version = v
	}
	return r, nil
}

// parseSecretRefs reads the --secret-env and --secret-file flags.
func parseSecretRefs(envs, files []string) ([]model.SecretRef, error) {
	var out []model.SecretRef
	for _, e := range envs {
		r, err := parseSecretEnv(e)
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(r.Env, "KNOLL_") {
			return nil, fmt.Errorf("--secret-env %s: names that start with KNOLL_ are for Knoll", r.Env)
		}
		if slices.ContainsFunc(out, func(x model.SecretRef) bool { return x.Env == r.Env }) {
			return nil, fmt.Errorf("--secret-env %s is given twice", r.Env)
		}
		out = append(out, r)
	}
	for _, f := range files {
		r, err := parseSecretFile(f)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(out, func(x model.SecretRef) bool { return x.File == r.File }) {
			return nil, fmt.Errorf("--secret-file: the file %s is given twice", r.File)
		}
		out = append(out, r)
	}
	if len(out) > model.SecretMaxRefs {
		return nil, fmt.Errorf("a den takes at most %d secrets", model.SecretMaxRefs)
	}
	return out, nil
}

// describeRef reads a secret ref, for example "db-password@3 as env DB_PASSWORD".
func describeRef(r model.SecretRef) string {
	s := r.Secret
	if r.Version > 0 {
		s += "@" + strconv.Itoa(r.Version)
	}
	if r.Env != "" {
		return s + " as env " + r.Env
	}
	return s + " as file " + model.SecretsDir + "/" + r.File
}

func denSecretsCmd() *cobra.Command {
	var (
		envs, files []string
		clearAll    bool
	)
	cmd := &cobra.Command{
		Use:   "secrets <den>",
		Short: "Show or replace the team secrets attached to a den",
		Long: `Without flags, secrets shows the attached secrets. With --secret-env and --secret-file
it replaces the whole list. --clear detaches all. Changes apply on the next start of the den.
Env secrets are in ` + model.SecretsEnvFile + `, which login shells read. File secrets are in ` + model.SecretsDir + `.`,
		Example: `  knoll den secrets dev
  knoll den secrets dev --secret-env DB_PASSWORD=db-password --secret-file tls-key@2:server.key
  knoll den secrets dev --clear`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			refs, err := parseSecretRefs(envs, files)
			if err != nil {
				return err
			}
			if clearAll && len(refs) > 0 {
				return errors.New("give --clear alone")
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
			if clearAll || len(refs) > 0 {
				if b, err = c.PutDenSecrets(ctx, apiclient.NodeRef(n), b.ID, refs); err != nil {
					return err
				}
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), emptyIfNil(b.Secrets))
			}
			w := cmd.OutOrStdout()
			if len(b.Secrets) == 0 {
				fmt.Fprintf(w, "Den %s has no secrets.\n", b.Name)
			} else {
				fmt.Fprintf(w, "Den %s gets these secrets at each start:\n", b.Name)
				for _, r := range b.Secrets {
					fmt.Fprintf(w, "  %s\n", describeRef(r))
				}
			}
			if clearAll || len(refs) > 0 {
				fmt.Fprintln(w, "The change applies on the next start.")
			}
			return nil
		},
	}
	addSecretRefFlags(cmd, &envs, &files)
	cmd.Flags().BoolVar(&clearAll, "clear", false, "detach all secrets")
	return cmd
}

func addSecretRefFlags(cmd *cobra.Command, envs, files *[]string) {
	f := cmd.Flags()
	f.StringArrayVar(envs, "secret-env", nil, "team secret as env variable NAME=secret[@version] (repeatable)")
	f.StringArrayVar(files, "secret-file", nil, "team secret as a file in "+model.SecretsDir+": secret[@version][:filename] (repeatable)")
}

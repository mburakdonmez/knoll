package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/server"
)

type loginOptions struct {
	relay     string
	password  bool
	device    bool
	token     string
	apiToken  string
	email     string
	signup    bool
	name      string
	open      bool
	insecure  bool
	inviteTok string
	setupCode string
}

func loginCommand() *cobra.Command {
	var o loginOptions
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Sign in to a relay and save the session as a profile",
		Long: `Sign in to a relay and save the session as a profile in $KNOLL_HOME/profiles.json.

Login forms:
  --device            confirm the sign-in in a browser (default on a terminal)
  --password          email and password (env KNOLL_PASSWORD, else a prompt or one line of stdin)
  --token wl_...      a one-time login token from "knoll login-token create" or the web UI
  --api-token wt_...  a long-lived API token (CI, agents)

The new profile becomes the current one.`,
		Example: `  knoll login --relay https://relay.example.com
  knoll login --relay https://relay.example.com --password --email me@example.com
  knoll login --relay https://relay.example.com --token wl_0123...
  KNOLL_PASSWORD=... knoll login --relay https://relay.example.com --email me@example.com --signup`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			return runLogin(ctx, cmd, o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.relay, "relay", "", "relay base URL (default: the relay of the selected profile)")
	f.BoolVar(&o.password, "password", false, "sign in with email and password")
	f.BoolVar(&o.device, "device", false, "confirm the sign-in in a browser")
	f.StringVar(&o.token, "token", "", "one-time login token (wl_...)")
	f.StringVar(&o.apiToken, "api-token", "", "API token (wt_...)")
	f.StringVar(&o.email, "email", "", "account email (password login)")
	f.BoolVar(&o.signup, "signup", false, "create the account first (password login)")
	f.StringVar(&o.inviteTok, "invite", "", "invite token to accept at sign-up")
	f.StringVar(&o.setupCode, "setup-code", "", "owner setup code: the first sign-up on a relay without owner needs it")
	f.StringVar(&o.name, "name", "", "profile name (default <email>@<relay host>)")
	f.BoolVar(&o.open, "open", false, "open the confirmation link in the default browser (device login)")
	f.BoolVar(&o.insecure, "insecure-relay", false, "allow an http:// relay URL that is not loopback (env KNOLL_INSECURE_RELAY)")
	f.StringVar(&cli.home, "home", "", "Knoll home directory (env KNOLL_HOME, default ~/.knoll)")
	f.BoolVar(&cli.json, "json", false, "print the profile as JSON")
	return cmd
}

func insecureEnv() bool {
	v := strings.ToLower(os.Getenv("KNOLL_INSECURE_RELAY"))
	return v == "1" || v == "true" || v == "yes"
}

func loginMethod(o loginOptions, tty bool) (string, error) {
	var set []string
	if o.password {
		set = append(set, "--password")
	}
	if o.device {
		set = append(set, "--device")
	}
	if o.token != "" {
		set = append(set, "--token")
	}
	if o.apiToken != "" {
		set = append(set, "--api-token")
	}
	switch {
	case len(set) > 1:
		return "", fmt.Errorf("choose one login form, not %s", strings.Join(set, " and "))
	case o.password, o.signup, o.email != "" && !o.device:
		if o.device || o.token != "" || o.apiToken != "" {
			return "", errors.New("--email and --signup are for the password login")
		}
		return "password", nil
	case o.device:
		return "device", nil
	case o.token != "":
		return "token", nil
	case o.apiToken != "":
		return "api-token", nil
	case os.Getenv("KNOLL_PASSWORD") != "":
		return "password", nil
	case tty:
		return "device", nil
	}
	return "", errors.New("choose a login form: --device, --password --email <email>, --token wl_... or --api-token wt_...")
}

func runLogin(ctx context.Context, cmd *cobra.Command, o loginOptions) error {
	method, err := loginMethod(o, inputIsTerminal(cmd))
	if err != nil {
		return err
	}
	home, err := homePath()
	if err != nil {
		return err
	}
	store, err := profiles.Open(home)
	if err != nil {
		return err
	}
	relay := o.relay
	if relay == "" {
		p, err := selectedProfile(store)
		if err != nil {
			return errors.New("--relay is required: Knoll has no default relay")
		}
		relay = p.RelayURL
	}
	if relay, err = apiclient.NormalizeRelayURL(relay, o.insecure || insecureEnv()); err != nil {
		return err
	}
	c := apiclient.New(relay, "")
	errOut := cmd.ErrOrStderr()

	var sess *model.Session
	switch method {
	case "password":
		email := o.email
		if email == "" {
			if email, err = prompt(cmd, "Email: ", "--email"); err != nil {
				return err
			}
		}
		pw, err := readSecret(cmd, "KNOLL_PASSWORD", "Password for "+email+": ")
		if err != nil {
			return err
		}
		cr := model.Credentials{Email: email, Password: pw, Client: clientName(), Invite: o.inviteTok, SetupCode: o.setupCode}
		if o.signup {
			sess, err = c.Signup(ctx, cr)
		} else {
			sess, err = c.Login(ctx, cr)
		}
		if err != nil {
			return err
		}
	case "device":
		d, err := c.DeviceStart(ctx, model.DeviceAuthRequest{Client: clientName()})
		if err != nil {
			return err
		}
		fmt.Fprintf(errOut, "To sign in, open this link in a browser where you are signed in to %s:\n\n  %s\n\n", relay, d.VerificationURIComplete)
		fmt.Fprintf(errOut, "Make sure that the page shows the code %s. The link expires in %d minutes.\n", d.UserCode, max(d.ExpiresIn/60, 1))
		if o.open {
			if err := openBrowser(d.VerificationURIComplete); err != nil {
				fmt.Fprintln(errOut, "warning:", err)
			}
		}
		fmt.Fprintln(errOut, "Waiting for the confirmation...")
		if sess, err = c.DeviceWait(ctx, d); err != nil {
			return err
		}
	case "token":
		if !strings.HasPrefix(o.token, "wl_") {
			return errors.New("--token takes a one-time login token that starts with wl_ (for an API token use --api-token)")
		}
		if sess, err = c.TokenLogin(ctx, model.TokenLoginRequest{Token: o.token, Client: clientName()}); err != nil {
			return err
		}
	case "api-token":
		if !strings.HasPrefix(o.apiToken, "wt_") {
			return errors.New("--api-token takes an API token that starts with wt_")
		}
		sess = &model.Session{Token: o.apiToken}
	}

	ac := apiclient.New(relay, sess.Token)
	me, err := ac.Me(ctx)
	if err != nil {
		return fmt.Errorf("check the new session: %w", err)
	}
	if me.User == nil {
		return fmt.Errorf("%s did not answer as a relay: is the URL right?", relay)
	}
	name := o.name
	if name == "" {
		name = profileName() // signing in again to the selected profile keeps its name
	}
	if name == "" {
		name = profiles.DefaultName(me.User.Email, relay)
	}
	e := profiles.Entry{Profile: model.Profile{Name: name, RelayURL: relay, User: *me.User, ExpiresAt: sess.ExpiresAt, Valid: true}, Session: sess.Token}
	if me.Team != nil {
		e.Team = me.Team.ID
	}
	old, oldErr := store.Get(name)
	if err := store.Put(e); err != nil {
		return err
	}
	if err := store.Use(name); err != nil {
		return err
	}
	if oldErr == nil && old.Session != e.Session && !strings.HasPrefix(old.Session, "wt_") {
		// The replaced session is no longer stored anywhere: end it on its relay.
		_ = apiclient.New(old.RelayURL, old.Session).Logout(context.WithoutCancel(ctx))
	}
	e.Current = true
	if cli.json {
		return printJSON(cmd.OutOrStdout(), e.Profile)
	}
	team := "no team yet: create one with `knoll team create <name>`"
	if me.Team != nil {
		team = me.Team.Name
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Signed in to %s as %s.\nProfile: %s (current)\nTeam:    %s\n", relay, me.User.Email, name, team)
	return nil
}

// selectedProfile is --profile (or KNOLL_PROFILE), else the current profile.
func selectedProfile(store *profiles.Store) (profiles.Entry, error) {
	if n := profileName(); n != "" {
		return store.Get(n)
	}
	return store.Current()
}

func openStore() (*profiles.Store, error) {
	home, err := homePath()
	if err != nil {
		return nil, err
	}
	return profiles.Open(home)
}

// localHub returns the client of a running local hub, or nil.
func localHub(ctx context.Context) *apiclient.Client {
	if cli.url != "" {
		return nil
	}
	home, err := homePath()
	if err != nil {
		return nil
	}
	c, err := apiclient.FromHome(home)
	if err != nil {
		return nil
	}
	hctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if !c.Healthy(hctx) {
		return nil
	}
	return c
}

// confirmSignOut asks before the hub deletes the dens of the links of these profiles. Without a hub (nil)
// the links stay, and it only says so. Give the same hub to signOut: a second lookup could find a new server.
// Give the result to signOut too: it is what the command counted, or nil when there is nothing to compare.
func confirmSignOut(ctx context.Context, cmd *cobra.Command, hub *apiclient.Client, yes bool, targets []profiles.Entry) (*signOutLinks, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(targets))
	quoted := make([]string, 0, len(targets))
	for _, p := range targets {
		names = append(names, p.Name)
		quoted = append(quoted, strconv.Quote(p.Name))
	}
	if hub == nil {
		return nil, printKeptLinks(cmd, names)
	}
	if yes {
		return nil, nil
	}
	of, question := "the profile", fmt.Sprintf("Sign out of profile %s and remove it?", quoted[0])
	if len(names) > 1 {
		of, question = "these profiles", fmt.Sprintf("Sign out of %d profiles (%s) and remove them?", len(names), strings.Join(quoted, ", "))
	}
	var warning string
	counted, err := readSignOutLinks(ctx, hub, names)
	if err != nil {
		warning = fmt.Sprintf("Knoll cannot read the node links of this machine (%v), so the number of dens is not known. ", visibleError{err}) +
			deletesDens("all dens of the links of "+of, "them")
	} else if warning = counted.warning(); warning == "" {
		counted.fresh = len(names) == 1 // the sign-out follows at once
		return counted, nil
	}
	return counted, confirm(cmd, false, warning+"This also removes all links of "+of+", so this machine leaves their teams. "+question)
}

// signOutLinks are the links that go with some profiles, and the ids of their dens by link id (no entry: not known).
type signOutLinks struct {
	links []model.NodeLink
	dens  map[string][]string
	fresh bool // check does not read the links again
}

// densOf are the ids of the dens of all links of the profile, or nil when they are not known.
func (s *signOutLinks) densOf(profile string) []string {
	if s == nil {
		return nil
	}
	ids := []string{}
	for _, l := range s.links {
		if l.Profile != profile {
			continue
		}
		dens, ok := s.dens[l.ID]
		if !ok {
			return nil
		}
		ids = append(ids, dens...)
	}
	return ids
}

func readSignOutLinks(ctx context.Context, hub *apiclient.Client, names []string) (*signOutLinks, error) {
	links, err := hub.Links(ctx)
	if err != nil {
		return nil, err
	}
	links = linksOf(links, names)
	return &signOutLinks{links: links, dens: linkDens(ctx, hub, links)}, nil
}

// linksOf keeps the links that belong to one of these profiles.
func linksOf(links []model.NodeLink, names []string) []model.NodeLink {
	return slices.DeleteFunc(links, func(l model.NodeLink) bool { return !slices.Contains(names, l.Profile) })
}

// profileLinkName describes a link. The names can come from a relay, so quotes show where they end.
func profileLinkName(l model.NodeLink) string {
	team, cut := []rune(dash(l.TeamName)), ""
	if len(team) > maxLabel {
		team, cut = team[:maxLabel], "…"
	}
	return fmt.Sprintf("link %s (team %s%s on %s, profile %s)", l.ID, strconv.Quote(string(team)), cut, visible(l.RelayURL), strconv.Quote(l.Profile))
}

// warning names the links that have dens or an unknown number of them, and the total. "": no den.
func (s *signOutLinks) warning() string {
	var warning string
	named, total, unknown := 0, 0, false
	for _, l := range s.links {
		n := countDens(s.dens, l.ID)
		if n == 0 {
			continue
		}
		warning += densOfLink(n, profileLinkName(l))
		named++
		total += n
		unknown = unknown || n == densUnknown
	}
	switch {
	case named == 0:
		return ""
	case unknown && named == 1:
		return warning + deletesDens("all dens of the link", "them")
	case unknown:
		return warning + deletesDens("all dens of these links", "them")
	case total == 1:
		return warning + deletesDens("it", "it")
	}
	return warning + deletesDens(fmt.Sprintf("these %d dens", total), "them")
}

// check fails when the hub now has a link or a den of the profile that the command did not count: someone can
// add one while the question is open or while another profile goes. s is nil when there is nothing to compare.
func (s *signOutLinks) check(ctx context.Context, hub *apiclient.Client, profile string) error {
	if s == nil || s.fresh {
		return nil
	}
	now, err := readSignOutLinks(ctx, hub, []string{profile})
	if err != nil {
		return fmt.Errorf("the profile is not removed: Knoll cannot read the node links of this machine again (%w). Run the command again", err)
	}
	for _, l := range now.links {
		if !slices.ContainsFunc(s.links, func(o model.NodeLink) bool { return o.ID == l.ID }) {
			return fmt.Errorf("the profile is not removed: %s is new, and the command did not ask about it. Run the command again, or add --yes to delete all dens of the profile", profileLinkName(l))
		}
		counted, ok := s.dens[l.ID]
		if !ok {
			continue // the question said that the number is not known
		}
		dens, ok := now.dens[l.ID]
		if !ok {
			return fmt.Errorf("the profile is not removed: Knoll cannot count the dens of %s again. Run the command again", profileLinkName(l))
		}
		if slices.ContainsFunc(dens, func(id string) bool { return !slices.Contains(counted, id) }) {
			return fmt.Errorf("the profile is not removed: %s has a new den, and the command did not ask about it. Run the command again, or add --yes to delete all dens of the profile", profileLinkName(l))
		}
	}
	return nil
}

// printKeptLinks says on stderr which links a sign-out without a running server leaves on this machine.
func printKeptLinks(cmd *cobra.Command, names []string) error {
	home, err := homePath()
	if err != nil {
		return err
	}
	w := cmd.ErrOrStderr()
	links, err := server.ReadLinks(home)
	if err != nil {
		fmt.Fprintf(w, "No running `knoll serve` answered, so all node links and their dens stay. Knoll cannot read the node links of this machine: %v\n", err)
		return nil
	}
	if links = linksOf(links, names); len(links) == 0 {
		return nil
	}
	fmt.Fprintln(w, "No running `knoll serve` answered, so these node links and their dens stay:")
	for _, l := range links {
		fmt.Fprintln(w, "  "+profileLinkName(l))
	}
	fmt.Fprintln(w, "To remove a link and DELETE its dens, run `knoll link rm <link id>`.")
	return nil
}

// signOut ends a profile's session and removes the profile. A running local hub (else nil)
// does it, so it also deletes the node links that the profile created, with their dens.
// counted is the result of confirmSignOut. Each profile needs a new check, because the profile before it can take long.
func signOut(ctx context.Context, hub *apiclient.Client, store *profiles.Store, p profiles.Entry, counted *signOutLinks) error {
	if ctx.Err() != nil {
		return errors.New("the profile is not removed: the command stopped before it")
	}
	if err := counted.check(ctx, hub, p.Name); err != nil {
		return err
	}
	if hub != nil {
		err := hub.DeleteProfile(ctx, p.Name, counted.densOf(p.Name))
		if err == nil {
			return nil
		}
		if !apiclient.IsNotFound(err) {
			return removalGoesOn(ctx, err)
		}
	}
	var warn error
	if !strings.HasPrefix(p.Session, "wt_") {
		if err := apiclient.New(p.RelayURL, p.Session).Logout(ctx); err != nil && !apiclient.IsUnauthorized(err) {
			warn = fmt.Errorf("the relay did not end the session (%w); the profile is removed anyway", err)
		}
	}
	if err := store.Remove(p.Name); err != nil {
		return err
	}
	return warn
}

// noteAfterSignOut returns noteWaitingDens for the links that get lost after this call: with --yes, a sign-out
// does not read the links of the profile. Without a hub, the links stay.
func noteAfterSignOut(ctx context.Context, cmd *cobra.Command, hub *apiclient.Client) func() {
	if hub == nil {
		return func() {}
	}
	before, _ := lostLinks(ctx, hub, "") // after an error, the note also names older lost links
	return func() {
		if ctx.Err() != nil {
			return // the error of the command says where to look
		}
		noteWaitingDens(ctx, cmd, hub, func(id string) bool {
			return !slices.ContainsFunc(before, func(l model.LostLink) bool { return l.ID == id })
		})
	}
}

// signOutError names the profile of an error. The text can come from a relay.
func signOutError(profile string, err error) error {
	return visibleError{fmt.Errorf("%s: %w", profile, err)}
}

func logoutCommand() *cobra.Command {
	var all, yes bool
	cmd := &cobra.Command{
		Use:   "logout",
		Short: "Sign out of the selected profile (--profile, else the current one) and remove it, its links and their dens",
		Long: `Sign out of a profile: the session ends on its relay and the profile is removed.
` + signOutLinksHelp + `

An API token profile is only removed: revoke the token with "knoll token rm".`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			store, err := openStore()
			if err != nil {
				return err
			}
			var targets []profiles.Entry
			if all {
				if targets, err = store.List(); err != nil {
					return err
				}
			} else {
				p, err := selectedProfile(store)
				if err != nil {
					return err
				}
				targets = []profiles.Entry{p}
			}
			hub := localHub(ctx)
			counted, err := confirmSignOut(ctx, cmd, hub, yes, targets)
			if err != nil {
				return err
			}
			defer noteAfterSignOut(ctx, cmd, hub)()
			var errs []error
			var done []string
			for _, p := range targets {
				if err := signOut(ctx, hub, store, p, counted); err != nil {
					errs = append(errs, signOutError(p.Name, err))
					// The profile can be gone after an error: the relay did not end the session.
					if _, err := store.Get(p.Name); !errors.Is(err, profiles.ErrNotFound) {
						continue
					}
				}
				done = append(done, p.Name)
			}
			if cli.json {
				if err := printJSON(cmd.OutOrStdout(), map[string]any{"signed_out": emptyIfNil(done)}); err != nil {
					return err
				}
			} else {
				for _, n := range done {
					fmt.Fprintf(cmd.OutOrStdout(), "Signed out of %s.\n", visible(n))
				}
				if len(targets) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "No profiles.")
				}
			}
			return errors.Join(errs...)
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "sign out of every profile")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	cmd.Flags().StringVar(&cli.home, "home", "", "Knoll home directory (env KNOLL_HOME, default ~/.knoll)")
	cmd.Flags().BoolVar(&cli.json, "json", false, "print JSON")
	return cmd
}

// signOutLinksHelp is the part of the help about links of `logout` and `profile rm`.
const signOutLinksHelp = `
When "knoll serve" runs, Knoll also removes the node links that the profile
created, and deletes all dens of these links, with all files in them. You cannot
undo this. The command shows these links and the number of dens and asks first.
If no den is deleted, it does not ask. Without a terminal, a sign-out that can
delete dens needs --yes.

When "knoll serve" does not run, the links and their dens stay. To remove a link
and its dens, use "knoll link rm".`

func profileCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "profile",
		Aliases: []string{"profiles"},
		Short:   "List, select, show, rename and remove the signed-in relay profiles",
	}
	pf := cmd.PersistentFlags()
	pf.StringVar(&cli.home, "home", "", "Knoll home directory (env KNOLL_HOME, default ~/.knoll)")
	pf.BoolVar(&cli.json, "json", false, "print JSON")

	var check bool
	ls := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the profiles",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			store, err := openStore()
			if err != nil {
				return err
			}
			entries, err := store.List()
			if err != nil {
				return err
			}
			list := make([]model.Profile, 0, len(entries))
			for _, e := range entries {
				p := e.Profile
				if check {
					_, err := apiclient.New(e.RelayURL, e.Session).Me(ctx)
					p.Valid = err == nil
				}
				list = append(list, p)
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), list)
			}
			if len(list) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No profiles. Sign in with `knoll login --relay <url>`.")
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			head := "CURRENT\tNAME\tRELAY\tUSER\tTEAM\tEXPIRES"
			if check {
				head += "\tVALID"
			}
			fmt.Fprintln(tw, head)
			for _, p := range list {
				cur := ""
				if p.Current {
					cur = "*"
				}
				exp := "-"
				if !p.ExpiresAt.IsZero() {
					exp = p.ExpiresAt.Local().Format("2006-01-02")
				}
				line := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s", cur, p.Name, p.RelayURL, p.User.Email, dash(p.Team), exp)
				if check {
					line += fmt.Sprintf("\t%v", p.Valid)
				}
				fmt.Fprintln(tw, line)
			}
			return tw.Flush()
		},
	}
	ls.Flags().BoolVar(&check, "check", false, "ask each relay whether the session still works")

	use := &cobra.Command{
		Use:   "use <profile>",
		Short: "Make a profile the current one",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := openStore()
			if err != nil {
				return err
			}
			if err := store.Use(args[0]); err != nil {
				return err
			}
			if cli.json {
				p, err := store.Get(args[0])
				if err != nil {
					return err
				}
				return printJSON(cmd.OutOrStdout(), p.Profile)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Current profile: %s\n", args[0])
			return nil
		},
	}

	show := &cobra.Command{
		Use:   "show [profile]",
		Short: "Show a profile and the teams of its user (default: the selected profile)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			store, err := openStore()
			if err != nil {
				return err
			}
			var p profiles.Entry
			if len(args) == 1 {
				p, err = store.Get(args[0])
			} else {
				p, err = selectedProfile(store)
			}
			if err != nil {
				return err
			}
			me, meErr := apiclient.New(p.RelayURL, p.Session).Me(ctx)
			prof := p.Profile
			prof.Valid = meErr == nil
			if cli.json {
				out := map[string]any{"profile": prof}
				if meErr == nil {
					out["teams"] = emptyIfNil(me.Teams)
				} else {
					out["error"] = meErr.Error()
				}
				return printJSON(cmd.OutOrStdout(), out)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Profile: %s", prof.Name)
			if prof.Current {
				fmt.Fprint(w, " (current)")
			}
			fmt.Fprintf(w, "\nRelay:   %s\nUser:    %s\n", prof.RelayURL, prof.User.Email)
			if strings.HasPrefix(p.Session, "wt_") {
				fmt.Fprintln(w, "Auth:    API token")
			} else if !prof.ExpiresAt.IsZero() {
				fmt.Fprintf(w, "Expires: %s\n", prof.ExpiresAt.Local().Format(time.RFC1123))
			}
			if meErr != nil {
				fmt.Fprintf(w, "Session: not valid (%v). Sign in again with `knoll login --profile %s`.\n", meErr, prof.Name)
				return nil
			}
			fmt.Fprintln(w, "Teams:")
			for _, tm := range me.Teams {
				mark := " "
				if tm.ID == prof.Team || (prof.Team == "" && me.Team != nil && me.Team.ID == tm.ID) {
					mark = "*"
				}
				fmt.Fprintf(w, "  %s %s (%s), role %s\n", mark, tm.Name, tm.Slug, tm.Role)
			}
			return nil
		},
	}

	rename := &cobra.Command{
		Use:   "rename <profile> <new name>",
		Short: "Rename a profile",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := openStore()
			if err != nil {
				return err
			}
			if err := store.Rename(args[0], args[1]); err != nil {
				return err
			}
			home, err := homePath()
			if err != nil {
				return err
			}
			if err := server.RenameProfileLinks(home, args[0], args[1]); err != nil {
				return fmt.Errorf("the profile is renamed, but its node links still name %s: %w", args[0], err)
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]string{"from": args[0], "to": args[1]})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Renamed profile %s to %s.\n", args[0], args[1])
			return nil
		},
	}

	var yes bool
	rm := &cobra.Command{
		Use:     "rm <profile>...",
		Aliases: []string{"remove"},
		Short:   "Sign out of profiles and remove them, their links and the dens of these links",
		Long: `Sign out of profiles: each session ends on its relay and the profile is removed.
` + signOutLinksHelp,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			store, err := openStore()
			if err != nil {
				return err
			}
			var errs []error
			var targets []profiles.Entry
			for _, name := range args {
				p, err := store.Get(name)
				if err != nil {
					errs = append(errs, signOutError(name, err))
				} else if !slices.ContainsFunc(targets, func(t profiles.Entry) bool { return t.Name == name }) {
					targets = append(targets, p)
				}
			}
			hub := localHub(ctx)
			counted, err := confirmSignOut(ctx, cmd, hub, yes, targets)
			if err != nil {
				return errors.Join(append(errs, err)...)
			}
			defer noteAfterSignOut(ctx, cmd, hub)()
			for _, p := range targets {
				if err := signOut(ctx, hub, store, p, counted); err != nil {
					errs = append(errs, signOutError(p.Name, err))
					continue
				}
				if !cli.json {
					fmt.Fprintf(cmd.OutOrStdout(), "Removed profile %s.\n", visible(p.Name))
				}
			}
			return errors.Join(errs...)
		},
	}
	rm.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	cmd.AddCommand(ls, use, show, rename, rm)
	return cmd
}

func loginTokenCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "login-token",
		Short: "One-time tokens that sign in another client",
	}
	addAccountFlags(cmd)
	cmd.AddCommand(&cobra.Command{
		Use:   "create",
		Short: "Print a one-time login token (valid 10 minutes, one use) and the command that uses it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, _, err := relayClient(ctx)
			if err != nil {
				return err
			}
			lt, err := c.CreateLoginToken(ctx)
			if err != nil {
				return err
			}
			command := fmt.Sprintf("knoll login --relay %s --token %s", c.BaseURL(), lt.Token)
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]any{"token": lt.Token, "expires_at": lt.ExpiresAt, "command": command})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\n\nOn the other machine, run this before %s:\n  %s\n",
				lt.Token, lt.ExpiresAt.Local().Format(time.Kitchen), command)
			return nil
		},
	})
	return cmd
}

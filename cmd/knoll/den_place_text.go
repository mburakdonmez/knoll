package main

import (
	"cmp"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/spf13/pflag"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// placeError is an error of a placer with safe text. The code of the API is after the problem: rest can end with a
// command to copy.
func placeError(code, problem, rest string) error {
	return ownLines{fmt.Errorf("%w%s", &apiclient.Error{Code: code, Message: problem}, rest)}
}

// serveHTTP is the step for a profile that the hub does not use.
const serveHTTP = "Start `knoll serve` with --insecure-relay or KNOLL_INSECURE_RELAY=1, only on a network that you trust."

// placeWords are the parts of the texts of a placer that depend on its command.
type placeWords struct {
	name    string // after `knoll den`
	noun    string // "run the same …", "add your --token to the …"
	into    string // before the team, for the command to run now
	nothing string // what an error did not do
}

var (
	createWords = placeWords{"create", "command", "create the den in", "Knoll made no den"}
	importWords = placeWords{"import", "import", "import into", "Knoll made no den and sent no data"}
)

func (pl *placer) warnLocal() {
	in := func(t *apiclient.LinkedTeam) bool { return t.Link != nil }
	is := "is linked to"
	if slices.ContainsFunc(pl.Teams, (*apiclient.LinkedTeam).Host) {
		is = "is in"
	}
	say(pl.cmd.ErrOrStderr(), "warning: this makes a local den: it is in no team, and team secrets cannot attach to it.\n"+
		"To make the den in a team that this node %s, add its flag: %s.\n"+
		"To make a local den without this warning, add --local.\n", is, pl.choices(in))
}

// choices lists the teams that show accepts, each with its flags, up to MaxTeams.
func (pl *placer) choices(show func(*apiclient.LinkedTeam) bool) string {
	var teams []string
	for _, t := range pl.Teams {
		if show(t) {
			teams = append(teams, t.String()+" ("+pl.give(t)+")")
		}
	}
	return strings.Join(teams[:min(len(teams), apiclient.MaxTeams)], ", ") + apiclient.MoreTeams(len(teams))
}

// give is Give for the shell of pl.
func (pl *placer) give(t *apiclient.LinkedTeam) string {
	team, profile, ok := pl.Flags(t)
	if ok {
		line, _ := commandLine(pl.goos, "", [][2]string{{"--team", team}, {"--profile", profile}})
		return line
	}
	return strings.TrimSuffix(pl.Give(t), " <team id>")
}

// place is where the den goes, with the relay of the team when it is known.
func (pl *placer) place(n *model.NodeSummary) string {
	where := "node " + model.Quoted(n.Name, maxLabel)
	if n.TeamID == "" {
		return where
	}
	relay := pl.Relays[n.Profile]
	if c, err := pl.t.RelayFor(n); err == nil && pl.t.Kind != apiclient.TargetURL {
		relay = c.BaseURL()
	}
	return where + " of " + (&apiclient.LinkedTeam{Relay: relay, ID: n.TeamID, Name: n.TeamName}).String()
}

func (pl *placer) severalTeams(e *apiclient.TeamError) error {
	teams, use := e.Teams, "Use "+e.UseID()
	if pl.Profile == "" && !pl.AtURL && !strings.Contains(use, "--profile") && slices.ContainsFunc(teams, func(t *apiclient.LinkedTeam) bool { return len(t.Profiles) > 0 }) {
		use += ", or add --profile"
	}
	msg := fmt.Sprintf(". %s. %s:\n  %s", pl.nothing, use, strings.Join(e.Choices(), "\n  "))
	silent := pl.silentFor(teams...)
	if len(silent) == 0 && slices.ContainsFunc(teams, func(t *apiclient.LinkedTeam) bool { return len(t.Profiles) == 0 }) {
		msg += pl.notKnown("one of these teams")
	}
	return placeError(apiclient.ErrorCode(e), fmt.Sprintf("--team %q matches several teams", cli.team), msg+pl.silentSteps(silent))
}

// unknownTeam names the teams that --team can mean: a link has no slug, and a silent profile gave no teams.
func (pl *placer) unknownTeam() error {
	silent := slices.DeleteFunc(slices.Clone(pl.Silent), func(p apiclient.SilentProfile) bool {
		return pl.Profile != "" && p.Name != pl.Profile
	})
	return placeError(model.ErrNotFound, fmt.Sprintf("team %q is not known", cli.team),
		". "+pl.nothing+". See `knoll team ls` and `knoll link ls`."+pl.linkedOnly()+pl.silentSteps(silent))
}

// linkedOnly is a line with the teams of this node whose slug is not known, or "".
func (pl *placer) linkedOnly() string {
	lead := "\nLinked teams that no working profile is in: "
	if slices.ContainsFunc(pl.Teams, (*apiclient.LinkedTeam).Host) {
		lead = "\nTeams of this node that no known profile is in: "
	}
	if teams := pl.choices(func(t *apiclient.LinkedTeam) bool { return len(t.Profiles) == 0 }); teams != "" {
		return lead + teams + "."
	}
	return ""
}

// silentFor returns the silent profiles on the relay of one of teams. For a team that has profiles, only a
// selected profile matters.
func (pl *placer) silentFor(teams ...*apiclient.LinkedTeam) []apiclient.SilentProfile {
	return slices.DeleteFunc(slices.Clone(pl.Silent), func(p apiclient.SilentProfile) bool {
		return !slices.ContainsFunc(teams, func(t *apiclient.LinkedTeam) bool {
			return tunnel.SameRelay(p.RelayURL, t.Relay) &&
				(len(t.Profiles) == 0 || p.Name == pl.Profile && !slices.Contains(t.Profiles, p.Name))
		})
	})
}

// maxRelayError is the longest part of an error of a relay in a text, in characters.
const maxRelayError = 200

// silentWhy says why p gave no teams.
func silentWhy(p apiclient.SilentProfile) string {
	switch {
	case p.NotUsed:
		return fmt.Sprintf("The running `knoll serve` does not use profile %s, because the relay of the profile uses plain HTTP.", label(p.Name))
	case p.Refused != nil:
		return fmt.Sprintf("The relay of profile %s refused the team list: %s.", label(p.Name), model.Quoted(p.Refused.Error(), maxRelayError))
	}
	return fmt.Sprintf("The relay of profile %s did not answer, or the session of the profile ended.", label(p.Name))
}

func silentNotKnown(p apiclient.SilentProfile, team string) string {
	return fmt.Sprintf("%s It is not known if profile %s is in %s.", silentWhy(p), label(p.Name), team)
}

// notKnown is a line for each silent profile. One relay can have several URLs, so each can be in the team.
func (pl *placer) notKnown(team string) string {
	lines := ""
	for _, p := range pl.Silent {
		lines += "\n" + silentNotKnown(p, team)
	}
	return lines
}

// nextSteps is an error about t with what to do: steps, then the same command for t.
func (pl *placer) nextSteps(t *apiclient.LinkedTeam, code, problem, steps string) error {
	return placeError(code, problem, fmt.Sprintf(". %s.%s\nTo %s %s:\n%s", pl.nothing, steps, pl.into, t, pl.again(t)))
}

// silentSteps are the steps for each profile that gave no teams.
func (pl *placer) silentSteps(silent []apiclient.SilentProfile) string {
	steps := ""
	for _, p := range silent {
		steps += "\n" + silentWhy(p)
		switch {
		case p.NotUsed:
			steps += "\n" + serveHTTP
		case p.Refused == nil:
			look := "`knoll link ls` or "
			if pl.OnlyHost(p.RelayURL) {
				look = ""
			}
			steps += "\nCheck the relay with " + look + "`knoll profile ls --check`. Sign in again only if the session ended:\n" + pl.login(p.RelayURL, p.Name)
		}
	}
	return steps
}

// noProof is the node that a profile shows with the ids of this node and of its team t on this relay host, when the hub
// has no proof that it is this node. The best one can create. Else it is nil.
func (pl *placer) noProof(t *apiclient.LinkedTeam) *model.NodeSummary {
	nodes := append(apiclient.CreateNodes(pl.nodes), pl.nodes...)
	i := slices.IndexFunc(nodes, func(n model.NodeSummary) bool {
		return t.Host() && n.Profile != "" && n.Via != "self" && n.ID == t.Link.NodeID && n.TeamID == t.ID && (pl.Profile == "" || n.Profile == pl.Profile)
	})
	if i < 0 {
		return nil
	}
	return &nodes[i]
}

// noProofError says only what is known about n of noProof.
func (pl *placer) noProofError(t *apiclient.LinkedTeam, n *model.NodeSummary) error {
	rest := ". " + pl.nothing + ".\n"
	switch {
	case len(apiclient.CreateNodes([]model.NodeSummary{*n})) > 0:
		rest += "To " + pl.into + " the team of that node, use " + pl.flag("--node", model.CommandArg(apiclient.NodeRef(n), "")) + "."
	case !n.Online:
		rest += "That node is offline there. Try again."
	default:
		rest += "The profile may not create dens on that node. Ask a team manager for the create permission."
	}
	return placeError(model.ErrNotFound, fmt.Sprintf("profile %s shows a node with the ids of this node and of %s, but Knoll has no proof that it is this node", label(n.Profile), t), rest)
}

// problem says why no node of t can create now: in a few words, and as an error with the next step.
func (pl *placer) problem(t *apiclient.LinkedTeam) (string, error) {
	notFound := func(problem string) error { return placeError(model.ErrNotFound, problem, "") }
	if silent := pl.silentFor(t); len(silent) > 0 {
		who := "a profile"
		if len(t.Profiles) > 0 {
			who = "profile " + label(pl.Profile)
		}
		why := "the relay did not answer, or the session ended"
		switch {
		case silent[0].NotUsed:
			why = "`knoll serve` does not use a relay with plain HTTP"
		case silent[0].Refused != nil:
			why = "the relay refused the team list"
		}
		return why, pl.nextSteps(t, model.ErrNotFound, fmt.Sprintf("it is not known if %s is in %s", who, t), pl.silentSteps(silent))
	}
	if n := pl.noProof(t); n != nil {
		return "no proof that this is the node of profile " + label(n.Profile), pl.noProofError(t, n)
	}
	if len(t.Profiles) == 0 {
		why, steps := "sign in first", pl.notKnown("the team")
		is := "linked to"
		if t.Host() {
			is = "in"
		}
		problem := fmt.Sprintf("no signed-in profile is in %s, but this node is %s it", t, is)
		if steps != "" {
			problem = fmt.Sprintf("sign in first: this node is %s %s", is, t)
		}
		if !t.Link.Connected { // no profile: the team comes from a link
			why += ", and this node is offline there"
			steps += "\nThis node is offline in that team now: see `knoll link ls`."
		}
		return why, pl.nextSteps(t, model.ErrNotFound, problem, steps+"\nSign in as a member of the team:\n"+pl.login(t.Relay, ""))
	}
	if pl.Profile != "" && !slices.Contains(t.Profiles, pl.Profile) {
		use := pl.flag("--profile", model.CommandArg(t.Profiles[0], ""))
		if i := slices.IndexFunc(pl.Silent, func(p apiclient.SilentProfile) bool { return p.Name == pl.Profile }); i >= 0 {
			return "", placeError(model.ErrBadRequest, silentNotKnown(pl.Silent[i], t.String())+" Use "+use, "")
		}
		return "", placeError(model.ErrBadRequest, fmt.Sprintf("profile %s is not in %s. Use %s", label(pl.Profile), t, use), "")
	}
	profile := t.Profiles[0]
	if slices.Contains(t.Profiles, pl.Current) {
		profile = pl.Current
	}
	self := slices.IndexFunc(pl.nodes, func(n model.NodeSummary) bool { return n.Via == "self" && t.Has(n) && n.Profile == profile })
	why := "you may not create dens there"
	msg := fmt.Sprintf("profile %s is in %s, but it may not create dens on this node there. Ask a team manager for the create permission", label(profile), t)
	switch {
	case t.Link == nil:
		msg = fmt.Sprintf("no node of %s can create dens for you: connect a node to the team, or ask a team manager for the create permission", t)
	case t.Host() && self >= 0 && !pl.nodes[self].Online:
		return "this node is offline there", notFound(fmt.Sprintf("this node is in %s, but it is offline there. Try again", t))
	case !t.Link.Connected || self >= 0 && !pl.nodes[self].Online:
		return "this node is offline there", notFound(fmt.Sprintf("this node is linked to %s, but it is offline there. See `knoll link ls`, then %s again", t, pl.name))
	case self < 0:
		why = "the relay did not list this node"
		look := "look at `knoll link ls` or "
		if t.Host() {
			look = ""
		}
		msg = fmt.Sprintf("the relay did not list this node in %s for profile %s. Try again. If the relay still does not list it, %sask a team manager", t, label(profile), look)
	}
	can := apiclient.CreateNodes(pl.nodes)
	if i := slices.IndexFunc(can, t.Has); i >= 0 { // of a profile that is not selected
		msg += fmt.Sprintf(". Profile %s can: use %s", label(can[i].Profile), pl.flag("--profile", model.CommandArg(can[i].Profile, "")))
	}
	return why, notFound(msg)
}

// login is the sign-in on a relay as a line to copy, with notes. profile is the saved profile to renew.
func (pl *placer) login(relay, profile string) string {
	relay, plainHTTP := apiclient.SignInURL(relay)
	arg := model.CommandArg(profile, "PROFILE")
	if profile == "" {
		arg = ""
	}
	command, unset := "knoll login", ""
	if os.Getenv("KNOLL_PROFILE") != "" { // the sign-in replaces this profile
		if pl.goos == "windows" {
			unset = "\nFirst unset the environment variable KNOLL_PROFILE."
		} else {
			command = "KNOLL_PROFILE= " + command
		}
	}
	line, notes := commandLine(pl.goos, command, [][2]string{{"--relay", relay}, {"--home", cli.home}, {"--profile", arg}})
	if arg != profile {
		notes += "\nPut the name of the profile in place of PROFILE."
	}
	if relay == "" { // not a valid URL
		line, notes = "", ""
	}
	if plainHTTP && line != "" {
		line += " --insecure-relay"
		notes += "\nThis relay uses plain HTTP. Sign in only on a network that you trust." +
			"\n`knoll serve` uses this sign-in only when it also runs with --insecure-relay or KNOLL_INSECURE_RELAY=1."
	}
	if cli.url != "" {
		notes += "\nThe sign-in must be in the Knoll home of the hub at --url."
	}
	return "  " + cmp.Or(line, "Sign in to the relay of the team with `knoll login`.") + unset + notes
}

// ownFlags are the flags of only this command that the user gave, for a command to copy. ok is false when a value can
// be secret: the values of --env.
func (pl *placer) ownFlags() (flags [][2]string, ok bool) {
	ok = true
	pl.cmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
		list, isList := f.Value.(pflag.SliceValue)
		switch {
		case !f.Changed:
		case f.Name == "env":
			ok = false
		case isList:
			for _, v := range list.GetSlice() {
				flags = append(flags, [2]string{"--" + f.Name, v})
			}
		case f.Value.Type() == "bool" && f.Value.String() == "true":
			flags = append(flags, [2]string{"", "--" + f.Name})
		case f.Value.Type() == "bool":
			flags = append(flags, [2]string{"", "--" + f.Name + "=false"})
		default:
			flags = append(flags, [2]string{"--" + f.Name, f.Value.String()})
		}
	})
	return flags, ok
}

// again is the same command for t as a line to copy, with notes.
func (pl *placer) again(t *apiclient.LinkedTeam) string {
	file, hub, password := pl.file, cli.url, ""
	if strings.HasPrefix(file, "-") && file != "-" {
		file = "./" + file
	}
	if u, err := url.Parse(hub); err == nil && u.User != nil {
		u.User, password = nil, "\nAdd the user name and the password to --url."
		hub = u.String()
	}
	team, profile, ok := pl.Flags(t)
	own, complete := pl.ownFlags()
	line, notes := commandLine(pl.goos, "knoll den "+pl.name, append([][2]string{{"", file}, {"--home", cli.home}, {"--url", hub},
		{"--team", team}, {"--profile", profile}, {"--node", cli.node}}, own...))
	if !ok || !complete { // the line makes a den in another place, or another den
		line, notes = "", ""
	}
	with := pl.give(t)
	if with == "--team" {
		with = "the id of the team in --team"
	}
	if line != "" && cli.json {
		line += " --json"
	}
	if cli.token != "" {
		notes += "\nAdd your --token to the " + pl.noun + "."
	}
	return "  " + cmp.Or(line, "Run the same "+pl.noun+" again, with "+with+".") + notes + password
}

// flag is a flag with its value for the shell. A value with no safe form is left out, or a word in capitals.
func (pl *placer) flag(name, value string) string {
	line, _ := commandLine(pl.goos, "", [][2]string{{name, value}})
	return cmp.Or(line, name)
}

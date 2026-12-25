package main

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// importText is an error of `den import` with safe text, also of several lines.
func importText(text string) error { return ownLines{errors.New(text)} }

func (im *importer) warnLocal() {
	say(im.cmd.ErrOrStderr(), "warning: this makes a local den: it is in no team, and team secrets cannot attach to it.\n"+
		"To make the den in a team that this node is linked to, add its flag: %s.\n"+
		"To make a local den without this warning, add --local.\n", im.choices(func(t *apiclient.LinkedTeam) bool { return t.Link != nil }))
}

// choices lists the teams that show accepts, each with its flags.
func (im *importer) choices(show func(*apiclient.LinkedTeam) bool) string {
	var teams []string
	for _, t := range im.Teams {
		if show(t) {
			teams = append(teams, t.String()+" ("+im.give(t)+")")
		}
	}
	return strings.Join(teams, ", ")
}

// give is Give for the shell of im.
func (im *importer) give(t *apiclient.LinkedTeam) string {
	team, profile, ok := im.Flags(t)
	if ok {
		line, _ := commandLine(im.goos, "", [][2]string{{"--team", team}, {"--profile", profile}})
		return line
	}
	return strings.TrimSuffix(im.Give(t), " <team id>")
}

// into is the place of the den, with the relay that gets the archive when it is known.
func (im *importer) into(n *model.NodeSummary) string {
	where := "node " + label(n.Name)
	if n.TeamID == "" {
		return where
	}
	relay := im.Relays[n.Profile]
	if c, err := im.t.RelayFor(n); err == nil && im.t.Kind != apiclient.TargetURL {
		relay = c.BaseURL()
	}
	return where + " of " + (&apiclient.LinkedTeam{Relay: relay, ID: n.TeamID, Name: n.TeamName}).String()
}

func (im *importer) severalTeams(e *apiclient.TeamError) error {
	teams, use := e.Teams, "Use "+e.UseID()
	if im.Profile == "" && !im.AtURL && !strings.Contains(use, "--profile") && slices.ContainsFunc(teams, func(t *apiclient.LinkedTeam) bool { return len(t.Profiles) > 0 }) {
		use += ", or add --profile"
	}
	msg := fmt.Sprintf("--team %q matches several teams. Knoll made no den and sent no data. %s:\n  %s", cli.team, use, strings.Join(e.Choices(), "\n  "))
	silent := im.silentFor(teams...)
	if len(silent) == 0 && slices.ContainsFunc(teams, func(t *apiclient.LinkedTeam) bool { return len(t.Profiles) == 0 }) {
		msg += im.notKnown("one of these teams")
	}
	return importText(msg + im.silentSteps(silent))
}

// unknownTeam names the teams that --team can mean: a link has no slug, and a silent profile gave no teams.
func (im *importer) unknownTeam() error {
	msg := fmt.Sprintf("team %q is not known. Knoll made no den and sent no data. See `knoll team ls` and `knoll link ls`.", cli.team)
	return importText(msg + im.linkedOnly() + im.silentSteps(slices.DeleteFunc(slices.Clone(im.Silent), func(p apiclient.SilentProfile) bool {
		return im.Profile != "" && p.Name != im.Profile
	})))
}

// linkedOnly is a line with the linked teams whose slug is not known, or "".
func (im *importer) linkedOnly() string {
	if teams := im.choices(func(t *apiclient.LinkedTeam) bool { return len(t.Profiles) == 0 }); teams != "" {
		return "\nLinked teams that no working profile is in: " + teams + "."
	}
	return ""
}

// silentFor returns the silent profiles on the relay of one of teams. For a team that has profiles, only a
// selected profile matters.
func (im *importer) silentFor(teams ...*apiclient.LinkedTeam) []apiclient.SilentProfile {
	return slices.DeleteFunc(slices.Clone(im.Silent), func(p apiclient.SilentProfile) bool {
		return !slices.ContainsFunc(teams, func(t *apiclient.LinkedTeam) bool {
			return tunnel.SameRelay(p.RelayURL, t.Relay) &&
				(len(t.Profiles) == 0 || p.Name == im.Profile && !slices.Contains(t.Profiles, p.Name))
		})
	})
}

// maxRelayError is the longest part of an error of a relay in a text, in characters.
const maxRelayError = 200

// silentWhy says why p gave no teams.
func silentWhy(p apiclient.SilentProfile) string {
	if p.Refused != nil {
		return fmt.Sprintf("The relay of profile %s refused the team list: %s.", label(p.Name), model.Quoted(p.Refused.Error(), maxRelayError))
	}
	return fmt.Sprintf("The relay of profile %s did not answer, or the session of the profile ended.", label(p.Name))
}

func silentNotKnown(p apiclient.SilentProfile, team string) string {
	return fmt.Sprintf("%s It is not known if profile %s is in %s.", silentWhy(p), label(p.Name), team)
}

// notKnown is a line for each silent profile. One relay can have several URLs, so each can be in the team.
func (im *importer) notKnown(team string) string {
	lines := ""
	for _, p := range im.Silent {
		lines += "\n" + silentNotKnown(p, team)
	}
	return lines
}

// nextSteps is an error about t with what to do: steps, then the same import into t.
func (im *importer) nextSteps(t *apiclient.LinkedTeam, problem, steps string) error {
	return importText(fmt.Sprintf("%s. Knoll made no den and sent no data.%s\nTo import into %s:\n%s", problem, steps, t, im.again(t)))
}

// silentSteps are the steps for each profile that gave no teams.
func (im *importer) silentSteps(silent []apiclient.SilentProfile) string {
	steps := ""
	for _, p := range silent {
		steps += "\n" + silentWhy(p)
		if p.Refused == nil {
			steps += "\nCheck the relay with `knoll link ls` or `knoll profile ls --check`. Sign in again only if the session ended:\n" + im.login(p.RelayURL, p.Name)
		}
	}
	return steps
}

// problem says why no node of t can create now: in a few words, and as an error with the next step.
func (im *importer) problem(t *apiclient.LinkedTeam) (string, error) {
	if silent := im.silentFor(t); len(silent) > 0 {
		who := "a profile"
		if len(t.Profiles) > 0 {
			who = "profile " + label(im.Profile)
		}
		why := "the relay did not answer, or the session ended"
		if silent[0].Refused != nil {
			why = "the relay refused the team list"
		}
		return why, im.nextSteps(t, fmt.Sprintf("it is not known if %s is in %s", who, t), im.silentSteps(silent))
	}
	if len(t.Profiles) == 0 {
		why, steps := "sign in first", im.notKnown("the team")
		problem := fmt.Sprintf("no signed-in profile is in %s, but this node is linked to it", t)
		if steps != "" {
			problem = fmt.Sprintf("sign in first: this node is linked to %s", t)
		}
		if !t.Link.Connected { // no profile: the team comes from a link
			why += ", and this node is offline there"
			steps += "\nThis node is offline in that team now: see `knoll link ls`."
		}
		return why, im.nextSteps(t, problem, steps+"\nSign in as a member of the team:\n"+im.login(t.Relay, ""))
	}
	if im.Profile != "" && !slices.Contains(t.Profiles, im.Profile) {
		use := im.flag("--profile", model.CommandArg(t.Profiles[0], ""))
		if i := slices.IndexFunc(im.Silent, func(p apiclient.SilentProfile) bool { return p.Name == im.Profile }); i >= 0 {
			return "", errors.New(silentNotKnown(im.Silent[i], t.String()) + " Use " + use)
		}
		return "", fmt.Errorf("profile %s is not in %s. Use %s", label(im.Profile), t, use)
	}
	profile := t.Profiles[0]
	if slices.Contains(t.Profiles, im.Current) {
		profile = im.Current
	}
	self := slices.IndexFunc(im.nodes, func(n model.NodeSummary) bool { return n.Via == "self" && t.Has(n) && n.Profile == profile })
	why := "you may not create dens there"
	msg := fmt.Sprintf("profile %s is in %s, but it may not create dens on this node there. Ask a team manager for the create permission", label(profile), t)
	switch {
	case t.Link == nil:
		msg = fmt.Sprintf("no node of %s can create dens for you: connect a node to the team, or ask a team manager for the create permission", t)
	case !t.Link.Connected || self >= 0 && !im.nodes[self].Online:
		return "this node is offline there", fmt.Errorf("this node is linked to %s, but it is offline there. See `knoll link ls`, then import again", t)
	case self < 0:
		why = "the relay did not list this node"
		msg = fmt.Sprintf("the relay did not list this node in %s for profile %s. Try again. If the relay still does not list it, look at `knoll link ls` or ask a team manager", t, label(profile))
	}
	can := apiclient.CreateNodes(im.nodes)
	if i := slices.IndexFunc(can, t.Has); i >= 0 { // of a profile that is not selected
		msg += fmt.Sprintf(". Profile %s can: use %s", label(can[i].Profile), im.flag("--profile", model.CommandArg(can[i].Profile, "")))
	}
	return why, errors.New(msg)
}

// login is the sign-in on a relay as a line to copy, with notes. profile is the saved profile to renew.
func (im *importer) login(relay, profile string) string {
	relay, _ = apiclient.NormalizeRelayURL(relay, true) // this drops a user name and a password
	arg := model.CommandArg(profile, "PROFILE")
	if profile == "" {
		arg = ""
	}
	command, unset := "knoll login", ""
	if os.Getenv("KNOLL_PROFILE") != "" { // the sign-in replaces this profile
		if im.goos == "windows" {
			unset = "\nFirst unset the environment variable KNOLL_PROFILE."
		} else {
			command = "KNOLL_PROFILE= " + command
		}
	}
	line, notes := commandLine(im.goos, command, [][2]string{{"--relay", relay}, {"--home", cli.home}, {"--profile", arg}})
	if arg != profile {
		notes += "\nPut the name of the profile in place of PROFILE."
	}
	if relay == "" { // not a valid URL
		line, notes = "", ""
	}
	if _, err := apiclient.NormalizeRelayURL(relay, false); err != nil && line != "" {
		line += " --insecure-relay"
		notes += "\nThis relay uses plain HTTP. Sign in only on a network that you trust."
	}
	if cli.url != "" {
		notes += "\nThe sign-in must be in the Knoll home of the hub at --url."
	}
	return "  " + cmp.Or(line, "Sign in to the relay of the team with `knoll login`.") + unset + notes
}

// again is the same import into t as a line to copy, with notes.
func (im *importer) again(t *apiclient.LinkedTeam) string {
	file, hub, password := im.file, cli.url, ""
	if strings.HasPrefix(file, "-") && file != "-" {
		file = "./" + file
	}
	if u, err := url.Parse(hub); err == nil && u.User != nil {
		u.User, password = nil, "\nAdd the user name and the password to --url."
		hub = u.String()
	}
	team, profile, ok := im.Flags(t)
	line, notes := commandLine(im.goos, "knoll den import", [][2]string{{"", file}, {"--home", cli.home}, {"--url", hub},
		{"--team", team}, {"--profile", profile}, {"--node", cli.node}, {"--name", im.req.Name}, {"--runtime", im.req.Engine}})
	if !ok { // the line makes a den in another place
		line, notes = "", ""
	}
	with := im.give(t)
	if with == "--team" {
		with = "the id of the team in --team"
	}
	if line != "" && cli.json {
		line += " --json"
	}
	if cli.token != "" {
		notes += "\nAdd your --token to the import."
	}
	return "  " + cmp.Or(line, "Run the same import again, with "+with+".") + notes + password
}

// flag is a flag with its value for the shell. A value with no safe form is left out, or a word in capitals.
func (im *importer) flag(name, value string) string {
	line, _ := commandLine(im.goos, "", [][2]string{{name, value}})
	return cmp.Or(line, name)
}

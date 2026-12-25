package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/store"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// StoredLink is one entry of the config.json key "links": a model.NodeLink
// plus the node token of its tunnel.
type StoredLink struct {
	ID        string    `json:"id"`
	RelayURL  string    `json:"relay_url"`
	TeamID    string    `json:"team_id"`
	TeamName  string    `json:"team_name"`
	NodeID    string    `json:"node_id"`
	NodeToken string    `json:"node_token"`
	Profile   string    `json:"profile,omitempty"`
	OwnerID   string    `json:"owner_id,omitempty"` // the relay user who owns this registration
	CreatedAt time.Time `json:"created_at"`
	// PastURLs are the relay URLs before each move. The relay proved at the move that it
	// is the same one, so a profile that still uses such a URL sees this link.
	PastURLs []string `json:"past_urls,omitempty"`
}

// HostLinkID is the link scope of the host's own node in its in-process relay.
const HostLinkID = model.HostLinkID

func (l StoredLink) public() model.NodeLink {
	return model.NodeLink{ID: l.ID, RelayURL: l.RelayURL, TeamID: l.TeamID, TeamName: l.TeamName,
		NodeID: l.NodeID, Profile: l.Profile, CreatedAt: l.CreatedAt}
}

func newLinkID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ReadLinks returns the node links saved in config.json, without status.
func ReadLinks(home string) ([]model.NodeLink, error) {
	fc, err := ReadFileConfig(home)
	if err != nil {
		return nil, err
	}
	out := make([]model.NodeLink, 0, len(fc.Links))
	for _, l := range fc.Links {
		out = append(out, l.public())
	}
	return out, nil
}

// AddLink registers this node in a team while no server runs and saves the
// link; the next `knoll serve` connects its tunnel.
func AddLink(ctx context.Context, home string, insecure bool, req model.LinkRequest) (model.NodeLink, error) {
	if err := Migrate(ctx, home); err != nil {
		return model.NodeLink{}, err
	}
	reg, err := offlineNode(home)
	if err != nil {
		return model.NodeLink{}, err
	}
	l, err := registerLink(ctx, home, insecure, reg, req)
	if err != nil {
		return model.NodeLink{}, err
	}
	l, err = saveLink(home, l)
	return l.public(), err
}

// RemoveLink removes a link, or a lost link, while no server runs. The next start of `knoll serve` deletes the
// dens that the link has now, but no den that comes later. counted: as for Server.DeleteLink.
func RemoveLink(ctx context.Context, home string, insecure bool, id string, counted []string) error {
	if err := Migrate(ctx, home); err != nil { // before knoll.db opens, see store.AssignFirstLink
		return err
	}
	dens, err := densOfLinks(ctx, home)
	if err != nil {
		return err
	}
	if lost, err := findLostLink(ctx, home, id); err == nil && lost != nil && lost.RemovedDens == lost.Dens {
		return hub.Conflict("link %s is already removed. The next start of `knoll serve` deletes its dens, when the engine that has their containers is in use. "+
			"If that engine is gone, run `knoll den rm --forget <den>`", id)
	}
	if err := checkCounted(id, dens[id], counted, rmLinkYes(id)); err != nil {
		return err
	}
	noProof, err := removeLink(ctx, home, insecure, id, dens[id])
	return errors.Join(err, noProof)
}

// SetLinkURL moves a link to a new URL of its relay while no server runs;
// the next `knoll serve` connects there.
func SetLinkURL(ctx context.Context, home string, insecure bool, id, relayURL string) (model.NodeLink, error) {
	l, _, err := moveLink(ctx, home, insecure, id, relayURL)
	return l.public(), err
}

// LinkDens are the ids of the dens of a link while no server runs.
func LinkDens(ctx context.Context, home, id string) ([]string, error) {
	return store.LinkDens(ctx, dbPath(home), id)
}

// moveLink changes only the relay URL of a link, after the new URL proves
// that it is the same relay and team. An error changes nothing.
func moveLink(ctx context.Context, home string, insecure bool, id, relayURL string) (l StoredLink, moved bool, err error) {
	fc, err := ReadFileConfig(home)
	if err != nil {
		return StoredLink{}, false, err
	}
	i := slices.IndexFunc(fc.Links, func(l StoredLink) bool { return l.ID == id })
	if i < 0 {
		return StoredLink{}, false, hub.NotFound("no link %q", id)
	}
	l = fc.Links[i]
	to, err := tunnel.NormalizeRelayURL(relayURL, insecure)
	if err != nil {
		return StoredLink{}, false, hub.BadRequest("%v", err)
	}
	if tunnel.SameRelay(l.RelayURL, to) {
		return l, false, nil
	}
	if l.TeamID == "" {
		return StoredLink{}, false, noTeamError(home, l)
	}
	if err := checkURLFree(fc.Links, l, to); err != nil {
		return StoredLink{}, false, err
	}
	if err := tunnel.CheckRelayIdentity(ctx, to, l.TeamID, l.NodeID, l.NodeToken); err != nil {
		return StoredLink{}, false, err
	}
	// Read the profile before the update: configfile has one lock for all files. A profile of
	// another URL does not own the moved link, so its removal must not delete the dens.
	owner, keepProfile := linkOwner(home, l), tunnel.SameRelay(profileURL(home, l.Profile), to)
	err = UpdateFileConfig(home, func(fc *FileConfig) error {
		i := slices.IndexFunc(fc.Links, func(l StoredLink) bool { return l.ID == id })
		if i < 0 {
			return hub.NotFound("no link %q: it was removed during the check", id)
		}
		cur := &fc.Links[i]
		if cur.RelayURL != l.RelayURL || cur.TeamID != l.TeamID || cur.NodeID != l.NodeID || cur.NodeToken != l.NodeToken {
			return hub.Conflict("link %s changed during the check. Try again", id)
		}
		if err := checkURLFree(fc.Links, *cur, to); err != nil {
			return err
		}
		if !slices.Contains(cur.PastURLs, cur.RelayURL) {
			cur.PastURLs = append(cur.PastURLs, cur.RelayURL)
		}
		cur.RelayURL = to
		if cur.OwnerID == "" {
			cur.OwnerID = owner
		}
		if !keepProfile {
			cur.Profile = ""
		}
		l = *cur
		return nil
	})
	if err != nil {
		return StoredLink{}, false, err
	}
	return l, true, nil
}

// noTeamError refuses to move a link without a team. Only fillTeams can find the team, with the profile of the link.
func noTeamError(home string, l StoredLink) error {
	if profileURL(home, l.Profile) == "" {
		return hub.Conflict("the team of link %s is not known, and the link has no profile that can give it. So Knoll cannot make sure that a new URL is the same relay. The link keeps its URL %s and its dens", l.ID, l.RelayURL)
	}
	return hub.Conflict("the team of link %s is not known yet, so Knoll cannot make sure that the new URL is the same relay. `knoll serve` gets the team with profile %s when the relay of that profile answers. Keep it running until `knoll link ls` shows the team, then try again", l.ID, l.Profile)
}

// profileURL is the relay URL of a profile, "" when there is no such profile.
func profileURL(home, name string) string {
	if name == "" {
		return ""
	}
	ps, err := profiles.Open(home)
	if err != nil {
		return ""
	}
	e, err := ps.Get(name)
	if err != nil {
		return ""
	}
	return e.RelayURL
}

// checkURLFree refuses a second link to the team of l at relayURL.
func checkURLFree(links []StoredLink, l StoredLink, relayURL string) error {
	for _, o := range links {
		if o.ID != l.ID && o.TeamID == l.TeamID && tunnel.SameRelay(o.RelayURL, relayURL) {
			return hub.Conflict("link %s already links this node to the same team at %s", o.ID, relayURL)
		}
	}
	return nil
}

// checkAddURL refuses to register this node in a team again at another URL: the relay
// then renews the node token, and the link that the node has now loses its access.
func checkAddURL(home string, p profiles.Entry, relayURL, teamID string) error {
	fc, err := ReadFileConfig(home)
	if err != nil {
		return err
	}
	var other *StoredLink
	for i, l := range fc.Links {
		if l.TeamID != teamID {
			continue
		}
		if tunnel.SameRelay(l.RelayURL, relayURL) {
			return nil // renews this link
		}
		other = &fc.Links[i]
	}
	if other == nil {
		return nil
	}
	return hub.Conflict("link %s already links this node to this team at %s, but profile %s uses %s. A second link would stop the first one. "+
		"If %s is the URL of the relay now, sign in there: `knoll login --relay %s --name %s`. "+
		"If %s is the new URL, move the link: `knoll link set-url %s %s`",
		other.ID, other.RelayURL, p.Name, relayURL,
		other.RelayURL, other.RelayURL, model.CommandArg(p.Name, "<name>"),
		relayURL, model.CommandArg(other.ID, "<link id>"), relayURL)
}

// offlineNode describes this node for a registration without a server.
func offlineNode(home string) (model.RegisterNodeRequest, error) {
	id, err := ensureSecretFile(filepath.Join(home, "node-id"), 8)
	if err != nil {
		return model.RegisterNodeRequest{}, err
	}
	fc, err := ReadFileConfig(home)
	if err != nil {
		return model.RegisterNodeRequest{}, err
	}
	name := fc.NodeName
	if name == "" {
		name = defaultNodeName()
	}
	return model.RegisterNodeRequest{NodeID: id, Name: name, OS: runtime.GOOS, Arch: runtime.GOARCH}, nil
}

func relayAPI(relayURL, token string, insecure bool) (*tunnel.API, error) {
	api, err := tunnel.NewAPI(relayURL, token, insecure)
	if err != nil {
		return nil, hub.BadRequest("%v", err)
	}
	return api, nil
}

// registerLink registers reg with a pairing code, or with a profile's
// session in one of its teams. The code's creator or the profile's user owns
// the link. A relay older than 0.2.3 returns no owner for a code.
func registerLink(ctx context.Context, home string, insecure bool, reg model.RegisterNodeRequest, req model.LinkRequest) (StoredLink, error) {
	var api *tunnel.API
	var profile, owner string
	if code := strings.TrimSpace(req.Code); code != "" {
		if strings.TrimSpace(req.RelayURL) == "" {
			return StoredLink{}, hub.BadRequest("a pairing code needs the relay URL")
		}
		var err error
		if api, err = relayAPI(req.RelayURL, "", insecure); err != nil {
			return StoredLink{}, err
		}
		reg.Code, reg.PairingOwner = code, true
	} else {
		ps, err := profiles.Open(home)
		if err != nil {
			return StoredLink{}, err
		}
		var e profiles.Entry
		if req.Profile != "" {
			e, err = ps.Get(req.Profile)
		} else {
			e, err = ps.Current()
		}
		if errors.Is(err, profiles.ErrNotFound) || errors.Is(err, profiles.ErrNoProfile) {
			return StoredLink{}, hub.BadRequest("%v", err)
		}
		if err != nil {
			return StoredLink{}, err
		}
		if api, err = relayAPI(e.RelayURL, e.Session, insecure); err != nil {
			return StoredLink{}, err
		}
		team := req.Team
		if team == "" {
			team = e.Team
		}
		if reg.TeamID, err = resolveTeam(ctx, api, e.Name, team); err != nil {
			return StoredLink{}, err
		}
		if err := checkAddURL(home, e, api.BaseURL, reg.TeamID); err != nil {
			return StoredLink{}, err
		}
		api = api.WithTeam(reg.TeamID)
		profile, owner = e.Name, e.User.ID
	}
	reg.NodeTokens = heldTokens(home, api.BaseURL, reg.NodeID)
	resp, err := api.Register(ctx, reg)
	if err != nil {
		return StoredLink{}, err
	}
	nodeID := resp.NodeID
	if nodeID == "" {
		nodeID = reg.NodeID
	}
	if resp.OwnerID != "" {
		owner = resp.OwnerID
	}
	return StoredLink{
		ID: newLinkID(), RelayURL: api.BaseURL, TeamID: resp.TeamID, TeamName: resp.TeamName,
		NodeID: nodeID, NodeToken: resp.NodeToken, Profile: profile, OwnerID: owner, CreatedAt: time.Now().UTC(),
	}, nil
}

// heldTokens are the node tokens of the saved links of nodeID on relayURL: the relay
// lets a re-registration take a node id only from its owner or a holder of its token.
func heldTokens(home, relayURL, nodeID string) []string {
	fc, err := ReadFileConfig(home)
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range fc.Links {
		if tunnel.SameRelay(l.RelayURL, relayURL) && l.NodeID == nodeID && l.NodeToken != "" && len(out) < 32 {
			out = append(out, l.NodeToken)
		}
	}
	return out
}

// resolveTeam turns a team id, slug or name (or "" for the default team)
// into the id of one of the teams of profile, with the rule of --team.
func resolveTeam(ctx context.Context, api *tunnel.API, profile, team string) (string, error) {
	me, err := api.Me(ctx)
	if err != nil {
		return "", err
	}
	if team == "" {
		if me.Team != nil && me.Team.ID != "" {
			return me.Team.ID, nil
		}
		if len(me.Teams) > 0 && me.Teams[0].ID != "" {
			return me.Teams[0].ID, nil
		}
		return "", hub.Conflict("this account has no team")
	}
	id, err := apiclient.FindRelayTeam(me.Teams, api.BaseURL, profile, team)
	if apiclient.IsNotFound(err) {
		return "", hub.NotFound("no team %q for this account", team)
	}
	if e, ok := errors.AsType[*apiclient.Error](err); ok {
		return "", hub.BadRequest("%s", e.Message) // the client adds the code
	}
	return id, err
}

// unregisterTimeout is how long a removal waits for a relay that does not answer. Tests shorten it.
var unregisterTimeout = 15 * time.Second

// unregisterLink forgets the node in the link's team: with the node token,
// else with the profile session that created the link.
func unregisterLink(ctx context.Context, home string, insecure bool, l StoredLink) error {
	ctx, cancel := context.WithTimeout(ctx, unregisterTimeout)
	defer cancel()
	api, err := relayAPI(l.RelayURL, l.NodeToken, insecure)
	if err != nil {
		return err
	}
	err = api.DeleteNode(ctx, l.NodeID)
	var ae *tunnel.APIError
	if err == nil || (errors.As(err, &ae) && ae.Status == http.StatusNotFound) {
		return nil
	}
	if !errors.As(err, &ae) || (ae.Status != http.StatusUnauthorized && ae.Status != http.StatusForbidden) || l.Profile == "" {
		return err
	}
	ps, perr := profiles.Open(home)
	if perr != nil {
		return perr
	}
	e, perr := ps.Get(l.Profile)
	if perr != nil {
		return fmt.Errorf("%w (and profile %s: %v)", err, l.Profile, perr)
	}
	sapi, perr := relayAPI(e.RelayURL, e.Session, insecure)
	if perr != nil {
		return perr
	}
	err = sapi.WithTeam(l.TeamID).DeleteNode(ctx, l.NodeID)
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// saveLink stores l. A link to the same team on the same relay is
// replaced and keeps its id, so its dens stay with it.
func saveLink(home string, l StoredLink) (StoredLink, error) {
	err := UpdateFileConfig(home, func(fc *FileConfig) error {
		for i, old := range fc.Links {
			if old.TeamID == l.TeamID && tunnel.SameRelay(old.RelayURL, l.RelayURL) {
				l.ID, l.CreatedAt, l.PastURLs = old.ID, old.CreatedAt, old.PastURLs
				if l.Profile == "" {
					l.Profile = old.Profile
				}
				if l.OwnerID == "" {
					l.OwnerID = old.OwnerID
				}
				fc.Links[i] = l
				return nil
			}
		}
		fc.Links = append(fc.Links, l)
		return nil
	})
	return l, err
}

// RenameProfileLinks moves the links of profile oldName to newName, after
// `knoll profile rename`.
func RenameProfileLinks(home, oldName, newName string) error {
	return UpdateFileConfig(home, func(fc *FileConfig) error {
		for i := range fc.Links {
			if fc.Links[i].Profile == oldName {
				fc.Links[i].Profile = newName
			}
		}
		return nil
	})
}

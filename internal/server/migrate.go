package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/store"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// phase1Config holds the config.json keys of builds before node links.
type phase1Config struct {
	RelayMode        string    `json:"relay_mode"`
	RelayURL         string    `json:"relay_url"`
	Session          string    `json:"relay_session"`
	SessionExpiresAt time.Time `json:"relay_session_expires_at"`
	AccountEmail     string    `json:"relay_account"`
	AccountID        string    `json:"relay_account_id"`
	NodeToken        string    `json:"node_token"`
}

var phase1Keys = []string{
	"relay_mode", "relay_url", "relay_session", "relay_session_expires_at", "relay_account",
	"relay_account_id", "node_token", "max_nodes_per_account", "max_dens_per_account",
}

// Migrate upgrades a config.json of a build before node links: a connected
// node becomes one link (its dens move to it), its session becomes a
// profile and relay mode "host" becomes relay_host. It does nothing when no
// old key is left.
func Migrate(ctx context.Context, home string) error {
	raw, err := configfile.Read(home)
	if err != nil {
		return err
	}
	old, found, err := decodePhase1(raw)
	if err != nil || !found {
		return err
	}
	log := slog.Default().With("component", "migrate")

	var me model.Me
	var meErr error = errors.New("no session")
	if old.Session != "" && old.RelayURL != "" {
		if api, err := tunnel.NewAPI(old.RelayURL, old.Session, true); err != nil {
			meErr = err
		} else {
			mctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			me, meErr = api.Me(mctx)
			cancel()
		}
	}

	profileName := ""
	if old.Session != "" && old.RelayURL != "" && old.AccountEmail != "" {
		if profileName, err = migrateProfile(home, old, me, meErr); err != nil {
			return err
		}
	}

	var link *StoredLink
	if old.RelayMode == "connect" && old.NodeToken != "" && old.RelayURL != "" {
		nodeID, err := ensureSecretFile(filepath.Join(home, "node-id"), 8)
		if err != nil {
			return err
		}
		relayURL := old.RelayURL
		if u, err := tunnel.CheckRelayURL(relayURL, true); err == nil {
			relayURL = u.String()
		}
		link = &StoredLink{ID: newLinkID(), RelayURL: relayURL, NodeID: nodeID, NodeToken: old.NodeToken,
			Profile: profileName, CreatedAt: time.Now().UTC()}
		if meErr == nil && me.Team != nil {
			link.TeamID, link.TeamName = me.Team.ID, me.Team.Name
		} else if meErr == nil && len(me.Teams) > 0 {
			link.TeamID, link.TeamName = me.Teams[0].ID, me.Teams[0].Name
		} else {
			log.Warn("team of the migrated link is unknown until the node links again", "err", meErr)
		}
	}

	if link != nil {
		if done, err := saveMigratedLink(home, link); err != nil || done {
			return err
		}
	}

	// Dens made before links were visible through the relay: keep them so.
	scope := ""
	switch {
	case link != nil:
		scope = link.ID
	case old.RelayMode == "host":
		scope = HostLinkID
	}
	if scope != "" {
		if err := assignDens(ctx, home, scope); err != nil {
			return fmt.Errorf("move dens to the migrated link: %w", err)
		}
	}

	err = configfile.Update(home, func(raw map[string]json.RawMessage) error {
		if _, still, err := decodePhase1(raw); err != nil || !still {
			return err // another process migrated it
		}
		fc, err := decodeFileConfig(home, raw)
		if err != nil {
			return err
		}
		if old.RelayMode == "host" {
			fc.RelayHost = true
		}
		for _, k := range phase1Keys {
			delete(raw, k)
		}
		return encodeFileConfig(raw, fc)
	})
	if err != nil {
		return err
	}
	log.Info("migrated config.json to node links", "relay_mode", old.RelayMode, "link", link != nil, "profile", profileName)
	return nil
}

// saveMigratedLink saves the link before its dens get its id: a stop between the writes must not leave dens
// with an id that config.json does not have. The next run finds the link by its node token and uses its id.
// done: another process ended the migration.
func saveMigratedLink(home string, link *StoredLink) (done bool, err error) {
	err = configfile.Update(home, func(raw map[string]json.RawMessage) error {
		_, still, err := decodePhase1(raw)
		if err != nil || !still {
			done = !still
			return err
		}
		fc, err := decodeFileConfig(home, raw)
		if err != nil {
			return err
		}
		for _, l := range fc.Links {
			if l.NodeToken == link.NodeToken {
				*link = l
				return nil
			}
		}
		fc.Links = append(fc.Links, *link)
		return encodeFileConfig(raw, fc)
	})
	return done && err == nil, err
}

func decodePhase1(raw map[string]json.RawMessage) (phase1Config, bool, error) {
	var old phase1Config
	found := false
	for _, k := range phase1Keys {
		if _, ok := raw[k]; ok {
			found = true
		}
	}
	if !found {
		return old, false, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return old, true, err
	}
	if err := json.Unmarshal(b, &old); err != nil {
		return old, true, fmt.Errorf("read old relay settings in config.json: %w", err)
	}
	return old, true, nil
}

// migrateProfile saves the old relay session as a profile unless one with
// the default name exists.
func migrateProfile(home string, old phase1Config, me model.Me, meErr error) (string, error) {
	ps, err := profiles.Open(home)
	if err != nil {
		return "", err
	}
	relayURL := old.RelayURL
	if u, err := tunnel.CheckRelayURL(relayURL, true); err == nil {
		relayURL = u.String()
	}
	name := profiles.DefaultName(old.AccountEmail, relayURL)
	if _, err := ps.Get(name); err == nil {
		return name, nil
	} else if !errors.Is(err, profiles.ErrNotFound) {
		return "", err
	}
	e := profiles.Entry{
		Profile: model.Profile{Name: name, RelayURL: relayURL, User: model.User{ID: old.AccountID, Email: old.AccountEmail},
			ExpiresAt: old.SessionExpiresAt},
		Session: old.Session,
	}
	if meErr == nil {
		if me.User != nil {
			e.User = *me.User
		}
		if me.Team != nil {
			e.Team = me.Team.ID
		}
	}
	if err := ps.Put(e); err != nil {
		return "", err
	}
	return name, nil
}

// assignDens gives the dens of a build before node links to linkID, one time for each knoll.db. An old
// config.json that comes back later moves no den: the dens without a link are local dens then.
func assignDens(ctx context.Context, home, linkID string) error {
	path := dbPath(home)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	moved, local, err := store.AssignFirstLink(ctx, path, linkID)
	if err != nil {
		return err
	}
	if moved > 0 {
		slog.Info("dens moved to the migrated link", "link", linkID, "count", moved)
	}
	if local > 0 {
		slog.Warn("config.json is from before node links, but this machine already uses node links. The dens without a link stay local, "+
			"and no team gets them. Restore a newer config.json if you have one, and run `knoll link ls` to see the dens of lost links", "dens", local)
	}
	return nil
}

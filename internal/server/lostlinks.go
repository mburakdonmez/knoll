package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"

	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/nodeapi"
	"github.com/mburakdonmez/knoll/internal/runner"
	"github.com/mburakdonmez/knoll/internal/store"
)

// Only a removal by a user deletes the dens of a link. Its proof is a mark on each of these dens in knoll.db, not
// the missing entry in config.json (docs/ARCHITECTURE.md, "Removed links and lost links").

func dbPath(home string) string { return filepath.Join(home, "knoll.db") }

// withStore runs fn on knoll.db. It works next to a runner, and without one.
func withStore(home string, fn func(*store.Store) error) error {
	st, err := store.Open(dbPath(home))
	if err != nil {
		return err
	}
	defer st.Close()
	return fn(st)
}

// LostLinks returns the link ids that dens of this node have and config.json does not have. It is the one
// definition of a lost link, with and without a running server.
func LostLinks(ctx context.Context, home string) ([]model.LostLink, error) {
	fc, err := ReadFileConfig(home)
	if err != nil {
		return nil, err
	}
	uses, err := store.LinkUses(ctx, dbPath(home))
	if err != nil {
		return nil, err
	}
	var out []model.LostLink
	for _, u := range uses {
		if u.LinkID != HostLinkID && !hasLink(fc.Links, u.LinkID) {
			out = append(out, model.LostLink{ID: u.LinkID, Dens: len(u.Dens), DenIDs: u.Dens, RemovedDens: len(u.Removed)})
		}
	}
	return out, nil
}

// densOfLinks reads the ids of the dens of each link from knoll.db.
func densOfLinks(ctx context.Context, home string) (map[string][]string, error) {
	uses, err := store.LinkUses(ctx, dbPath(home))
	if err != nil {
		return nil, err
	}
	dens := make(map[string][]string, len(uses))
	for _, u := range uses {
		dens[u.LinkID] = u.Dens
	}
	return dens, nil
}

// checkCounted refuses a removal of link id when it has a den that is not in counted (nil: the caller did not
// count). The error names yes, the command that does not count.
func checkCounted(id string, dens, counted []string, yes string) error {
	if counted == nil || !slices.ContainsFunc(dens, func(den string) bool { return !slices.Contains(counted, den) }) {
		return nil
	}
	return hub.Conflict("nothing is removed: link %s has new dens that you did not see. Look at its dens, then try again. "+
		"To delete all its dens without this check, run `%s`", id, yes)
}

func rmLinkYes(id string) string {
	return "knoll link rm " + model.CommandArg(id, "<link id>") + " --yes"
}

func rmProfileYes(name string) string {
	return "knoll profile rm " + model.CommandArg(name, "<profile>") + " --yes"
}

func hasLink(links []StoredLink, id string) bool {
	return slices.ContainsFunc(links, func(l StoredLink) bool { return l.ID == id })
}

// findLostLink returns lost link id, or nil.
func findLostLink(ctx context.Context, home, id string) (*model.LostLink, error) {
	lost, err := LostLinks(ctx, home)
	if i := slices.IndexFunc(lost, func(l model.LostLink) bool { return l.ID == id }); i >= 0 {
		return &lost[i], nil
	}
	return nil, err
}

// removeLink is the only function that removes a link. dens are the dens that the link had at the start of the
// removal. The proof comes after config.json: see the doc. noProof: the link is gone, but it has no proof.
func removeLink(ctx context.Context, home string, insecure bool, id string, dens []string) (noProof, err error) {
	fc, err := ReadFileConfig(home)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(fc.Links, func(l StoredLink) bool { return l.ID == id }); i >= 0 {
		if err := unregisterLink(ctx, home, insecure, fc.Links[i]); err != nil {
			if ctx.Err() != nil { // no answer about the relay: Knoll stops, or the user stopped the command
				return nil, &nodeErr{http.StatusServiceUnavailable, model.ErrUnavailable, fmt.Sprintf("the removal of link %s stopped before its end. "+
					"The link and its dens stay. To remove them, try again", id)}
			}
			slog.Warn("unregister link on the relay; removing it here anyway", "link", id, "relay", fc.Links[i].RelayURL, "err", err)
		}
		if err := UpdateFileConfig(home, func(fc *FileConfig) error {
			fc.Links = slices.DeleteFunc(fc.Links, func(l StoredLink) bool { return l.ID == id })
			return nil
		}); err != nil {
			return nil, err
		}
	} else if id == "" || id == HostLinkID || len(dens) == 0 { // not a lost link
		return nil, hub.NotFound("no link %q", id)
	}
	return markRemoved(ctx, home, id, dens), nil
}

// markRemoved writes the proof that a user removed link id with these dens.
func markRemoved(ctx context.Context, home, id string, dens []string) error {
	if len(dens) == 0 {
		return nil
	}
	// A canceled call must not leave half a removal.
	if err := withStore(home, func(st *store.Store) error { return st.MarkRemoved(context.WithoutCancel(ctx), id, dens) }); err != nil {
		return fmt.Errorf("link %s is removed, but Knoll cannot save this in knoll.db: %w. Dens that are still there stay as a lost link. "+
			"To delete them, run `knoll link rm %s` again", id, err, model.CommandArg(id, "<lost id>"))
	}
	return nil
}

func clearRemoved(ctx context.Context, home string, ids ...string) error {
	return withStore(home, func(st *store.Store) error {
		var errs []error
		for _, id := range ids {
			errs = append(errs, st.ClearRemoved(context.WithoutCancel(ctx), id))
		}
		return errors.Join(errs...)
	})
}

// endedRemovals returns the removed links that have dens which must go. A link that is in config.json again,
// because the file was restored, loses its proof and keeps its dens.
func endedRemovals(ctx context.Context, home string) ([]store.LinkUse, error) {
	uses, err := store.LinkUses(ctx, dbPath(home))
	uses = slices.DeleteFunc(uses, func(u store.LinkUse) bool { return len(u.Removed) == 0 })
	if err != nil || len(uses) == 0 {
		return nil, err
	}
	err = UpdateFileConfig(home, func(fc *FileConfig) error {
		var kept []string
		uses = slices.DeleteFunc(uses, func(u store.LinkUse) bool {
			if !hasLink(fc.Links, u.LinkID) {
				return false
			}
			kept = append(kept, u.LinkID)
			return true
		})
		if len(kept) == 0 {
			return nil
		}
		slog.Warn("config.json has removed links again: these links and their dens stay", "links", kept)
		return clearRemoved(ctx, home, kept...)
	})
	if err != nil {
		return nil, err
	}
	return uses, nil
}

// findOrphans runs at the start: it returns the dens that a user removed with their link, for example with
// `knoll link rm` while no server ran. It only warns about the other dens of a lost link. Callers hold linkMu.
func (s *Server) findOrphans(ctx context.Context) []store.LinkUse {
	uses, err := endedRemovals(ctx, s.home)
	if err != nil {
		s.log.Warn("read the removed links; no den is deleted", "err", err)
		return nil
	}
	lost, err := LostLinks(ctx, s.home)
	if err != nil {
		s.log.Warn("look for lost links", "err", err)
	}
	for _, l := range lost {
		if n := l.Dens - l.RemovedDens; n > 0 {
			s.log.Warn("config.json has no link for some dens. Knoll keeps the dens. Restore the config.json that has the link, "+
				"move the dens with `knoll link move-dens`, or delete them with `knoll link rm`", "link", l.ID, "dens", n)
		}
	}
	return uses
}

// deleteOrphans deletes the dens of findOrphans. Callers do not hold linkMu.
func (s *Server) deleteOrphans(ctx context.Context, uses []store.LinkUse) {
	for _, u := range uses {
		s.log.Info("deleting the dens of a removed link", "link", u.LinkID, "dens", len(u.Removed))
		if err := s.deleteLinkDens(ctx, goneLink{id: u.LinkID, dens: u.Removed}); err != nil {
			s.log.Warn("delete the dens of a removed link", "link", u.LinkID, "err", err)
		}
	}
}

// watchOrphans deletes the dens of removed links that waited for their engine, each time an engine answers again.
func (s *Server) watchOrphans(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.engineBack:
		}
		s.linkMu.Lock()
		uses, err := endedRemovals(ctx, s.home)
		s.linkMu.Unlock()
		if err != nil {
			s.log.Warn("read the removed links; no den is deleted", "err", err)
			continue
		}
		s.deleteOrphans(ctx, uses)
	}
}

// beginKnownRemoval is beginRemoval for the Node API: only the local hub deletes the dens of a lost link. Callers
// hold linkMu.
func (s *Server) beginKnownRemoval(id string) (removal, error) {
	fc, err := ReadFileConfig(s.home)
	if err != nil {
		return removal{}, err
	}
	if !hasLink(fc.Links, id) {
		return removal{}, hub.NotFound("no link %q", id)
	}
	return s.beginRemoval([]string{id}, nil, "")
}

// LostLinks implements hub.Backend.
func (s *Server) LostLinks(ctx context.Context) ([]model.LostLink, error) {
	return LostLinks(ctx, s.home)
}

// MoveLinkDens implements hub.Backend: it moves all dens of a lost link to a link of this node, or makes them local.
func (s *Server) MoveLinkDens(ctx context.Context, id string, req model.MoveDensRequest) (int, error) {
	if (req.To == "") != req.Local {
		return 0, hub.BadRequest("give a link in to, or set local")
	}
	s.linkMu.Lock()
	defer s.linkMu.Unlock()
	// The server can still have the link: this closes its tunnel, with the streams that members of the old team have open.
	if err := s.reloadLinks(); err != nil {
		return 0, err
	}
	fc, err := ReadFileConfig(s.home)
	if err != nil {
		return 0, err
	}
	if hasLink(fc.Links, id) {
		return 0, hub.Conflict("link %s is in config.json, so it is not lost. Only the dens of a lost link can move", id)
	}
	if lost, err := findLostLink(ctx, s.home, id); err != nil {
		return 0, err
	} else if lost == nil {
		return 0, hub.NotFound("no lost link %q", id)
	}
	if !req.Local && !hasLink(fc.Links, req.To) {
		return 0, hub.NotFound("no link %q on this node", req.To)
	}
	s.mu.Lock()
	n := s.node
	s.mu.Unlock()
	if n == nil {
		return 0, &nodeErr{http.StatusServiceUnavailable, model.ErrUnavailable, "the runner is off on this node"}
	}
	mover, ok := n.closer.(interface {
		MoveLinkDens(ctx context.Context, from, to string) (int, error)
	})
	if !ok {
		return 0, &nodeErr{http.StatusServiceUnavailable, model.ErrUnavailable, "this node cannot move dens"}
	}
	moved, err := mover.MoveLinkDens(ctx, id, req.To)
	if err != nil {
		code := runner.Code(err)
		return 0, &nodeErr{nodeapi.Status(code), code, err.Error()}
	}
	return moved, nil
}

// noLinkErr is the answer to a call that needs the relay of a link that config.json does not have.
func noLinkErr(id string) error {
	return &runner.Error{Code: model.ErrConflict, Message: fmt.Sprintf("config.json of this node has no link %q, so Knoll cannot reach its relay. "+
		"Restore the config.json that has the link, or move the dens with `knoll link move-dens`", id)}
}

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

// Only a removal by a user deletes the dens of a link. Its proof is a row in knoll.db, not the missing entry
// in config.json (docs/ARCHITECTURE.md, "Removed links and lost links").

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
			out = append(out, model.LostLink{ID: u.LinkID, Dens: u.Dens, Removed: u.Removed})
		}
	}
	return out, nil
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

// removeLink is the only function that removes a link, with and without a running server. It unregisters the
// node, takes the link out of config.json, and then writes the proof. In this order, a removal that fails or
// stops leaves no proof for a link that is still in config.json. The caller deletes the dens, or the next start
// does. For a lost link it writes only the proof. noProof: the link is gone, but its proof could not be written.
func removeLink(ctx context.Context, home string, insecure bool, id string) (noProof, err error) {
	fc, err := ReadFileConfig(home)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(fc.Links, func(l StoredLink) bool { return l.ID == id }); i >= 0 {
		if err := unregisterLink(ctx, home, insecure, fc.Links[i]); err != nil {
			slog.Warn("unregister link on the relay; removing it here anyway", "link", id, "relay", fc.Links[i].RelayURL, "err", err)
		}
		if err := UpdateFileConfig(home, func(fc *FileConfig) error {
			fc.Links = slices.DeleteFunc(fc.Links, func(l StoredLink) bool { return l.ID == id })
			return nil
		}); err != nil {
			return nil, err
		}
	} else if lost, err := findLostLink(ctx, home, id); err != nil {
		return nil, err
	} else if lost == nil {
		return nil, hub.NotFound("no link %q", id)
	}
	return addRemovedLink(ctx, home, id), nil
}

// addRemovedLink writes the proof that a user removed link id. The id "" would name every local den, and "host"
// the dens of the relay of this process: they are never a removed link.
func addRemovedLink(ctx context.Context, home, id string) error {
	if id == "" || id == HostLinkID {
		return hub.BadRequest("%q is not the id of a node link", id)
	}
	// A canceled call must not leave half a removal.
	if err := withStore(home, func(st *store.Store) error { return st.AddRemovedLink(context.WithoutCancel(ctx), id) }); err != nil {
		return fmt.Errorf("link %s is removed, but Knoll cannot save this in knoll.db: %w. Dens that are still there stay as a lost link. "+
			"To delete them, run `knoll link rm %s` again", id, err, id)
	}
	return nil
}

func deleteRemovedLinks(ctx context.Context, home string, ids ...string) error {
	return withStore(home, func(st *store.Store) error {
		var errs []error
		for _, id := range ids {
			errs = append(errs, st.DeleteRemovedLink(context.WithoutCancel(ctx), id))
		}
		return errors.Join(errs...)
	})
}

// endedRemovals returns the removed links whose dens must go. A link that is in config.json again, because the
// file was restored, loses its proof and keeps its dens.
func endedRemovals(ctx context.Context, home string) ([]string, error) {
	var ids []string
	err := withStore(home, func(st *store.Store) (err error) {
		ids, err = st.RemovedLinks(ctx)
		return err
	})
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	err = UpdateFileConfig(home, func(fc *FileConfig) error {
		var kept []string
		ids = slices.DeleteFunc(ids, func(id string) bool {
			if !hasLink(fc.Links, id) {
				return false
			}
			kept = append(kept, id)
			return true
		})
		if len(kept) == 0 {
			return nil
		}
		slog.Warn("config.json has removed links again: these links and their dens stay", "links", kept)
		return deleteRemovedLinks(ctx, home, kept...)
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// deleteOrphans runs at the start: it deletes the dens of the links that a user removed, for example with
// `knoll link rm` while no server ran. It only warns about the dens of a lost link.
func (s *Server) deleteOrphans(ctx context.Context) {
	s.linkMu.Lock()
	defer s.linkMu.Unlock()
	ids, err := endedRemovals(ctx, s.home)
	if err != nil {
		s.log.Warn("read the removed links; no den is deleted", "err", err)
		return
	}
	for _, id := range ids {
		s.log.Info("deleting the dens of a removed link", "link", id)
		if err := s.deleteLinkDens(ctx, id); err != nil {
			s.log.Warn("delete the dens of a removed link", "link", id, "err", err)
		}
	}
	lost, err := LostLinks(ctx, s.home)
	if err != nil {
		s.log.Warn("look for lost links", "err", err)
	}
	for _, l := range lost {
		if !l.Removed {
			s.log.Warn("config.json has no link for some dens. Knoll keeps the dens. Restore the config.json that has the link, "+
				"move the dens with `knoll link move-dens`, or delete them with `knoll link rm`", "link", l.ID, "dens", l.Dens)
		}
	}
}

// deleteKnownLink is DeleteLink for a caller of a relay: only the local hub deletes the dens of a lost link.
func (s *Server) deleteKnownLink(ctx context.Context, id string) error {
	s.linkMu.Lock()
	defer s.linkMu.Unlock()
	fc, err := ReadFileConfig(s.home)
	if err != nil {
		return err
	}
	if !hasLink(fc.Links, id) {
		return hub.NotFound("no link %q", id)
	}
	return s.deleteLink(ctx, id)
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

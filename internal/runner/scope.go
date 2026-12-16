package runner

import (
	"context"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/store"
)

type linkKey struct{}

// WithLink scopes ctx to one node link: new dens get knoll.link=<linkID>
// and only those are visible. Without a scope (local hub) all are visible.
func WithLink(ctx context.Context, linkID string) context.Context {
	return context.WithValue(ctx, linkKey{}, linkID)
}

// LinkFromContext returns the link scope of ctx; ok is false without one.
func LinkFromContext(ctx context.Context) (linkID string, ok bool) {
	linkID, ok = ctx.Value(linkKey{}).(string)
	return linkID, ok
}

// visible reports whether the caller of ctx may see rec.
func visible(ctx context.Context, rec store.Record) bool {
	link, ok := LinkFromContext(ctx)
	return !ok || rec.LinkID == link
}

// setLink records the link scope of ctx on a new den.
func setLink(ctx context.Context, rec *store.Record) {
	link, ok := LinkFromContext(ctx)
	if !ok || link == "" {
		return
	}
	rec.LinkID = link
	labels := make(map[string]string, len(rec.Labels)+1)
	for k, v := range rec.Labels {
		labels[k] = v
	}
	labels[backend.LabelLink] = link
	rec.Labels = labels
}

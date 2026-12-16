package runner

import (
	"context"
	"io"

	"github.com/mburakdonmez/knoll/internal/model"
)

// CloneRelay carries a clone to another node through the relay of a link. The
// server implements it.
type CloneRelay interface {
	// Prepare sends the manifest: the target node makes the clone record (state creating).
	Prepare(ctx context.Context, linkID, cloneID string, m model.CloneManifest) (model.Den, error)
	// Send streams one section; body is zstd. The answer counts the decoded bytes.
	Send(ctx context.Context, linkID, cloneID, section string, body io.Reader) (model.CloneSection, error)
	// Finish compares the sections, then the target node creates and starts the clone.
	Finish(ctx context.Context, linkID, cloneID string, f model.CloneFinish) (model.Den, error)
	// State reads the clone on the target node, after a lost Finish answer.
	State(ctx context.Context, linkID, cloneID string) (model.CloneState, error)
	// Abort makes the target node remove the partial clone.
	Abort(ctx context.Context, linkID, cloneID string) error
}

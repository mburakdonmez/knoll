package docker

import (
	"context"
	"net/http/httptrace"
	"strings"
	"sync"

	"github.com/moby/moby/client"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// dialTrace keeps the result of each connection of one call, nil for one that worked. The Docker client replaces most of them with the text
// "Cannot connect to the Docker daemon", also a time limit and too many open files.
type dialTrace struct {
	mu   sync.Mutex
	errs []error
}

func traceDials(ctx context.Context) (context.Context, *dialTrace) {
	t := &dialTrace{}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{ConnectDone: func(_, _ string, err error) {
		t.mu.Lock()
		t.errs = append(t.errs, err)
		t.mu.Unlock()
	}}), t
}

// proof is backend.Proof for the error of a call of the client. A name can have several
// addresses: when one connection worked or failed in another way, the refusal of the others proves nothing.
func (t *dialTrace) proof(err error) error {
	if !client.IsErrConnectionFailed(err) {
		return nil
	}
	if p := backend.Proof(err); p != nil {
		return p
	}
	if strings.HasPrefix(err.Error(), "permission denied") { // the client drops the error, and a Windows pipe has no trace
		return backend.ErrAway
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var proof error
	for _, e := range t.errs {
		if proof = backend.Proof(e); proof == nil {
			return nil
		}
	}
	return proof
}

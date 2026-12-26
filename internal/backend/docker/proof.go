package docker

import (
	"context"
	"net/http/httptrace"
	"strings"
	"sync"

	"github.com/moby/moby/client"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// dialTrace keeps the errors of the connections of one call. The Docker client replaces most of them with the text
// "Cannot connect to the Docker daemon", also a time limit and too many open files.
type dialTrace struct {
	mu   sync.Mutex
	errs []error
}

func traceDials(ctx context.Context) (context.Context, *dialTrace) {
	t := &dialTrace{}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{ConnectDone: func(_, _ string, err error) {
		if err != nil {
			t.mu.Lock()
			t.errs = append(t.errs, err)
			t.mu.Unlock()
		}
	}}), t
}

// proof is backend.Proof for the error of a call of the client. One connection that failed in another way (a name can
// have several addresses) proves nothing.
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

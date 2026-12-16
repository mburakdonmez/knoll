package server

import (
	"context"
	"errors"
	"fmt"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// secretResolver is the runner.SecretResolver of this process: it asks the
// relay of a link for the secret values of a den.
type secretResolver struct{ s *Server }

func (r secretResolver) ResolveSecrets(ctx context.Context, linkID string, req model.SecretResolveRequest) (model.SecretResolveResponse, error) {
	if linkID == HostLinkID {
		h, err := r.host()
		if err != nil {
			return model.SecretResolveResponse{}, err
		}
		return h.relay.ResolveLocal(ctx, r.s.nodeID, req)
	}
	api, nodeID, err := r.api(linkID)
	if err != nil {
		return model.SecretResolveResponse{}, err
	}
	return api.ResolveSecrets(ctx, nodeID, req)
}

func (r secretResolver) UseSecret(ctx context.Context, linkID string, req model.SecretUseResolveRequest) (model.SecretUseResolveResponse, error) {
	var out model.SecretUseResolveResponse
	var err error
	if linkID == HostLinkID {
		h, herr := r.host()
		if herr != nil {
			return out, herr
		}
		out, err = h.relay.UseLocal(ctx, r.s.nodeID, req)
	} else {
		api, nodeID, aerr := r.api(linkID)
		if aerr != nil {
			return out, aerr
		}
		out, err = api.UseSecret(ctx, nodeID, req)
	}
	return out, relayRefusal(err)
}

// relayRefusal keeps the code and the message of a relay answer, so that the
// node answers its caller with them.
func relayRefusal(err error) error {
	var ae *tunnel.APIError
	if errors.As(err, &ae) && ae.Code != "" {
		return &runner.Error{Code: ae.Code, Message: ae.Message}
	}
	var ce interface{ ErrorCode() string }
	if errors.As(err, &ce) && ce.ErrorCode() != "" {
		return &runner.Error{Code: ce.ErrorCode(), Message: err.Error()}
	}
	return err
}

func (r secretResolver) host() (*hostRelay, error) {
	r.s.mu.Lock()
	h := r.s.host
	r.s.mu.Unlock()
	if h == nil {
		return nil, errors.New("this process hosts no relay now")
	}
	return h, nil
}

func (r secretResolver) api(linkID string) (*tunnel.API, string, error) {
	s := r.s
	s.mu.Lock()
	var link *StoredLink
	for _, l := range s.links {
		if l.ID == linkID {
			cp := l
			link = &cp
		}
	}
	insecure := s.cfg.InsecureRelay
	s.mu.Unlock()
	if link == nil {
		return nil, "", fmt.Errorf("no link %q on this node", linkID)
	}
	api, err := tunnel.NewAPI(link.RelayURL, link.NodeToken, insecure)
	if err != nil {
		return nil, "", err
	}
	return api, link.NodeID, nil
}

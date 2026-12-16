package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// cloneRelay is the runner.CloneRelay of this process: it carries a clone to
// another node through the relay of a link, in process for the hosted relay.
// An answer of the relay or the target node is a *runner.Error; any other
// error means the answer was lost.
type cloneRelay struct{ s *Server }

var _ runner.CloneRelay = cloneRelay{}

func (r cloneRelay) Prepare(ctx context.Context, linkID, cloneID string, m model.CloneManifest) (model.Den, error) {
	var b model.Den
	if linkID == HostLinkID {
		h, err := secretResolver(r).host()
		if err != nil {
			return b, err
		}
		b, err = h.relay.PrepareCloneLocal(ctx, r.s.nodeID, cloneID, m)
		return b, cloneRefusal(err)
	}
	return b, r.call(ctx, linkID, cloneID, http.MethodPost, jsonBody(m), "application/json", &b, "prepare")
}

func (r cloneRelay) Send(ctx context.Context, linkID, cloneID, section string, body io.Reader) (model.CloneSection, error) {
	var out model.CloneSection
	if linkID == HostLinkID {
		h, err := secretResolver(r).host()
		if err != nil {
			return out, err
		}
		out, err = h.relay.SendCloneLocal(ctx, r.s.nodeID, cloneID, section, body)
		return out, cloneRefusal(err)
	}
	return out, r.call(ctx, linkID, cloneID, http.MethodPut, body, "application/zstd", &out, "sections", section)
}

func (r cloneRelay) Finish(ctx context.Context, linkID, cloneID string, f model.CloneFinish) (model.Den, error) {
	var b model.Den
	if linkID == HostLinkID {
		h, err := secretResolver(r).host()
		if err != nil {
			return b, err
		}
		b, err = h.relay.FinishCloneLocal(ctx, r.s.nodeID, cloneID, f)
		return b, cloneRefusal(err)
	}
	return b, r.call(ctx, linkID, cloneID, http.MethodPost, jsonBody(f), "application/json", &b, "finish")
}

func (r cloneRelay) State(ctx context.Context, linkID, cloneID string) (model.CloneState, error) {
	var st model.CloneState
	if linkID == HostLinkID {
		h, err := secretResolver(r).host()
		if err != nil {
			return st, err
		}
		st, err = h.relay.CloneStateLocal(ctx, r.s.nodeID, cloneID)
		return st, cloneRefusal(err)
	}
	return st, r.call(ctx, linkID, cloneID, http.MethodGet, nil, "", &st)
}

func (r cloneRelay) Abort(ctx context.Context, linkID, cloneID string) error {
	if linkID == HostLinkID {
		h, err := secretResolver(r).host()
		if err != nil {
			return err
		}
		return cloneRefusal(h.relay.AbortCloneLocal(ctx, r.s.nodeID, cloneID))
	}
	return r.call(ctx, linkID, cloneID, http.MethodPost, nil, "", nil, "abort")
}

// call sends one request to /api/v1/nodes/<node>/clones/<cloneID>/<sub...> at
// the relay of the link, with the node token. A zstd body streams chunked;
// out nil drops the answer.
func (r cloneRelay) call(ctx context.Context, linkID, cloneID, method string, body io.Reader, ctype string, out any, sub ...string) error {
	u, token, err := r.url(linkID, cloneID, sub...)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if ctype == "application/zstd" {
		req.ContentLength = -1
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("clone %s at the relay: %w", cloneID, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return cloneAnswerError(resp)
	}
	if out == nil {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		return fmt.Errorf("clone %s at the relay: decode the answer: %w", cloneID, err)
	}
	return nil
}

// url is the clone URL at the relay of the link and the node token of the link.
func (r cloneRelay) url(linkID, cloneID string, sub ...string) (string, string, error) {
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
		return "", "", fmt.Errorf("no link %q on this node", linkID)
	}
	u, err := tunnel.CheckRelayURL(link.RelayURL, insecure)
	if err != nil {
		return "", "", err
	}
	u = u.JoinPath(append([]string{"api/v1/nodes", link.NodeID, "clones", cloneID}, sub...)...)
	return u.String(), link.NodeToken, nil
}

// cloneAnswerError keeps the code, message and detail of an error answer.
func cloneAnswerError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var eb model.ErrorBody
	if json.Unmarshal(raw, &eb) == nil && eb.Error.Code != "" {
		d := eb.Error
		return &runner.Error{Code: d.Code, Message: d.Message, Detail: d.Detail, Kind: d.Kind, Engine: d.Engine}
	}
	msg := strings.TrimSpace(string(raw))
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	return &runner.Error{Code: statusCode(resp.StatusCode), Message: fmt.Sprintf("relay: HTTP %d %s", resp.StatusCode, msg)}
}

func statusCode(status int) string {
	switch status {
	case http.StatusNotFound:
		return model.ErrNotFound
	case http.StatusConflict:
		return model.ErrConflict
	case http.StatusUnauthorized:
		return model.ErrUnauthorized
	case http.StatusForbidden:
		return model.ErrForbidden
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return model.ErrBadRequest
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return model.ErrUnavailable
	}
	return model.ErrInternal
}

// cloneRefusal maps an answer of the in-process relay to a *runner.Error.
func cloneRefusal(err error) error {
	var ae *apiclient.Error
	if errors.As(err, &ae) {
		return &runner.Error{Code: ae.Code, Message: ae.Message, Detail: ae.Detail, Kind: ae.Kind, Engine: ae.Engine}
	}
	return relayRefusal(err)
}

func jsonBody(v any) io.Reader {
	b, _ := json.Marshal(v)
	return bytes.NewReader(b)
}

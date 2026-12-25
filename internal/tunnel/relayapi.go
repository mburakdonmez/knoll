package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// API is a small client of a relay's HTTP API.
type API struct {
	BaseURL string // checked with CheckRelayURL
	Token   string // session, API or node token, may be empty
	Team    string // X-Knoll-Team, may be empty
	HTTP    *http.Client
}

// WithTeam returns a copy of a that sends X-Knoll-Team: team.
func (a *API) WithTeam(team string) *API {
	c := *a
	c.Team = team
	return &c
}

// NewAPI validates the relay URL and returns a client.
func NewAPI(relayURL, token string, insecure bool) (*API, error) {
	u, err := CheckRelayURL(relayURL, insecure)
	if err != nil {
		return nil, err
	}
	return &API{BaseURL: u.String(), Token: token, HTTP: &http.Client{Timeout: 30 * time.Second}}, nil
}

// APIError is an error answer of a relay.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("relay: %s (%d %s)", e.Message, e.Status, e.Code)
	}
	return fmt.Sprintf("relay: HTTP %d", e.Status)
}

// HTTPStatus and ErrorCode let HTTP layers pass the relay's answer on.
func (e *APIError) HTTPStatus() int   { return e.Status }
func (e *APIError) ErrorCode() string { return e.Code }

// apiError reads the error answer of a relay.
func apiError(resp *http.Response) error {
	e := &APIError{Status: resp.StatusCode}
	var eb model.ErrorBody
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&eb) == nil {
		e.Code, e.Message = eb.Error.Code, eb.Error.Message
	}
	return e
}

func (a *API) do(ctx context.Context, method, path string, in, out any) error {
	_, err := a.doHeader(ctx, method, path, in, out)
	return err
}

// doHeader is do that also returns the header of a 2xx answer.
func (a *API) doHeader(ctx context.Context, method, path string, in, out any) (http.Header, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	}
	if a.Team != "" {
		req.Header.Set("X-Knoll-Team", a.Team)
	}
	hc := a.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("relay %s: %w", a.BaseURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, apiError(resp)
	}
	if out == nil {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return resp.Header, nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		return nil, fmt.Errorf("relay %s %s: decode: %w", method, path, err)
	}
	return resp.Header, nil
}

// Info is GET /api/v1/relay/info.
func (a *API) Info(ctx context.Context) (model.RelayInfo, error) {
	var v model.RelayInfo
	return v, a.do(ctx, http.MethodGet, "/api/v1/relay/info", nil, &v)
}

// Signup creates an account and returns its first session.
func (a *API) Signup(ctx context.Context, c model.Credentials) (model.Session, error) {
	var v model.Session
	return v, a.do(ctx, http.MethodPost, "/api/v1/auth/signup", c, &v)
}

// Login returns a new session.
func (a *API) Login(ctx context.Context, c model.Credentials) (model.Session, error) {
	var v model.Session
	return v, a.do(ctx, http.MethodPost, "/api/v1/auth/login", c, &v)
}

// Logout ends the session of a.Token.
func (a *API) Logout(ctx context.Context) error {
	return a.do(ctx, http.MethodPost, "/api/v1/auth/logout", nil, nil)
}

// DeviceStart starts a browser-confirmed login.
func (a *API) DeviceStart(ctx context.Context, client string) (model.DeviceAuth, error) {
	var v model.DeviceAuth
	return v, a.do(ctx, http.MethodPost, "/api/v1/auth/device", model.DeviceAuthRequest{Client: client}, &v)
}

// DeviceToken polls a device login. While it waits the error is an
// *APIError with status 428.
func (a *API) DeviceToken(ctx context.Context, deviceCode string) (model.Session, error) {
	var v model.Session
	return v, a.do(ctx, http.MethodPost, "/api/v1/auth/device/token", model.DeviceTokenRequest{DeviceCode: deviceCode}, &v)
}

// TokenLogin exchanges a one-time login token for a session.
func (a *API) TokenLogin(ctx context.Context, token, client string) (model.Session, error) {
	var v model.Session
	return v, a.do(ctx, http.MethodPost, "/api/v1/auth/token-login", model.TokenLoginRequest{Token: token, Client: client}, &v)
}

// Register registers a node with a.Token or req.Code.
func (a *API) Register(ctx context.Context, req model.RegisterNodeRequest) (model.RegisterNodeResponse, error) {
	var v model.RegisterNodeResponse
	return v, a.do(ctx, http.MethodPost, "/api/v1/nodes/register", req, &v)
}

// Nodes lists the nodes of the current team (a.Team) the caller may view.
func (a *API) Nodes(ctx context.Context) ([]model.NodeSummary, error) {
	var v []model.NodeSummary
	return v, a.do(ctx, http.MethodGet, "/api/v1/nodes", nil, &v)
}

// NodeDens lists the dens of one node of the current team that the
// caller may view.
// problem is model.InvalidDen when the relay left out dens that are not valid.
func (a *API) NodeDens(ctx context.Context, nodeID string) (v []model.Den, problem string, err error) {
	problem, err = a.nodeList(ctx, nodeID, "/api/v1/dens", &v)
	return v, problem, err
}

// nodeList reads path of one node into out.
func (a *API) nodeList(ctx context.Context, nodeID, path string, out any) (problem string, err error) {
	h, err := a.doHeader(ctx, http.MethodGet, "/api/v1/nodes/"+url.PathEscape(nodeID)+path, nil, out)
	if h.Get(model.InvalidDensHeader) != "" {
		problem = model.InvalidDen
	}
	return problem, err
}

// NodeMetricsCurrent is GET /api/v1/metrics/current of one node of the
// current team, with the dens the caller may view.
// problem: see NodeDens.
func (a *API) NodeMetricsCurrent(ctx context.Context, nodeID string) (v model.MetricsCurrent, problem string, err error) {
	problem, err = a.nodeList(ctx, nodeID, "/api/v1/metrics/current", &v)
	return v, problem, err
}

// Me describes the caller, their teams and the current team.
func (a *API) Me(ctx context.Context) (model.Me, error) {
	var v model.Me
	return v, a.do(ctx, http.MethodGet, "/api/v1/me", nil, &v)
}

// DeleteNode forgets the node in the current team; a node token unregisters
// its own link.
func (a *API) DeleteNode(ctx context.Context, nodeID string) error {
	return a.do(ctx, http.MethodDelete, "/api/v1/nodes/"+url.PathEscape(nodeID), nil, nil)
}

// maxResolveBody bounds a resolve answer: SecretMaxRefs values of
// SecretMaxValue bytes in base64, plus JSON.
const maxResolveBody = model.SecretMaxRefs*model.SecretMaxValue*4/3 + 1<<20

// ResolveSecrets is POST /api/v1/nodes/{nodeID}/secrets/resolve with the
// node token: the values of the secrets of one den start. It zeros the
// raw answer after decoding. The caller zeros the values.
func (a *API) ResolveSecrets(ctx context.Context, nodeID string, req model.SecretResolveRequest) (model.SecretResolveResponse, error) {
	var out model.SecretResolveResponse
	err := a.postSecrets(ctx, "/api/v1/nodes/"+url.PathEscape(nodeID)+"/secrets/resolve", req, &out, func() {
		for i := range out.Secrets {
			clear(out.Secrets[i].Value)
		}
		out = model.SecretResolveResponse{}
	})
	return out, err
}

// UseSecret is POST /api/v1/nodes/{nodeID}/secrets/use with the node token:
// the value of one secret use in a running den. The caller zeros the value.
func (a *API) UseSecret(ctx context.Context, nodeID string, req model.SecretUseResolveRequest) (model.SecretUseResolveResponse, error) {
	var out model.SecretUseResolveResponse
	err := a.postSecrets(ctx, "/api/v1/nodes/"+url.PathEscape(nodeID)+"/secrets/use", req, &out, func() {
		clear(out.Value)
		out = model.SecretUseResolveResponse{}
	})
	return out, err
}

// CheckEntrances is POST /api/v1/nodes/{nodeID}/entrances/check with the
// node token: whether the den entrances ids may still run.
func (a *API) CheckEntrances(ctx context.Context, nodeID string, ids []string) (model.EntranceCheckResponse, error) {
	var v model.EntranceCheckResponse
	return v, a.do(ctx, http.MethodPost, "/api/v1/nodes/"+url.PathEscape(nodeID)+"/entrances/check", model.EntranceCheckRequest{IDs: ids}, &v)
}

// postSecrets posts in and decodes an answer with secret values into out.
// It zeros the raw answer, and calls wipe when the answer does not decode.
func (a *API) postSecrets(ctx context.Context, path string, in, out any, wipe func()) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, a.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	hreq.Header.Set("Content-Type", "application/json")
	if a.Token != "" {
		hreq.Header.Set("Authorization", "Bearer "+a.Token)
	}
	hc := a.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(hreq)
	if err != nil {
		return fmt.Errorf("relay %s: %w", a.BaseURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return apiError(resp)
	}
	var buf bytes.Buffer
	if n := resp.ContentLength; n > 0 && n <= maxResolveBody {
		buf.Grow(int(n) + bytes.MinRead) // one buffer: no stale copies to zero
	}
	_, err = buf.ReadFrom(io.LimitReader(resp.Body, maxResolveBody+1))
	raw := buf.Bytes()
	defer clear(raw[:cap(raw)])
	if err != nil {
		return fmt.Errorf("relay %s: read the secrets: %w", a.BaseURL, err)
	}
	if len(raw) > maxResolveBody {
		return fmt.Errorf("relay %s: the secrets answer is too large", a.BaseURL)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		// The JSON error may quote the answer: do not pass it on.
		wipe()
		return fmt.Errorf("relay %s: the secrets answer is not valid JSON", a.BaseURL)
	}
	return nil
}

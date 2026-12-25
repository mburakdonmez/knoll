package tunnel

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// The labels keep a MAC of the node from being a MAC of the relay.
const (
	identityNodeLabel  = "knoll relay identity v1 node"
	identityRelayLabel = "knoll relay identity v1 relay"
)

const (
	identityTimeout   = 10 * time.Second
	maxIdentityAnswer = 256 << 10
)

// NormalizeRelayURL checks a relay base URL as CheckRelayURL does and gives
// its one spelling: lowercase scheme and host (only A to Z), no default port,
// no trailing slash, no query. Two URLs with the same result dial the same
// host, port and path.
func NormalizeRelayURL(raw string, insecure bool) (string, error) {
	u, err := CheckRelayURL(raw, insecure)
	if err != nil {
		return "", err
	}
	if u.User != nil {
		return "", errors.New("relay URL: remove the user name and password")
	}
	host, port := lowerHost(u.Hostname()), u.Port()
	if host == "" {
		return "", errors.New("relay URL has no host")
	}
	if port == "443" && u.Scheme == "https" || port == "80" && u.Scheme == "http" {
		port = ""
	}
	switch {
	case port != "":
		u.Host = net.JoinHostPort(host, port)
	case strings.Contains(host, ":"):
		u.Host = "[" + host + "]"
	default:
		u.Host = host
	}
	return u.String(), nil
}

// RelayKey is a relay URL in its one spelling, to compare it. A URL that is not valid stays as it is.
func RelayKey(relayURL string) string {
	if u, err := NormalizeRelayURL(relayURL, true); err == nil {
		return u
	}
	return relayURL
}

// SameRelay reports whether two relay URLs are equal, in any spelling. One relay can have several URLs.
func SameRelay(a, b string) bool { return RelayKey(a) == RelayKey(b) }

// lowerHost changes only A to Z: strings.ToLower gives some other letters an
// ASCII form, and that is another host. It stops at "%", because the name of an
// IPv6 zone is case-sensitive.
func lowerHost(host string) string {
	b := []byte(host)
	for i, c := range b {
		if c == '%' {
			break
		}
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// VouchesFor reports whether a relay with publicURL may prove its identity to
// a node that dials rawURL: rawURL is the public URL, or a loopback URL without
// a path. Another URL can be a server that forwards the challenge.
func VouchesFor(publicURL, rawURL string) bool {
	got, err := NormalizeRelayURL(rawURL, true)
	if err != nil {
		return false
	}
	if loopback, path := loopbackURL(got); loopback && !path {
		return true
	}
	want, err := NormalizeRelayURL(publicURL, true)
	return err == nil && got == want
}

// loopbackURL reports whether a normalized relay URL is loopback, and whether it has a path.
func loopbackURL(normalized string) (loopback, path bool) {
	u, err := url.Parse(normalized)
	return err == nil && isLoopback(u.Hostname()), err != nil || u.Path != ""
}

// IdentityKey is the HMAC key of a node token: its SHA-256, which the relay stores.
func IdentityKey(token string) []byte {
	k := sha256.Sum256([]byte(token))
	return k[:]
}

// NodeIdentityMAC proves that the sender of rq holds the node token.
func NodeIdentityMAC(key []byte, rq model.RelayIdentityRequest) []byte {
	return identityMAC(identityNodeLabel, key, rq)
}

// RelayIdentityMAC proves that the server that answers rq is the relay.
func RelayIdentityMAC(key []byte, rq model.RelayIdentityRequest) []byte {
	return identityMAC(identityRelayLabel, key, rq)
}

func identityMAC(label string, key []byte, rq model.RelayIdentityRequest) []byte {
	m := hmac.New(sha256.New, key)
	var n [4]byte
	for _, f := range [][]byte{[]byte(label), []byte(rq.TeamID), []byte(rq.NodeID), rq.Nonce, []byte(rq.URL)} {
		binary.BigEndian.PutUint32(n[:], uint32(len(f)))
		m.Write(n[:])
		m.Write(f)
	}
	return m.Sum(nil)
}

// IdentityError is a failed CheckRelayIdentity. It never holds text of the
// server, because nobody proved who the server is.
type IdentityError struct {
	status  int
	message string
}

func (e *IdentityError) Error() string { return e.message }

// HTTPStatus is the status for an HTTP answer.
func (e *IdentityError) HTTPStatus() int { return e.status }

// ErrorCode is the model.Err* code.
func (e *IdentityError) ErrorCode() string {
	switch e.status {
	case http.StatusBadRequest:
		return model.ErrBadRequest
	case http.StatusConflict:
		return model.ErrConflict
	}
	return model.ErrUnavailable
}

func identityErr(status int, format string, args ...any) error {
	return &IdentityError{status: status, message: fmt.Sprintf(format, args...)}
}

// CheckRelayIdentity makes sure that the server at relayURL (a result of
// NormalizeRelayURL) is the relay that gave token to node nodeID in team
// teamID. It never sends the token or its hash. It follows no redirect.
func CheckRelayIdentity(ctx context.Context, relayURL, teamID, nodeID, token string) error {
	if loopback, path := loopbackURL(relayURL); loopback && path {
		return identityErr(http.StatusBadRequest, "the URL %s is a loopback URL with a path, and a relay does not prove its identity for it. Use the loopback URL without the path, or the public URL of the relay", relayURL)
	}
	ctx, cancel := context.WithTimeout(ctx, identityTimeout)
	defer cancel()
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	var info model.RelayInfo
	status, ok, err := identityCall(ctx, hc, http.MethodGet, relayURL, "/api/v1/relay/info", nil, &info)
	switch {
	case err != nil:
		return err
	case status != http.StatusOK || !ok || info.Version == "":
		return identityErr(http.StatusConflict, "the server at %s is not a Knoll relay (HTTP %d)", relayURL, status)
	case !slices.Contains(model.InferFeatures(info.Version, info.APIFeatures, model.RelayFeatureSince), model.RelayFeatureIdentity):
		return identityErr(http.StatusConflict, "the relay at %s is too old to prove that it is the relay of this link. Upgrade the relay to Knoll v%s or newer, then try again",
			relayURL, model.RelayFeatureSince[model.RelayFeatureIdentity])
	}

	rq := model.RelayIdentityRequest{TeamID: teamID, NodeID: nodeID, Nonce: make([]byte, 32), URL: relayURL}
	if _, err := rand.Read(rq.Nonce); err != nil {
		return err
	}
	key := IdentityKey(token)
	rq.MAC = NodeIdentityMAC(key, rq)
	var out struct {
		model.RelayIdentityResponse
		model.ErrorBody
	}
	status, ok, err = identityCall(ctx, hc, http.MethodPost, relayURL, "/api/v1/relay/identity", rq, &out)
	switch {
	case err != nil:
		return err
	case status == http.StatusUnauthorized:
		return identityErr(http.StatusConflict, "the relay at %s does not know this link: it is another relay, or the team or the node token is not valid there", relayURL)
	case status == http.StatusConflict && out.Error.Detail == model.DetailURLNotVouched:
		return identityErr(http.StatusConflict, "the relay does not confirm that %s is its URL. First make sure that the URL is correct and that you control this host, because another server can also cause this error. Only then set --public-url (KNOLL_PUBLIC_URL) of the relay to this URL and restart the relay. Or use the public URL that the relay has now", relayURL)
	case status != http.StatusOK:
		return identityErr(http.StatusBadGateway, "the relay at %s could not do the identity check (HTTP %d)", relayURL, status)
	case !ok || !hmac.Equal(out.MAC, RelayIdentityMAC(key, rq)):
		return identityErr(http.StatusConflict, "the server at %s did not prove that it is the relay of this link", relayURL)
	}
	return nil
}

// identityCall does one request without credentials. ok reports whether the
// answer is JSON for out within the size limit. An answer that a later try can
// change (5xx, 429, cut, too slow) is an error.
func identityCall(ctx context.Context, hc *http.Client, method, relayURL, path string, in, out any) (status int, ok bool, err error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, false, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, relayURL+path, body)
	if err != nil {
		return 0, false, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ue, isURL := errors.AsType[*url.Error](err); isURL {
			err = ue.Err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("no answer in %s", identityTimeout)
		}
		return 0, false, identityErr(http.StatusBadGateway, "cannot reach the relay at %s: %v", relayURL, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return 0, false, identityErr(http.StatusConflict, "the server at %s sends a redirect, and Knoll does not follow it. Give the final URL of the relay", relayURL)
	case resp.StatusCode == http.StatusTooManyRequests:
		return 0, false, identityErr(http.StatusTooManyRequests, "the relay at %s got too many attempts. Wait a minute, then try again", relayURL)
	case resp.StatusCode >= 500:
		return 0, false, identityErr(http.StatusBadGateway, "the relay at %s does not answer now (HTTP %d). Try again", relayURL, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxIdentityAnswer+1))
	if err != nil {
		return 0, false, identityErr(http.StatusBadGateway, "the relay at %s does not answer now: its answer is not complete. Try again", relayURL)
	}
	return resp.StatusCode, len(b) <= maxIdentityAnswer && json.Unmarshal(b, out) == nil, nil
}

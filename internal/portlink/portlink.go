// Package portlink holds what the hub and the relay share for port links:
// the /p/<token>/ URLs that reach the HTTP proxy of a den port.
package portlink

import (
	"crypto/rand"
	"encoding/base32"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Idle is how long a token lives without requests.
const Idle = 24 * time.Hour

// Sandbox is the CSP of a port page under a shared origin: the page gets an
// opaque origin, so it cannot read the storage of the Knoll UI.
const Sandbox = "sandbox allow-scripts allow-forms allow-popups allow-popups-to-escape-sandbox allow-modals allow-downloads"

// NewToken returns a random token that fits in a host name label.
func NewToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}

// Tokens maps tokens to grants of type T in memory: a restart ends them.
type Tokens[T any] struct {
	// TTL is how long a token lives without use. Zero is Idle.
	TTL time.Duration

	mu    sync.Mutex
	byTok map[string]*entry[T]
	byKey map[string]*entry[T]
}

type entry[T any] struct {
	token   string
	key     string
	grant   T
	expires time.Time
}

// Mint returns the live token of key, or a new one for grant.
func (t *Tokens[T]) Mint(key string, grant T, now time.Time) (string, time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.byTok == nil {
		t.byTok, t.byKey = map[string]*entry[T]{}, map[string]*entry[T]{}
	}
	if e := t.byKey[key]; e != nil && now.Before(e.expires) {
		e.expires = now.Add(t.ttl())
		return e.token, e.expires
	}
	for k, e := range t.byKey {
		if !now.Before(e.expires) {
			delete(t.byKey, k)
			delete(t.byTok, e.token)
		}
	}
	e := &entry[T]{token: NewToken(), key: key, grant: grant, expires: now.Add(t.ttl())}
	t.byTok[e.token], t.byKey[key] = e, e
	return e.token, e.expires
}

// Use returns the grant of a live token and moves its expiry forward.
func (t *Tokens[T]) Use(token string, now time.Time) (T, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.byTok[token]
	if e == nil || !now.Before(e.expires) {
		var zero T
		return zero, false
	}
	e.expires = now.Add(t.ttl())
	return e.grant, true
}

// Take returns the grant of a live token and ends the token: a one-time code.
func (t *Tokens[T]) Take(token string, now time.Time) (T, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.byTok[token]
	var zero T
	if e == nil {
		return zero, false
	}
	delete(t.byTok, token)
	delete(t.byKey, e.key)
	if !now.Before(e.expires) {
		return zero, false
	}
	return e.grant, true
}

// Drop ends every token whose grant matches.
func (t *Tokens[T]) Drop(match func(T) bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for tok, e := range t.byTok {
		if match(e.grant) {
			delete(t.byTok, tok)
			delete(t.byKey, e.key)
		}
	}
}

func (t *Tokens[T]) ttl() time.Duration {
	if t.TTL > 0 {
		return t.TTL
	}
	return Idle
}

// Sandboxed adds the headers of a port page under a shared origin: the CSP
// sandbox, no referrer (the path holds the token), and CORS for the opaque
// origin of the sandbox when the app sets none.
func Sandboxed(w http.ResponseWriter, origin string) http.ResponseWriter {
	return &sandboxWriter{ResponseWriter: w, nullOrigin: origin == "null"}
}

type sandboxWriter struct {
	http.ResponseWriter
	nullOrigin bool
	wrote      bool
}

func (s *sandboxWriter) WriteHeader(code int) {
	if !s.wrote {
		s.wrote = true
		h := s.Header()
		h.Add("Content-Security-Policy", Sandbox)
		h.Set("Referrer-Policy", "no-referrer")
		if s.nullOrigin && h.Get("Access-Control-Allow-Origin") == "" {
			h.Set("Access-Control-Allow-Origin", "null")
		}
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *sandboxWriter) Write(b []byte) (int, error) {
	if !s.wrote {
		s.WriteHeader(http.StatusOK)
	}
	return s.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach Flush and Hijack (WebSockets).
func (s *sandboxWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// Redirect answers /p/<token> with a relative redirect to /p/<token>/.
func Redirect(w http.ResponseWriter, token string) {
	w.Header().Set("Location", token+"/")
	w.WriteHeader(http.StatusPermanentRedirect)
}

// Expired answers a request with an unknown or expired token.
func Expired(w http.ResponseWriter) {
	http.Error(w, "This port link expired. Open the port again in Knoll.", http.StatusNotFound)
}

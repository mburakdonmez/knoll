package portlink

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"
)

func TestTokens(t *testing.T) {
	var ts Tokens[int]
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a, exp := ts.Mint("k1", 1, now)
	if !regexp.MustCompile(`^[a-z2-7]{26}$`).MatchString(a) || !exp.Equal(now.Add(Idle)) {
		t.Fatalf("token %q expires %v", a, exp)
	}
	if b, _ := ts.Mint("k1", 1, now.Add(time.Hour)); b != a {
		t.Fatal("a live key got a new token")
	}
	if c, _ := ts.Mint("k2", 2, now); c == a {
		t.Fatal("two keys share a token")
	}
	// Use moves the expiry forward.
	if g, ok := ts.Use(a, now.Add(Idle)); !ok || g != 1 {
		t.Fatalf("use: %d %v", g, ok)
	}
	if _, ok := ts.Use(a, now.Add(2*Idle-time.Second)); !ok {
		t.Fatal("a used token expired early")
	}
	if _, ok := ts.Use(a, now.Add(4*Idle)); ok {
		t.Fatal("an idle token still works")
	}
	if d, _ := ts.Mint("k1", 1, now.Add(4*Idle)); d == a {
		t.Fatal("an expired token came back")
	}
	if _, ok := ts.Use("nope", now); ok {
		t.Fatal("unknown token works")
	}
}

func TestSandboxed(t *testing.T) {
	rec := httptest.NewRecorder()
	w := Sandboxed(rec, "null")
	w.Header().Set("Content-Security-Policy", "default-src 'self'")
	w.Write([]byte("x"))
	h := rec.Result().Header
	if got := h.Values("Content-Security-Policy"); len(got) != 2 || got[1] != Sandbox {
		t.Fatalf("csp %q", got)
	}
	if h.Get("Referrer-Policy") != "no-referrer" || h.Get("Access-Control-Allow-Origin") != "null" {
		t.Fatalf("headers %v", h)
	}
	rec = httptest.NewRecorder()
	w = Sandboxed(rec, "https://example.com")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(204)
	if got := rec.Result().Header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("app CORS replaced: %q", got)
	}
	if http.NewResponseController(w).Flush() != nil {
		t.Fatal("flush does not reach the writer")
	}
}

package relay

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// rateLimiter is a token bucket per client IP: burst attempts, refilled
// evenly over per.
type rateLimiter struct {
	burst float64
	rate  float64 // tokens per second
	now   func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	swept   time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newRateLimiter(burst int, per time.Duration, now func() time.Time) *rateLimiter {
	return &rateLimiter{
		burst:   float64(burst),
		rate:    float64(burst) / per.Seconds(),
		now:     now,
		buckets: map[string]*bucket{},
	}
}

// allow takes one token for key; when none is left it returns the wait.
func (l *rateLimiter) allow(key string) (time.Duration, bool) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.swept) > 10*time.Minute {
		for k, b := range l.buckets {
			if l.refill(b, now) >= l.burst {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = l.refill(b, now)
	b.last = now
	if b.tokens < 1 {
		return time.Duration((1 - b.tokens) / l.rate * float64(time.Second)), false
	}
	b.tokens--
	return 0, true
}

func (l *rateLimiter) refill(b *bucket, now time.Time) float64 {
	t := b.tokens + now.Sub(b.last).Seconds()*l.rate
	if t > l.burst {
		t = l.burst
	}
	return t
}

// parseTrustedProxy reads --trusted-proxy: IP addresses or CIDRs, comma-separated.
func parseTrustedProxy(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if p, err := netip.ParsePrefix(part); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy %q: want an IP address or a CIDR such as 10.0.0.0/8", part)
		}
		out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
	}
	return out, nil
}

// CheckTrustedProxy validates a --trusted-proxy value.
func CheckTrustedProxy(s string) error {
	_, err := parseTrustedProxy(s)
	return err
}

func (rl *Relay) trusted(host string) bool {
	a, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, p := range rl.proxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func peerHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// fromProxy reports whether the peer is a trusted proxy, whose X-Forwarded-* headers count.
func (rl *Relay) fromProxy(r *http.Request) bool { return rl.trusted(peerHost(r)) }

type clientKey struct{}

// ClientAddrs stores the client address of each request for clientIP. X-Forwarded-For counts only
// through trusted proxies (--trusted-proxy): the client is its last address that is not a trusted proxy.
func (rl *Relay) ClientAddrs(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Context().Value(clientKey{}).(string); !ok {
			r = r.WithContext(context.WithValue(r.Context(), clientKey{}, rl.resolveClient(r)))
		}
		h.ServeHTTP(w, r)
	})
}

func (rl *Relay) resolveClient(r *http.Request) string {
	host := peerHost(r)
	if !rl.trusted(host) {
		return host
	}
	parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(parts[i]))
		if err != nil {
			break
		}
		host = a.Unmap().String()
		if !rl.trusted(host) {
			break
		}
	}
	return host
}

// clientIP is the client address that ClientAddrs stored, else the peer address.
func clientIP(r *http.Request) string {
	if v, ok := r.Context().Value(clientKey{}).(string); ok {
		return v
	}
	return peerHost(r)
}

func retryAfter(d time.Duration) string {
	s := int(d.Seconds() + 0.999)
	if s < 1 {
		s = 1
	}
	return strconv.Itoa(s)
}

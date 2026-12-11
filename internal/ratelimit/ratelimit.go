// Package ratelimit keeps in-memory token buckets per key. mcpkg runs one
// web process today, so per-process limits are enough to stop one noisy
// workspace or client from starving the others (D02).
package ratelimit

import (
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"
)

// maxKeys bounds the keys a Limiter stores (M2), so that a flood of new
// addresses can't grow its memory without bound.
const maxKeys = 100000

// Limiter allows rate events per second per key, with bursts up to burst.
type Limiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	buckets map[string]*bucket
	lastGC  time.Time
	Now     func() time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

// New returns a Limiter. Per hour: New(n/3600.0, n).
func New(perSecond float64, burst int) *Limiter {
	return &Limiter{rate: perSecond, burst: float64(burst), buckets: map[string]*bucket{}, Now: time.Now}
}

// Allow takes one token for key. When none is left it returns false and how
// long until the next one.
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.Now()
	if now.Sub(l.lastGC) > time.Minute {
		l.gc(now)
	}
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= maxKeys {
			l.evict(now)
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * l.rate
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	return false, time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
}

// gc drops the keys that have been idle for 10 minutes.
func (l *Limiter) gc(now time.Time) {
	for k, b := range l.buckets {
		if now.Sub(b.last) > 10*time.Minute {
			delete(l.buckets, k)
		}
	}
	l.lastGC = now
}

// evict makes room for a new key once maxKeys are stored: it drops the idle
// keys and, if that isn't enough, the least recently used tenth. A dropped
// key starts again with a full bucket.
func (l *Limiter) evict(now time.Time) {
	l.gc(now)
	if len(l.buckets) < maxKeys {
		return
	}
	keys := make([]string, 0, len(l.buckets))
	for k := range l.buckets {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return l.buckets[keys[i]].last.Before(l.buckets[keys[j]].last) })
	for _, k := range keys[:len(keys)/10] {
		delete(l.buckets, k)
	}
}

// Key is the address a per-address limit counts: ClientIP, except that an
// IPv6 address counts as its /64, the block one host usually gets (M2).
func Key(r *http.Request) string {
	ip := ClientIP(r)
	if a, err := netip.ParseAddr(ip); err == nil && a.Is6() && !a.Is4In6() {
		if p, err := a.Prefix(64); err == nil {
			return p.String()
		}
	}
	return ip
}

// ClientIP is the visitor's address. Behind Caddy the last X-Forwarded-For
// entry is the address Caddy saw; earlier entries are client-supplied and
// ignored.
func ClientIP(r *http.Request) string {
	// TrustedProxy, when the server wraps its router with it, has already
	// resolved the address from the configured proxy chain.
	if ip, ok := r.Context().Value(verifiedIPKey{}).(string); ok {
		return ip
	}
	ip := r.Header.Get("X-Forwarded-For")
	if i := strings.LastIndex(ip, ","); i >= 0 {
		ip = ip[i+1:]
	}
	if ip = strings.TrimSpace(ip); ip == "" {
		ip, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	return ip
}

// RetryAfter writes a 429 with a Retry-After header.
func RetryAfter(w http.ResponseWriter, wait time.Duration, msg string) {
	secs := int(wait/time.Second) + 1
	w.Header().Set("Retry-After", itoa(secs))
	http.Error(w, msg, http.StatusTooManyRequests)
}

func itoa(n int) string {
	if n <= 0 {
		return "1"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

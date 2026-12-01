// Package ratelimit keeps in-memory token buckets per key. mcpkg runs one
// web process today, so per-process limits are enough to stop one noisy
// workspace or client from starving the others (D02).
package ratelimit

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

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
		for k, b := range l.buckets {
			if now.Sub(b.last) > 10*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.lastGC = now
	}
	b, ok := l.buckets[key]
	if !ok {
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

// ClientIP is the visitor's address. Behind Caddy the last X-Forwarded-For
// entry is the address Caddy saw; earlier entries are client-supplied and
// ignored.
func ClientIP(r *http.Request) string {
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

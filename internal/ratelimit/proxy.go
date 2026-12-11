package ratelimit

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

type verifiedIPKey struct{}

// TrustedProxy wraps the router. Only configured proxy CIDRs may supply XFF.
// The edge must append the socket peer to XFF and the app port must be private.
// Use narrow proxy addresses; never trust 0.0.0.0/0 or ::/0.
func TrustedProxy(next http.Handler, trusted []netip.Prefix) http.Handler {
	contains := func(ip netip.Addr) bool {
		for _, p := range trusted {
			if p.Contains(ip) {
				return true
			}
		}
		return false
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		peer, err := netip.ParseAddr(host)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		peer = peer.Unmap()
		if contains(peer) {
			header := r.Header.Get("X-Forwarded-For")
			if len(header) > 2048 {
				http.Error(w, "invalid proxy chain", 400)
				return
			}
			parts := strings.Split(header, ",")
			if len(parts) > 16 {
				http.Error(w, "invalid proxy chain", 400)
				return
			}
			for i := len(parts) - 1; i >= 0 && contains(peer); i-- {
				candidate, err := netip.ParseAddr(strings.TrimSpace(parts[i]))
				if err != nil {
					break
				}
				peer = candidate.Unmap()
			}
		}
		ctx := context.WithValue(r.Context(), verifiedIPKey{}, peer.String())
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

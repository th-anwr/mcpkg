package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestForwardedAddressOnlyFromTrustedProxy(t *testing.T) {
	for _, tc := range []struct{ peer, xff, want string }{
		{"203.0.113.4:5000", "1.1.1.1", "203.0.113.4"},
		{"127.0.0.1:5000", "1.1.1.1, 203.0.113.4", "203.0.113.4"},
		{"127.0.0.1:5000", "malformed", "127.0.0.1"},
	} {
		r := httptest.NewRequest("GET", "https://mcpkglabs.com", nil)
		r.RemoteAddr = tc.peer
		r.Header.Set("X-Forwarded-For", tc.xff)
		h := TrustedProxy(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := ClientIP(r); got != tc.want {
				t.Errorf("got %s want %s", got, tc.want)
			}
		}), []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
}

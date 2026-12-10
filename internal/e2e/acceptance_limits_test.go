// Gates for N4 and M2 (fix list): per-address limits on the catalogue
// connector and the HTML search page, IPv6 addresses counted by /64, and a
// sign-in limit that an address shared by an office or carrier NAT can live
// with.
package e2e

import (
	"io"
	"net/http"
	"testing"
)

// limitedAfter sends up to tries requests from the address xff, and returns
// how many went through before the first 429, or -1 if none was refused.
func (a *webApp) limitedAfter(method, path, xff string, tries int) int {
	a.t.Helper()
	for i := 0; i < tries; i++ {
		r, err := http.NewRequest(method, a.site+path, nil)
		if err != nil {
			a.t.Fatal(err)
		}
		r.Header.Set("X-Forwarded-For", xff)
		resp, err := noRedirects.Do(r)
		if err != nil {
			a.t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			return i
		}
	}
	return -1
}

func TestM2_CatalogueConnectorIsRateLimited(t *testing.T) {
	a := newWebApp(t)
	if n := a.limitedAfter(http.MethodPost, "/mcp/catalogue", "198.51.100.7", 400); n < 0 {
		t.Errorf("NOT BUILT (M2, N4): 400 requests from one address to /mcp/catalogue were never refused with 429; limit the catalogue connector per address")
	}
}

func TestM1_SearchPageIsRateLimited(t *testing.T) {
	a := newWebApp(t)
	if n := a.limitedAfter(http.MethodGet, "/search?q=github", "198.51.100.8", 400); n < 0 {
		t.Errorf("NOT BUILT (M1, M2): 400 requests from one address to the HTML /search page were never refused with 429; limit it per address like /api/search")
	}
}

func TestM1_RateLimitsCountIPv6By64(t *testing.T) {
	a := newWebApp(t)
	if n := a.limitedAfter(http.MethodGet, "/api/search?q=github", "2001:db8:7:9::1", 400); n < 0 {
		t.Fatalf("setup: /api/search never refused 2001:db8:7:9::1")
	}
	if n := a.limitedAfter(http.MethodGet, "/api/search?q=github", "2001:db8:7:9::2", 1); n != 0 {
		t.Errorf("NOT BUILT (M1, M2): once 2001:db8:7:9::1 was limited, 2001:db8:7:9::2 in the same /64 could still search; one host usually gets a whole /64, so count IPv6 addresses by /64")
	}
	if n := a.limitedAfter(http.MethodGet, "/api/search?q=github", "2001:db8:7:a::1", 1); n == 0 {
		t.Errorf("2001:db8:7:a::1, in another /64, was limited too")
	}
}

func TestM1_SignInStartAllowsASharedAddress(t *testing.T) {
	a := newWebApp(t)
	if n := a.limitedAfter(http.MethodGet, "/auth/github/start", "198.51.100.9", 25); n >= 0 {
		t.Errorf("NOT BUILT (M1, M2): sign-in start refused one address after %d requests; offices and carrier NAT put many people behind one address, so allow bursts of at least 25", n)
	}
}

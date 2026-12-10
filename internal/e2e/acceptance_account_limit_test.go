package e2e

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// N4 gate, second half (fix list: "limit per address now, per account after
// N3"), owned by the reviewer. It failed on main until the catalogue
// connector limited each account. It runs in the go job, which the deploy
// gate requires. If it fails, fix the code, not the gate.

// TestM2_CatalogueIsRateLimitedPerAccount: one account's catalogue token used
// from many addresses is still limited. Up to 400 tools/list calls, each from
// its own address, so that no address reaches its own limit, meet a 429.
func TestM2_CatalogueIsRateLimitedPerAccount(t *testing.T) {
	a := newWebApp(t)
	resource := a.site + "/mcp/catalogue"
	access, _ := a.oauthToken(a.h.signIn("dave"), resource)["access_token"].(string)
	limited := 0
	for i := 1; i <= 400 && limited == 0; i++ {
		r, err := http.NewRequest(http.MethodPost, resource, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("Authorization", "Bearer "+access)
		// Documentation addresses: 203.0.113.1-250, then 192.0.2.1-150.
		xff := fmt.Sprintf("203.0.113.%d", i)
		if i > 250 {
			xff = fmt.Sprintf("192.0.2.%d", i-250)
		}
		r.Header.Set("X-Forwarded-For", xff)
		resp, err := noRedirects.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusOK:
		case http.StatusTooManyRequests:
			limited = i
		default:
			t.Fatalf("catalogue call %d with dave's token: HTTP %d", i, resp.StatusCode)
		}
	}
	if limited == 0 {
		t.Errorf("NOT BUILT (M2, fix list N4): 400 catalogue calls with one account's token, each from its own address, were never refused with 429; limit the catalogue connector per account as well as per address")
	}
}

package egress

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The address check runs on every dial, so a redirect from an allowed host
// can't reach a private address or a cloud metadata service (handoff rev
// 1.5, section 14: Network). GitHub's runners have a live metadata service at
// 169.254.169.254, so a missing check would show up there as an HTTP answer.
func TestClientRefusesRedirectToPrivate(t *testing.T) {
	for _, target := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/",
		"http://[fd00:ec2::254]/latest/meta-data/",
	} {
		srv := httptest.NewServer(http.RedirectHandler(target, http.StatusFound))
		resp, err := Client(Options{AllowLoopback: true}).Get(srv.URL)
		srv.Close()
		if err == nil {
			resp.Body.Close()
			t.Errorf("redirect to %s was followed: HTTP %d", target, resp.StatusCode)
		}
	}
}

package upstream

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/upstream/oauthtest"
)

const redirect = "https://mcpkg.test/oauth/upstream/callback"

func TestBearerParams(t *testing.T) {
	for _, tc := range []struct {
		header          string
		ok              bool
		metadata, scope string
	}{
		{`Bearer resource_metadata="https://a.example/m", scope="read write"`, true, "https://a.example/m", "read write"},
		{`Basic realm="x", Bearer error="invalid_token", resource_metadata="https://r.example"`, true, "https://r.example", ""},
		{`Basic realm="x"`, false, "", ""},
		{`bearer scope=read`, true, "", "read"},
		{`Negotiate abc==, Bearer scope="a\"b"`, true, "", `a"b`},
		{`Bearer`, true, "", ""},
		{`Bearer scope="unterminated`, true, "", "unterminated"},
		{`=, Bearer scope=x`, true, "", "x"},
	} {
		p, ok := bearerParams(tc.header)
		if ok != tc.ok || p["resource_metadata"] != tc.metadata || p["scope"] != tc.scope {
			t.Errorf("%s: got %v %v", tc.header, p, ok)
		}
	}
}

func TestResourceCovers(t *testing.T) {
	server, _ := url.Parse("https://mcp.example.com/mcp")
	for resource, want := range map[string]bool{
		"https://mcp.example.com/mcp":   true,
		"https://mcp.example.com":       true,
		"https://mcp.example.com/":      true,
		"https://MCP.example.com/mcp/":  true,
		"https://mcp.example.com/mc":    false,
		"https://mcp.example.com/mcp/x": false,
		"https://other.example.com/mcp": false,
		"http://mcp.example.com/mcp":    false,
	} {
		if got := resourceCovers(resource, server); got != want {
			t.Errorf("%s: %v, want %v", resource, got, want)
		}
	}
}

func clientFor(pool *x509.CertPool) *http.Client {
	return egress.Client(egress.Options{AllowLoopback: true, RootCAs: pool})
}

// signIn plays the browser: it opens the authorization URL and returns the
// query of the redirect back to mcpkg.
func signIn(t *testing.T, hc *http.Client, c Client, state, verifier string) url.Values {
	t.Helper()
	u, err := c.AuthorizeURL(redirect, state, verifier)
	if err != nil {
		t.Fatal(err)
	}
	browser := *hc
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := browser.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	loc, err := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || err != nil || loc.Scheme+"://"+loc.Host+loc.Path != redirect {
		t.Fatalf("authorize: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	return loc.Query()
}

func TestRegisteredClientRefreshRotates(t *testing.T) {
	fake := oauthtest.New(t)
	fake.SetExpiresIn(3600)
	hc := clientFor(fake.Pool)
	ctx := context.Background()

	d, err := Discover(ctx, hc, fake.URL+"/mcp")
	if err != nil {
		t.Fatal(err)
	}
	if d.Server.Issuer != fake.URL+"/as" || d.Resource != fake.URL+"/mcp" || d.Scope != "read" || d.Registration(false) != "registered" {
		t.Fatalf("discovery: %+v", d)
	}
	c, err := Register(ctx, hc, d, "", redirect)
	if err != nil || c.Source != "registered" || c.AuthMethod != "none" || c.Secret != "" || c.ID == "" {
		t.Fatalf("register: %+v %v", c, err)
	}

	// A code only works with its own verifier, and only once.
	back := signIn(t, hc, c, "state-1", NewSecret())
	if back.Get("state") != "state-1" || back.Get("code") == "" || c.CheckIssuer(back.Get("iss")) != nil {
		t.Fatalf("redirect back: %v", back)
	}
	if _, err := c.Exchange(ctx, hc, back.Get("code"), NewSecret(), redirect, time.Now()); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("a wrong verifier: %v", err)
	}

	verifier := NewSecret()
	back = signIn(t, hc, c, "state-2", verifier)
	now := time.Now()
	tok, err := c.Exchange(ctx, hc, back.Get("code"), verifier, redirect, now)
	if err != nil || tok.AccessToken != "access-1" || tok.RefreshToken != "refresh-1" || !tok.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("exchange: %+v %v", tok, err)
	}
	if tok.Expiring(now) || !tok.Expiring(now.Add(time.Hour-30*time.Second)) {
		t.Error("Expiring should start a minute before the end")
	}
	next, err := c.Refresh(ctx, hc, tok.RefreshToken, now)
	if err != nil || next.AccessToken != "access-2" || next.RefreshToken != "refresh-2" {
		t.Fatalf("refresh: %+v %v", next, err)
	}
	if _, err := c.Refresh(ctx, hc, tok.RefreshToken, now); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("a rotated refresh token worked again: %v", err)
	}
}

func TestManualClientAndIssuer(t *testing.T) {
	fake := oauthtest.New(t)
	fake.NoRegistration = true
	fake.IssParameter = true
	hc := clientFor(fake.Pool)
	ctx := context.Background()

	d, err := Discover(ctx, hc, fake.URL+"/mcp")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Register(ctx, hc, d, "", redirect); !errors.Is(err, ErrManualClient) {
		t.Fatalf("register without a registration endpoint: %v", err)
	}
	if _, err := ManualClient(d, "", ""); err == nil {
		t.Error("an empty client ID was accepted")
	}
	secret := "s3cret:+/ &"
	fake.AddClient("manual app", secret, "client_secret_basic", redirect)
	c, err := ManualClient(d, "manual app", secret)
	if err != nil || c.AuthMethod != "client_secret_basic" || c.Source != "manual" {
		t.Fatalf("manual client: %+v %v", c, err)
	}
	verifier := NewSecret()
	back := signIn(t, hc, c, "s", verifier)
	if err := c.CheckIssuer(back.Get("iss")); err != nil {
		t.Fatal(err)
	}
	if c.CheckIssuer("") == nil || c.CheckIssuer("https://evil.example") == nil {
		t.Error("a missing or different iss was accepted")
	}
	if _, err := c.Exchange(ctx, hc, back.Get("code"), verifier, redirect, time.Now()); err != nil {
		t.Fatalf("exchange with client_secret_basic: %v", err)
	}
}

func TestMetadataDocumentClient(t *testing.T) {
	fake := oauthtest.New(t)
	fake.MetadataDocuments = true
	hc := clientFor(fake.Pool)
	ctx := context.Background()
	d, err := Discover(ctx, hc, fake.URL+"/mcp")
	if err != nil {
		t.Fatal(err)
	}
	doc := "https://mcpkg.test/oauth/upstream/client.json"
	c, err := Register(ctx, hc, d, doc, redirect)
	if err != nil || c.Source != "metadata_document" || c.ID != doc || c.AuthMethod != "none" {
		t.Fatalf("register: %+v %v", c, err)
	}
	verifier := NewSecret()
	back := signIn(t, hc, c, "s", verifier)
	if _, err := c.Exchange(ctx, hc, back.Get("code"), verifier, redirect, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverRefuses(t *testing.T) {
	var srv *httptest.Server
	mode := ""
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case mode == "open":
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/mcp":
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+srv.URL+`/prm"`)
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/prm" && mode == "foreign":
			writeTestJSON(w, `{"resource":"https://elsewhere.example/mcp","authorization_servers":["`+srv.URL+`"]}`)
		case r.URL.Path == "/prm":
			writeTestJSON(w, `{"resource":"`+srv.URL+`/mcp","authorization_servers":["`+srv.URL+`"]}`)
		case r.URL.Path == "/.well-known/oauth-authorization-server" && mode == "plain":
			writeTestJSON(w, `{"issuer":"`+srv.URL+`","authorization_endpoint":"`+srv.URL+`/a","token_endpoint":"`+srv.URL+`/t","code_challenge_methods_supported":["plain"]}`)
		case r.URL.Path == "/.well-known/oauth-authorization-server" && mode == "issuer":
			writeTestJSON(w, `{"issuer":"https://evil.example","authorization_endpoint":"`+srv.URL+`/a","token_endpoint":"`+srv.URL+`/t","code_challenge_methods_supported":["S256"]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	hc := clientFor(pool)
	for _, m := range []string{"open", "foreign", "plain", "issuer", "none"} {
		mode = m
		_, err := Discover(context.Background(), hc, srv.URL+"/mcp")
		if err == nil || (m == "open") != errors.Is(err, ErrNoOAuth) {
			t.Errorf("%s: %v", m, err)
		}
	}
	if _, err := Discover(context.Background(), hc, "http://mcp.example.com/mcp"); err == nil {
		t.Error("an http endpoint was accepted")
	}
}

func writeTestJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
	"github.com/mcpkg/mcpkg/internal/mcpauth"
)

// TestMCPOAuthFlow walks an MCP client through discovery, registration,
// consent, the code exchange with PKCE, gateway calls and refresh-token
// rotation, including reuse detection.
func TestMCPOAuthFlow(t *testing.T) {
	h := newConsoleHarness(t)
	db := h.store.DB
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	site := srv.URL

	gw := gateway.New(db, nil, egress.Client(egress.Options{AllowLoopback: true}), nil)
	gw.SiteURL = site
	mux.Handle("/mcp/{gateway}", gw.Handler())
	render := func(w http.ResponseWriter, _ *http.Request, c mcpauth.Consent) {
		if c.Error != "" {
			w.WriteHeader(http.StatusBadRequest)
		}
		_ = json.NewEncoder(w).Encode(c)
	}
	mcpauth.New(db, h.api.Auth, site, nil, render).Routes(mux)

	alice, bob, carol := h.signIn("alice"), h.signIn("bob"), h.signIn("carol")
	ws := h.call(alice, http.MethodPost, "/api/v1/workspaces", `{"name":"Acme"}`)
	base := "/api/v1/workspaces/" + ws.body["id"].(string)
	link, _ := h.call(alice, http.MethodPost, base+"/invites", `{}`).body["url"].(string)
	h.expect("bob joins", h.call(bob, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+link[strings.Index(link, "#")+1:]+`"}`), http.StatusOK)
	var bobID int64
	for _, x := range h.call(alice, http.MethodGet, base, "").body["members"].([]any) {
		if m := x.(map[string]any); m["name"] == "bob" {
			bobID = int64(m["id"].(float64))
		}
	}
	g := h.call(alice, http.MethodPost, base+"/gateways", `{"name":"Engineering","kind":"shared"}`)
	gwID, pub := int64(g.body["id"].(float64)), g.body["public_id"].(string)
	h.id("bob may enter", h.call(alice, http.MethodPost, base+"/grants", fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, bobID, gwID)))
	resource := site + "/mcp/" + pub

	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	getJSON := func(u string, out any) int {
		t.Helper()
		resp, err := http.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_ = json.NewDecoder(resp.Body).Decode(out)
		return resp.StatusCode
	}

	// 1. Discovery from the gateway's 401.
	resp, err := http.Post(resource, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	metaURL := site + "/.well-known/oauth-protected-resource/mcp/" + pub
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), `resource_metadata="`+metaURL+`"`) {
		t.Fatalf("401 challenge: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	var prm struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	if code := getJSON(metaURL, &prm); code != http.StatusOK || prm.Resource != resource || len(prm.AuthorizationServers) != 1 || prm.AuthorizationServers[0] != site {
		t.Fatalf("resource metadata: %d %+v", code, prm)
	}
	var asm map[string]any
	if code := getJSON(site+"/.well-known/oauth-authorization-server", &asm); code != http.StatusOK || asm["token_endpoint"] != site+"/oauth/token" {
		t.Fatalf("server metadata: %d %v", code, asm)
	}

	// 2. Registration.
	resp, err = http.Post(site+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"Test App","redirect_uris":["http://127.0.0.1:9/cb"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&reg)
	resp.Body.Close()
	clientID, _ := reg["client_id"].(string)
	if resp.StatusCode != http.StatusCreated || clientID == "" {
		t.Fatalf("register: %d %v", resp.StatusCode, reg)
	}
	if resp, _ := http.Post(site+"/oauth/register", "application/json", strings.NewReader(`{"redirect_uris":["javascript:alert(1)"]}`)); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a javascript: redirect was registered: %d", resp.StatusCode)
	}

	// 3. Consent.
	verifier := strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {"http://127.0.0.1:9/cb"}, "state": {"xyz"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "resource": {resource}, "scope": {"mcp"}}
	authorize := func(who string) *http.Response {
		t.Helper()
		r, _ := http.NewRequest(http.MethodGet, site+"/oauth/authorize?"+q.Encode(), nil)
		if who != "" {
			r.AddCookie(&http.Cookie{Name: authn.SessionCookie, Value: who})
		}
		resp, err := noRedirect.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if resp := authorize(""); resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "/signin?next=") {
		t.Errorf("signed out: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp := authorize(carol); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a non-member got the consent page: %d", resp.StatusCode)
	}
	resp = authorize(bob)
	var consent mcpauth.Consent
	_ = json.NewDecoder(resp.Body).Decode(&consent)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || consent.ClientName != "Test App" || consent.GatewayName != "Engineering" {
		t.Fatalf("consent: %d %+v", resp.StatusCode, consent)
	}
	decide := func(decision string) *url.URL {
		t.Helper()
		form := url.Values{"decision": {decision}}
		for k, v := range consent.Params {
			form.Set(k, v)
		}
		r, _ := http.NewRequest(http.MethodPost, site+"/oauth/authorize", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", site)
		r.AddCookie(&http.Cookie{Name: authn.SessionCookie, Value: bob})
		resp, err := noRedirect.Do(r)
		if err != nil || resp.StatusCode != http.StatusFound {
			t.Fatalf("decide %s: %v %v", decision, resp, err)
		}
		loc, _ := url.Parse(resp.Header.Get("Location"))
		return loc
	}
	if loc := decide("deny"); loc.Query().Get("error") != "access_denied" || loc.Query().Get("state") != "xyz" {
		t.Errorf("deny: %s", loc)
	}
	loc := decide("approve")
	code := loc.Query().Get("code")
	if code == "" || loc.Query().Get("state") != "xyz" || loc.Query().Get("iss") != site || loc.Host != "127.0.0.1:9" {
		t.Fatalf("approve: %s", loc)
	}

	// 4. Token exchange.
	tokenReq := func(form url.Values) (int, map[string]any) {
		t.Helper()
		resp, err := http.PostForm(site+"/oauth/token", form)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID}, "redirect_uri": {"http://127.0.0.1:9/cb"},
		"code_verifier": {strings.Repeat("w", 50)}, "resource": {resource}}
	if c, out := tokenReq(exchange); c != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Errorf("wrong verifier: %d %v", c, out)
	}
	exchange.Set("code_verifier", verifier)
	c, tok := tokenReq(exchange)
	access, _ := tok["access_token"].(string)
	refresh, _ := tok["refresh_token"].(string)
	if c != http.StatusOK || !strings.HasPrefix(access, "mcpkg_oat_") || refresh == "" {
		t.Fatalf("exchange: %d %v", c, tok)
	}
	if c, out := tokenReq(exchange); c != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Errorf("code reuse: %d %v", c, out)
	}

	// 5. The access token works at the gateway.
	connect := func(token string) error {
		cl := mcp.NewClient(&mcp.Implementation{Name: "oauth-client", Version: "1"}, nil)
		s, err := cl.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: resource,
			HTTPClient: &http.Client{Transport: gwBearer{token, http.DefaultTransport}}}, nil)
		if err != nil {
			return err
		}
		defer func() { _ = s.Close() }()
		_, err = s.ListTools(context.Background(), nil)
		return err
	}
	if err := connect(access); err != nil {
		t.Fatalf("gateway with an OAuth token: %v", err)
	}

	// 6. Refresh rotation and reuse detection.
	refreshForm := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}}
	c, tok2 := tokenReq(refreshForm)
	access2, _ := tok2["access_token"].(string)
	if c != http.StatusOK || access2 == "" || access2 == access {
		t.Fatalf("refresh: %d %v", c, tok2)
	}
	if err := connect(access2); err != nil {
		t.Fatalf("refreshed token: %v", err)
	}
	if c, out := tokenReq(refreshForm); c != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Errorf("refresh reuse: %d %v", c, out)
	}
	if err := connect(access2); err == nil {
		t.Error("the token chain should be revoked after refresh-token reuse")
	}

	// 7. Connected apps: a fresh approval is listed and can be revoked.
	exchange.Set("code", decide("approve").Query().Get("code"))
	c, tok3 := tokenReq(exchange)
	access3, _ := tok3["access_token"].(string)
	if c != http.StatusOK || access3 == "" {
		t.Fatalf("second approval: %d %v", c, tok3)
	}
	apps, _ := h.call(bob, http.MethodGet, base+"/apps", "").body["apps"].([]any)
	if len(apps) != 1 || apps[0].(map[string]any)["client_name"] != "Test App" {
		t.Fatalf("connected apps: %v", apps)
	}
	appID := int64(apps[0].(map[string]any)["id"].(float64))
	h.expect("carol can't revoke", h.call(carol, http.MethodDelete, fmt.Sprintf("%s/apps/%d", base, appID), ""), http.StatusNotFound)
	h.expect("bob revokes the app", h.call(bob, http.MethodDelete, fmt.Sprintf("%s/apps/%d", base, appID), ""), http.StatusNoContent)
	if err := connect(access3); err == nil {
		t.Error("a revoked app still reached the gateway")
	}
}

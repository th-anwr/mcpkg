package e2e

// M3 owner-gateway gates, owned by the reviewer. All pass since 1dd3db2, so
// they run in the go job and the deploy gate guards them.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/config"
	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/store"
	"github.com/mcpkg/mcpkg/internal/web"
)

// These M3 gates go past TestM3_OwnerGatewaySchema and
// TestM3_OwnerGatewayEndpoint: they sign in to /mcp/owner/{public_id} with the
// real OAuth flow and call tools through it (handoff 5.3 and 7).

// TestM3_OwnerGatewaySignInAndCall: the owner finishes the real OAuth flow
// for their owner gateway (register, consent, code exchange) and calls a tool
// of an attached workspace through search_tools and call_tool.
func TestM3_OwnerGatewaySignInAndCall(t *testing.T) {
	up := newM3Upstream(t, "team-secret", "team_echo", "team")
	a := newM3App(t, up)
	alice := a.h.signIn("alice")
	wsID, base := a.m3Workspace(alice, "Acme")
	a.m3Connection(alice, base, wsID, a.m3Principal(wsID, "alice"), "workspace", "Team", up.srv.URL, "team-secret")
	pub := a.m3Provision(alice)
	token, err := a.m3TryOwnerToken(alice, pub)
	if err != nil {
		t.Fatalf("the owner can't finish OAuth sign-in to their owner gateway: %v", err)
	}
	endpoint := a.site + "/mcp/owner/" + pub
	s := mcpSession(t, endpoint, token)
	name := m3Find(m3Search(t, s, "team_echo"), "team_echo")
	if name == "" {
		t.Fatal("search_tools on the owner gateway doesn't list team_echo from the attached workspace")
	}
	if text, failed := m3Call(s, name, "hi"); failed || !strings.Contains(text, "team: hi") || up.calls.Load() != 1 {
		t.Errorf("call_tool %s through the owner gateway: %q (failed %v), upstream calls %d; want \"team: hi\" from one call", name, text, failed, up.calls.Load())
	}
}

// TestM3_OwnerGatewayActsAsTheCaller: the owner gateway acts as its own
// account and never as another member of a workspace (handoff 5.3: dispatch
// resolves "the actual caller"). Alice's gateway never lists bob's personal
// connection. Once bob owns the workspace and alice is removed from it, her
// gateway lists and calls nothing from that workspace. The takeover is
// written to the database because there is no ownership-transfer API yet.
func TestM3_OwnerGatewayActsAsTheCaller(t *testing.T) {
	team := newM3Upstream(t, "team-secret", "team_echo", "team")
	private := newM3Upstream(t, "bob-secret", "bob_private", "bob")
	a := newM3App(t, team, private)
	alice, bob := a.h.signIn("alice"), a.h.signIn("bob")
	wsID, base := a.m3Workspace(alice, "Acme")
	a.m3Join(alice, bob, base)
	aliceP, bobP := a.m3Principal(wsID, "alice"), a.m3Principal(wsID, "bob")
	a.m3Connection(alice, base, wsID, aliceP, "workspace", "Team", team.srv.URL, "team-secret")
	a.m3Connection(bob, base, wsID, bobP, "personal", "Bob's", private.srv.URL, "bob-secret")
	pub := a.m3Provision(alice)
	endpoint := a.site + "/mcp/owner/" + pub
	s := mcpSession(t, endpoint, a.m3OwnerToken(alice, pub))

	names := m3Search(t, s, "")
	if m3Find(names, "bob_private") != "" {
		t.Errorf("alice's owner gateway lists bob's personal tool: %v", names)
	}
	name := m3Find(names, "team_echo")
	if name == "" {
		t.Fatalf("setup: alice's owner gateway should list the workspace tool team_echo; got %v", names)
	}
	if text, failed := m3Call(s, name, "before"); failed {
		t.Fatalf("setup: alice can't call team_echo while she owns the workspace: %s", text)
	}

	ctx := context.Background()
	db := a.h.store.DB
	if _, err := db.ExecContext(ctx, `UPDATE principals SET role = 'member', status = 'removed' WHERE id = $1`, aliceP); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE principals SET role = 'owner' WHERE id = $1`, bobP); err != nil {
		t.Fatal(err)
	}
	if after := m3Search(t, s, ""); len(after) != 0 {
		t.Errorf("after alice was removed from the workspace, her owner gateway still lists its tools %v: it acts as another owner, not as alice", after)
	}
	before := team.calls.Load()
	if text, failed := m3Call(s, name, "after"); !failed || team.calls.Load() != before {
		t.Errorf("after alice was removed from the workspace, call_tool %s still reached it: %q (failed %v)", name, text, failed)
	}
	if text, failed := m3Call(s, "bob_private", "after"); !failed || private.calls.Load() != 0 {
		t.Errorf("alice reached bob's personal connection through her owner gateway: %q (failed %v), calls %d", text, failed, private.calls.Load())
	}
}

// TestM3_OwnerGatewayEnforcesThePlan: once a workspace's free month is over
// and it has no paid plan, its gateways answer 402, and its tools can't be
// called through the owner gateway either (handoff 5.3).
func TestM3_OwnerGatewayEnforcesThePlan(t *testing.T) {
	up := newM3Upstream(t, "team-secret", "team_echo", "team")
	a := newM3App(t, up)
	alice := a.h.signIn("alice")
	wsID, base := a.m3Workspace(alice, "Acme")
	a.m3Connection(alice, base, wsID, a.m3Principal(wsID, "alice"), "workspace", "Team", up.srv.URL, "team-secret")
	legacy, legacyURL := a.m3GatewayToken(alice, base, wsID)
	pub := a.m3Provision(alice)
	endpoint := a.site + "/mcp/owner/" + pub
	s := mcpSession(t, endpoint, a.m3OwnerToken(alice, pub))
	name := m3Find(m3Search(t, s, "team_echo"), "team_echo")
	if name == "" {
		t.Fatal("setup: the owner gateway doesn't list team_echo during the free month")
	}
	if text, failed := m3Call(s, name, "trial"); failed {
		t.Fatalf("setup: a call during the free month failed: %s", text)
	}

	expire := `UPDATE workspaces SET trial_ends_at = now() - interval '1 day', paid_seat_blocks = 0, paid_until = NULL WHERE id = $1`
	if _, err := a.h.store.DB.ExecContext(context.Background(), expire, wsID); err != nil {
		t.Fatal(err)
	}
	if code := postToolsList(t, legacyURL, legacy); code != http.StatusPaymentRequired {
		t.Fatalf("setup: after the free month, the workspace's own gateway answered HTTP %d, want 402", code)
	}
	before := up.calls.Load()
	if text, failed := m3Call(s, name, "expired"); !failed || up.calls.Load() != before {
		t.Errorf("after the free month ended with no paid plan, the owner gateway still called %s: %q (failed %v)", name, text, failed)
	}
}

// TestM3_OwnerGatewayKeepsToolsApart: two attached workspaces expose a tool
// with the same name. The owner gateway lists both under names that tell
// them apart, and each name reaches its own workspace (handoff 5.3: dispatch
// resolves an immutable connection/workspace binding).
func TestM3_OwnerGatewayKeepsToolsApart(t *testing.T) {
	one := newM3Upstream(t, "one-secret", "echo", "one")
	two := newM3Upstream(t, "two-secret", "echo", "two")
	a := newM3App(t, one, two)
	alice := a.h.signIn("alice")
	ws1, base1 := a.m3Workspace(alice, "One")
	a.m3Connection(alice, base1, ws1, a.m3Principal(ws1, "alice"), "workspace", "GitHub", one.srv.URL, "one-secret")
	ws2, base2 := a.m3Workspace(alice, "Two")
	a.m3Connection(alice, base2, ws2, a.m3Principal(ws2, "alice"), "workspace", "GitHub", two.srv.URL, "two-secret")
	pub := a.m3Provision(alice)
	endpoint := a.site + "/mcp/owner/" + pub
	s := mcpSession(t, endpoint, a.m3OwnerToken(alice, pub))

	names := m3Search(t, s, "echo")
	if len(names) != 2 || names[0] == names[1] {
		t.Fatalf("the owner gateway should list two echo tools under distinct names, one per workspace; got %v", names)
	}
	replies := map[string]bool{}
	for _, name := range names {
		text, failed := m3Call(s, name, "x")
		if failed {
			t.Errorf("call_tool %s failed: %s", name, text)
		}
		replies[text] = true
	}
	if !replies["one: x"] || !replies["two: x"] || one.calls.Load() != 1 || two.calls.Load() != 1 {
		t.Errorf("each echo should reach its own workspace once; got replies %v, calls %d and %d", replies, one.calls.Load(), two.calls.Load())
	}
}

// m3Upstream is a remote MCP server with one tool, named as given, that
// answers "<reply>: <text>" to requests that carry its bearer secret.
type m3Upstream struct {
	srv   *httptest.Server
	calls atomic.Int32
}

func newM3Upstream(t *testing.T, secret, tool, reply string) *m3Upstream {
	t.Helper()
	u := &m3Upstream{}
	up := mcp.NewServer(&mcp.Implementation{Name: "m3-upstream", Version: "1"}, nil)
	schema := json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)
	up.AddTool(&mcp.Tool{Name: tool, Description: "test tool " + reply, InputSchema: schema},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			u.calls.Add(1)
			var in struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(req.Params.Arguments, &in)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: reply + ": " + in.Text}}}, nil
		})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return up }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	u.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// newM3App is newWebApp, except that its gateway may reach the given loopback
// test upstreams, which production egress refuses.
func newM3App(t *testing.T, upstreams ...*m3Upstream) *webApp {
	t.Helper()
	h := newConsoleHarness(t)
	var handler http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	cfg := config.Load()
	cfg.SiteURL = srv.URL
	cfg.GitHubClientID, cfg.GitHubClientSecret = "id", "secret"
	cfg.SessionSecret = "acceptance-session-secret"
	cfg.CustodyKey = base64.StdEncoding.EncodeToString(raw)
	s, err := web.New(cfg, store.New(h.store.DB), nil, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	if s.Gateway == nil {
		t.Fatal("the web process has no gateway")
	}
	pool := x509.NewCertPool()
	for _, u := range upstreams {
		pool.AddCert(u.srv.Certificate())
	}
	s.Gateway.HTTP = egress.Client(egress.Options{AllowLoopback: true, RootCAs: pool, Timeout: 30 * time.Second})
	handler = s.Handler()
	return &webApp{t: t, h: h, site: srv.URL}
}

// m3Workspace creates a workspace as who and returns its id and console path.
func (a *webApp) m3Workspace(who, name string) (int64, string) {
	a.t.Helper()
	resp, body := a.do(http.MethodPost, "/api/v1/workspaces", who, "application/json", fmt.Sprintf(`{"name":%q}`, name))
	var ws struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &ws); err != nil || resp.StatusCode != http.StatusCreated {
		a.t.Fatalf("create workspace %s: HTTP %d %s", name, resp.StatusCode, body)
	}
	var id int64
	if err := a.h.store.DB.QueryRowContext(context.Background(), `SELECT id FROM workspaces WHERE public_id = $1`, ws.ID).Scan(&id); err != nil {
		a.t.Fatal(err)
	}
	return id, "/api/v1/workspaces/" + ws.ID
}

// m3Principal returns the principal id, in a workspace, of the account that
// signed in as subject.
func (a *webApp) m3Principal(wsID int64, subject string) int64 {
	a.t.Helper()
	var id int64
	if err := a.h.store.DB.QueryRowContext(context.Background(), `SELECT p.id FROM principals p JOIN accounts acct ON acct.id = p.account_id
		WHERE p.workspace_id = $1 AND acct.subject = $2`, wsID, subject).Scan(&id); err != nil {
		a.t.Fatalf("principal of %s in workspace %d: %v", subject, wsID, err)
	}
	return id
}

// m3Join has owner invite joiner to the workspace at base, and joiner accept.
func (a *webApp) m3Join(owner, joiner, base string) {
	a.t.Helper()
	_, body := a.do(http.MethodPost, base+"/invites", owner, "application/json", `{}`)
	var inv struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &inv); err != nil || !strings.Contains(inv.URL, "#") {
		a.t.Fatalf("invite: %s", body)
	}
	token := inv.URL[strings.Index(inv.URL, "#")+1:]
	resp, body := a.do(http.MethodPost, "/api/v1/invites/accept", joiner, "application/json", `{"token":"`+token+`"}`)
	if resp.StatusCode != http.StatusOK {
		a.t.Fatalf("accept the invite: HTTP %d %s", resp.StatusCode, body)
	}
}

// m3DefaultGateway returns the id of the workspace's default gateway.
func (a *webApp) m3DefaultGateway(wsID int64) int64 {
	a.t.Helper()
	var id int64
	if err := a.h.store.DB.QueryRowContext(context.Background(), `SELECT id FROM gateways WHERE workspace_id = $1 AND is_default`, wsID).Scan(&id); err != nil {
		a.t.Fatalf("default gateway of workspace %d: %v", wsID, err)
	}
	return id
}

// m3Connection inserts a connection directly, because the API refuses
// loopback endpoints. It then stores the bearer secret through the console
// API as who, which makes the connection ready. A workspace connection is
// also selected into the workspace's default gateway, as the console does.
func (a *webApp) m3Connection(who, base string, wsID, owner int64, scope, name, endpoint, secret string) int64 {
	a.t.Helper()
	var id int64
	if err := a.h.store.DB.QueryRowContext(context.Background(), `INSERT INTO connections (workspace_id, owner_id, scope, name, endpoint_url, custody_mode)
		VALUES ($1, $2, $3, $4, $5, 'managed') RETURNING id`, wsID, owner, scope, name, endpoint).Scan(&id); err != nil {
		a.t.Fatal(err)
	}
	resp, body := a.do(http.MethodPut, fmt.Sprintf("%s/connections/%d/credential", base, id), who, "application/json", `{"kind":"bearer","value":"`+secret+`"}`)
	if resp.StatusCode != http.StatusNoContent {
		a.t.Fatalf("store the credential of %s: HTTP %d %s", name, resp.StatusCode, body)
	}
	if scope == "workspace" {
		path := fmt.Sprintf("%s/gateways/%d/connections/%d", base, a.m3DefaultGateway(wsID), id)
		if resp, body := a.do(http.MethodPut, path, who, "application/json", ""); resp.StatusCode != http.StatusNoContent {
			a.t.Fatalf("select %s into the default gateway: HTTP %d %s", name, resp.StatusCode, body)
		}
	}
	return id
}

// m3GatewayToken issues a token for the workspace's default gateway as who
// and returns it with the gateway's URL.
func (a *webApp) m3GatewayToken(who, base string, wsID int64) (string, string) {
	a.t.Helper()
	path := fmt.Sprintf("%s/gateways/%d/tokens", base, a.m3DefaultGateway(wsID))
	resp, body := a.do(http.MethodPost, path, who, "application/json", `{"name":"control"}`)
	var tok struct {
		Token string `json:"token"`
		URL   string `json:"url"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || resp.StatusCode != http.StatusCreated || tok.Token == "" || !strings.Contains(tok.URL, "/mcp/") {
		a.t.Fatalf("token for the default gateway: HTTP %d", resp.StatusCode)
	}
	return tok.Token, a.site + tok.URL[strings.Index(tok.URL, "/mcp/"):]
}

// m3Provision provisions who's owner gateway and returns its public id.
func (a *webApp) m3Provision(who string) string {
	a.t.Helper()
	code, pub := a.provisionOwnerGateway(who)
	if (code != http.StatusOK && code != http.StatusCreated) || pub == "" {
		a.t.Fatalf("provision the owner gateway: HTTP %d %q", code, pub)
	}
	return pub
}

// m3TryOwnerToken runs the MCP OAuth flow (ADR-0005) through the real consent
// page for who's owner gateway, as oauthToken does, and returns the access
// token or what failed.
func (a *webApp) m3TryOwnerToken(who, pub string) (string, error) {
	const redirect = "http://127.0.0.1:9/cb"
	resource := a.site + "/mcp/owner/" + pub
	resp, body := a.do(http.MethodPost, "/oauth/register", "", "application/json", `{"client_name":"Acceptance M3","redirect_uris":["`+redirect+`"]}`)
	var reg struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(body, &reg); err != nil || resp.StatusCode != http.StatusCreated || reg.ClientID == "" {
		return "", fmt.Errorf("register a client: HTTP %d %s", resp.StatusCode, body)
	}
	verifier := strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", reg.ClientID)
	q.Set("redirect_uri", redirect)
	q.Set("state", "acceptance")
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
	q.Set("code_challenge_method", "S256")
	q.Set("resource", resource)
	q.Set("scope", "mcp")
	resp, body = a.do(http.MethodGet, "/oauth/authorize?"+q.Encode(), who, "", "")
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("consent page: HTTP %d %s", resp.StatusCode, body)
	}
	form := url.Values{}
	for _, m := range hiddenInput.FindAllStringSubmatch(string(body), -1) {
		form.Set(html.UnescapeString(m[1]), html.UnescapeString(m[2]))
	}
	form.Set("decision", "approve")
	resp, body = a.do(http.MethodPost, "/oauth/authorize", who, "application/x-www-form-urlencoded", form.Encode())
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusFound || loc.Query().Get("code") == "" {
		return "", fmt.Errorf("approve: HTTP %d %q %s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	exchange := url.Values{}
	exchange.Set("grant_type", "authorization_code")
	exchange.Set("code", loc.Query().Get("code"))
	exchange.Set("client_id", reg.ClientID)
	exchange.Set("redirect_uri", redirect)
	exchange.Set("code_verifier", verifier)
	exchange.Set("resource", resource)
	resp, body = a.do(http.MethodPost, "/oauth/token", "", "application/x-www-form-urlencoded", exchange.Encode())
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || resp.StatusCode != http.StatusOK || tok.AccessToken == "" {
		return "", fmt.Errorf("code exchange: HTTP %d %s", resp.StatusCode, body)
	}
	return tok.AccessToken, nil
}

// m3OwnerToken returns an access token for who's owner gateway. If the real
// sign-in fails (TestM3_OwnerGatewaySignInAndCall reports that), it writes a
// token row directly, so that the other gates still check the gateway itself.
func (a *webApp) m3OwnerToken(who, pub string) string {
	a.t.Helper()
	token, err := a.m3TryOwnerToken(who, pub)
	if err == nil {
		return token
	}
	a.t.Logf("owner-gateway sign-in failed, so this gate uses a token written to the database: %v", err)
	ctx := context.Background()
	db := a.h.store.DB
	if _, err := db.ExecContext(ctx, `INSERT INTO oauth_clients (client_id, client_name, redirect_uris)
		VALUES ('acceptance-m3', 'Acceptance M3', ARRAY['http://127.0.0.1:9/cb']) ON CONFLICT DO NOTHING`); err != nil {
		a.t.Fatal(err)
	}
	token = "mcpkg_oat_acceptance" + randomHex(a.t)
	refreshToken := token + ".refresh"
	access := sha256.Sum256([]byte(token))
	refresh := sha256.Sum256([]byte(refreshToken))
	if _, err := db.ExecContext(ctx, `INSERT INTO oauth_tokens (client_id, resource, owner_gateway_id, access_hash, refresh_hash, access_expires_at, refresh_expires_at)
		SELECT 'acceptance-m3', 'owner', id, $1, $2, now() + interval '15 minutes', now() + interval '1 day' FROM owner_gateways WHERE public_id = $3`,
		access[:], refresh[:], pub); err != nil {
		a.t.Fatalf("write an owner token: %v", err)
	}
	return token
}

// m3Search runs search_tools through an owner-gateway session and returns
// the tool names it lists.
func m3Search(t *testing.T, s *mcp.ClientSession, query string) []string {
	t.Helper()
	text, failed := callTool(context.Background(), s, "search_tools", map[string]any{"query": query, "limit": 20})
	if failed {
		t.Fatalf("search_tools %q failed: %s", query, text)
	}
	var out struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("search_tools %q answered %q: %v", query, text, err)
	}
	names := []string{}
	for _, tool := range out.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// m3Find returns the first name that contains tool, so that the gates also
// accept names that a fix prefixes with the workspace or connection.
func m3Find(names []string, tool string) string {
	for _, n := range names {
		if strings.Contains(n, tool) {
			return n
		}
	}
	return ""
}

// m3Call calls a listed tool through call_tool with {"text": text}.
func m3Call(s *mcp.ClientSession, name, text string) (string, bool) {
	return callTool(context.Background(), s, "call_tool", map[string]any{"name": name, "arguments": map[string]any{"text": text}})
}

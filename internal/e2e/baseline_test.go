package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lib/pq"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/config"
	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
	"github.com/mcpkg/mcpkg/internal/store"
	"github.com/mcpkg/mcpkg/internal/web"
)

// Baseline contracts from section 14 of the rev 1.5 implementation handoff
// that the code already meets. They run with the other e2e tests, so the
// milestone work can't quietly break them. docs/ACCEPTANCE.md lists them.

// TestSecretCanaryNeverLeaves: a provider secret is used for calls but is
// never stored, logged or returned in readable form, also when the provider
// refuses it (handoff section 14: Credential custody).
func TestSecretCanaryNeverLeaves(t *testing.T) {
	canary := "canary-" + randomHex(t)
	wrong := "canary-wrong-" + randomHex(t)
	good := newSecretUpstream(t, canary)
	refusing := newSecretUpstream(t, canary)
	w := newWorld(t, good, refusing)
	okConn := w.connection("good", "workspace", w.aliceID, good.srv.URL)
	badConn := w.connection("refusing", "workspace", w.aliceID, refusing.srv.URL)
	w.setCredential(w.alice, okConn, canary)
	w.setCredential(w.alice, badConn, wrong)
	okGW := w.gateway(w.alice, "Good", "shared", okConn)
	badGW := w.gateway(w.alice, "Refusing", "shared", badConn)
	for _, gw := range []int64{okGW, badGW} {
		w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, w.bobID, gw))
	}
	for _, conn := range []int64{okConn, badConn} {
		w.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, w.bobID, conn))
	}

	var replies []string
	token, endpoint := w.token(w.bob, okGW)
	s := w.session(endpoint, token)
	text, failed := callTool(w.ctx, s, fmt.Sprintf("c%d__echo", okConn), map[string]any{"text": "hi"})
	if failed || text != "echo: hi" {
		t.Fatalf("call with the right secret: %q (failed: %v)", text, failed)
	}
	replies = append(replies, text)
	if list, err := s.ListTools(w.ctx, nil); err == nil {
		b, _ := json.Marshal(list)
		replies = append(replies, string(b))
	}

	// The refusing provider answers 401 to the wrong secret.
	token, endpoint = w.token(w.bob, badGW)
	code := postToolsList(t, endpoint, token)
	replies = append(replies, fmt.Sprint(code))
	if code == http.StatusOK {
		s := w.session(endpoint, token)
		text, _ := callTool(w.ctx, s, fmt.Sprintf("c%d__echo", badConn), map[string]any{"text": "hi"})
		replies = append(replies, text)
	}

	for _, path := range []string{
		w.base,
		w.base + "/access",
		w.base + "/usage?days=1",
		fmt.Sprintf("%s/connections/%d/tools", w.base, okConn),
	} {
		b, _ := json.Marshal(w.h.call(w.alice, http.MethodGet, path, "").body)
		replies = append(replies, string(b))
	}

	for _, secret := range []string{canary, wrong} {
		for _, r := range replies {
			if strings.Contains(r, secret) {
				t.Errorf("a reply contains a provider secret: %s", r)
			}
		}
		if strings.Contains(w.logs.String(), secret) {
			t.Error("the console or gateway logs contain a provider secret")
		}
		if found := tablesContaining(t, w.h.store.DB, secret); len(found) > 0 {
			t.Errorf("a provider secret is readable in: %v", found)
		}
	}
	if n := good.calls.Load(); n != 1 {
		t.Errorf("the provider ran %d calls, want 1", n)
	}
	if n := refusing.calls.Load(); n != 0 {
		t.Errorf("the refusing provider ran %d calls, want 0", n)
	}
}

// TestPersonalConnectionStaysWithItsOwner: alice's personal connection works
// only for alice and only through her personal gateway, even after it is put
// into other gateways and granted to bob directly in the database (handoff
// section 14: same-workspace cross-member isolation).
func TestPersonalConnectionStaysWithItsOwner(t *testing.T) {
	up := newSecretUpstream(t, "provider-secret")
	w := newWorld(t, up)
	db := w.h.store.DB
	mine := w.connection("mine", "personal", w.aliceID, up.srv.URL)
	team := w.connection("team", "workspace", w.aliceID, up.srv.URL)
	w.setCredential(w.alice, mine, "provider-secret")
	w.setCredential(w.alice, team, "provider-secret")
	alicesGW := w.gateway(w.alice, "Mine", "personal", mine)
	shared := w.gateway(w.alice, "Shared", "shared", team)
	bobsGW := w.gateway(w.bob, "Bobs", "personal")
	w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, w.bobID, shared))
	w.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, w.bobID, team))
	tool := fmt.Sprintf("c%d__echo", mine)

	token, endpoint := w.token(w.alice, alicesGW)
	if text, failed := callTool(w.ctx, w.session(endpoint, token), tool, map[string]any{"text": "a"}); failed {
		t.Fatalf("alice through her personal gateway: %s", text)
	}
	// Control: bob can use a workspace connection in the shared gateway.
	token, endpoint = w.token(w.bob, shared)
	if text, failed := callTool(w.ctx, w.session(endpoint, token), fmt.Sprintf("c%d__echo", team), map[string]any{"text": "b"}); failed {
		t.Fatalf("control: bob through the shared gateway: %s", text)
	}

	// Bypass the console: put the personal connection into the other gateways
	// and grant it to bob.
	for _, gw := range []int64{shared, bobsGW} {
		if _, err := db.ExecContext(w.ctx, `INSERT INTO gateway_connections (workspace_id, gateway_id, connection_id) VALUES ($1, $2, $3)`, w.wsID, gw, mine); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(w.ctx, `INSERT INTO access_grants (workspace_id, effect, principal_id, connection_id, created_by)
		VALUES ($1, 'allow', $2, $3, $4)`, w.wsID, w.bobID, mine, w.aliceID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(w.ctx, `UPDATE workspaces SET policy_epoch = policy_epoch + 1 WHERE id = $1`, w.wsID); err != nil {
		t.Fatal(err)
	}

	denied := func(who string, gw int64) {
		t.Helper()
		token, endpoint := w.token(who, gw)
		before := up.calls.Load()
		if text, failed := callTool(w.ctx, w.session(endpoint, token), tool, map[string]any{"text": "x"}); !failed {
			t.Errorf("the personal connection worked through gateway %d: %s", gw, text)
		}
		if up.calls.Load() != before {
			t.Errorf("the provider was called through gateway %d", gw)
		}
	}
	denied(w.bob, shared)
	denied(w.bob, bobsGW)
	denied(w.alice, shared)
}

// TestRemovedMemberLosesGatewayAccess: removing bob from the workspace stops
// his open session and his token at once (handoff section 14: Authorization,
// revoke while cached).
func TestRemovedMemberLosesGatewayAccess(t *testing.T) {
	up := newSecretUpstream(t, "team-secret")
	w := newWorld(t, up)
	conn := w.connection("team", "workspace", w.aliceID, up.srv.URL)
	w.setCredential(w.alice, conn, "team-secret")
	gw := w.gateway(w.alice, "Team", "shared", conn)
	w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, w.bobID, gw))
	w.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, w.bobID, conn))
	token, endpoint := w.token(w.bob, gw)
	s := w.session(endpoint, token)
	tool := fmt.Sprintf("c%d__echo", conn)
	if text, failed := callTool(w.ctx, s, tool, map[string]any{"text": "before"}); failed {
		t.Fatalf("call before removal: %s", text)
	}

	w.h.expect("alice removes bob", w.h.call(w.alice, http.MethodDelete, fmt.Sprintf("%s/members/%d", w.base, w.bobID), ""), http.StatusNoContent)
	before := up.calls.Load()
	if text, failed := callTool(w.ctx, s, tool, map[string]any{"text": "after"}); !failed {
		t.Errorf("bob's open session still works after removal: %s", text)
	}
	if code := postToolsList(t, endpoint, token); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Errorf("bob's token after removal: HTTP %d, want 401 or 403", code)
	}
	if up.calls.Load() != before {
		t.Error("the provider was called for bob after his removal")
	}
}

// TestEveryPageSendsSecurityHeaders: the site middleware puts the security
// headers on every response: pages, sign-in, console, OAuth, MCP and JSON
// (handoff S3; already in place, so this guards new routes).
func TestEveryPageSendsSecurityHeaders(t *testing.T) {
	a := newWebApp(t)
	for _, path := range []string{
		"/",
		"/search?q=github",
		"/privacy",
		"/agents",
		"/signin",
		"/submit",
		"/console",
		"/invite",
		"/api/search?q=x",
		"/api/stats",
		"/llms.txt",
		"/oauth/authorize",
		"/mcp/gw_unknown",
		"/no-such-page",
	} {
		resp, _ := a.do(http.MethodGet, path, "", "", "")
		h := resp.Header
		framed := !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") || h.Get("X-Frame-Options") != "DENY"
		if framed || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") == "" {
			t.Errorf("%s (HTTP %d) lacks a security header: %v", path, resp.StatusCode, h)
		}
	}
}

// world is one workspace with alice (owner) and bob (member), a custody key,
// the console API, and the gateway served over HTTP. Console and gateway logs
// go to logs.
type world struct {
	t       *testing.T
	h       *consoleHarness
	ctx     context.Context
	gwURL   string
	base    string
	wsID    int64
	alice   string
	bob     string
	aliceID int64
	bobID   int64
	logs    *syncBuffer
}

// newWorld trusts the given upstreams' test certificates.
func newWorld(t *testing.T, upstreams ...*secretUpstream) *world {
	t.Helper()
	h := newConsoleHarness(t)
	db := h.store.DB
	ctx := context.Background()
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	key, err := custody.NewServerKey(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.api.Custody = key
	h.api.Log = logger
	pool := x509.NewCertPool()
	for _, u := range upstreams {
		pool.AddCert(u.srv.Certificate())
	}
	gw := gateway.New(db, key, egress.Client(egress.Options{AllowLoopback: true, RootCAs: pool}), logger)
	mux := http.NewServeMux()
	mux.Handle("/mcp/{gateway}", gw.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	w := &world{t: t, h: h, ctx: ctx, gwURL: srv.URL, alice: h.signIn("alice"), bob: h.signIn("bob"), logs: logs}
	ws := h.call(w.alice, http.MethodPost, "/api/v1/workspaces", `{"name":"Acme"}`)
	if ws.code != http.StatusCreated {
		t.Fatalf("create workspace: %d %v", ws.code, ws.body)
	}
	w.base = "/api/v1/workspaces/" + ws.body["id"].(string)
	link, _ := h.call(w.alice, http.MethodPost, w.base+"/invites", `{}`).body["url"].(string)
	h.expect("bob joins", h.call(w.bob, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+link[strings.Index(link, "#")+1:]+`"}`), http.StatusOK)
	if err := db.QueryRowContext(ctx, `SELECT w.id,
		(SELECT p.id FROM principals p JOIN accounts a ON a.id = p.account_id WHERE p.workspace_id = w.id AND a.subject = 'alice'),
		(SELECT p.id FROM principals p JOIN accounts a ON a.id = p.account_id WHERE p.workspace_id = w.id AND a.subject = 'bob')
		FROM workspaces w WHERE w.public_id = $1`, ws.body["id"]).Scan(&w.wsID, &w.aliceID, &w.bobID); err != nil {
		t.Fatal(err)
	}
	return w
}

// connection inserts a connection directly, because the API refuses loopback
// endpoints, and returns its id.
func (w *world) connection(name, scope string, owner int64, endpoint string) int64 {
	w.t.Helper()
	var id int64
	if err := w.h.store.DB.QueryRowContext(w.ctx, `INSERT INTO connections (workspace_id, owner_id, scope, name, endpoint_url, custody_mode)
		VALUES ($1, $2, $3, $4, $5, 'managed') RETURNING id`, w.wsID, owner, scope, name, endpoint).Scan(&id); err != nil {
		w.t.Fatal(err)
	}
	return id
}

func (w *world) setCredential(who string, conn int64, secret string) {
	w.t.Helper()
	path := fmt.Sprintf("%s/connections/%d/credential", w.base, conn)
	w.h.expect("set credential", w.h.call(who, http.MethodPut, path, `{"kind":"bearer","value":"`+secret+`"}`), http.StatusNoContent)
}

// gateway creates a gateway as who, selects the connections into it and
// returns its id.
func (w *world) gateway(who, name, kind string, conns ...int64) int64 {
	w.t.Helper()
	id := w.h.id("gateway "+name, w.h.call(who, http.MethodPost, w.base+"/gateways", fmt.Sprintf(`{"name":%q,"kind":%q}`, name, kind)))
	for _, c := range conns {
		w.h.expect("select connection", w.h.call(who, http.MethodPut, fmt.Sprintf("%s/gateways/%d/connections/%d", w.base, id, c), ""), http.StatusNoContent)
	}
	return id
}

// grant adds an access grant through the console API, as alice.
func (w *world) grant(body string) {
	w.t.Helper()
	w.h.id("grant", w.h.call(w.alice, http.MethodPost, w.base+"/grants", body))
}

// token issues a gateway token to who and returns it with the gateway's
// endpoint on the test server.
func (w *world) token(who string, gw int64) (string, string) {
	w.t.Helper()
	r := w.h.call(who, http.MethodPost, fmt.Sprintf("%s/gateways/%d/tokens", w.base, gw), `{"name":"test"}`)
	token, _ := r.body["token"].(string)
	u, _ := r.body["url"].(string)
	if r.code != http.StatusCreated || token == "" || !strings.Contains(u, "/mcp/") {
		w.t.Fatalf("token for gateway %d: %d %v", gw, r.code, r.body)
	}
	return token, w.gwURL + u[strings.Index(u, "/mcp/"):]
}

func (w *world) session(endpoint, token string) *mcp.ClientSession {
	w.t.Helper()
	return mcpSession(w.t, endpoint, token)
}

// mcpSession opens an MCP session at endpoint with a bearer token.
func mcpSession(t *testing.T, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	s, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: endpoint,
		HTTPClient: &http.Client{Transport: gwBearer{token, http.DefaultTransport}}}, nil)
	if err != nil {
		t.Fatalf("connect to %s: %v", endpoint, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// callTool calls a tool and returns its text, and whether it failed, as a
// protocol error or as an error result.
func callTool(ctx context.Context, s *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err.Error(), true
	}
	var text strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text.WriteString(tc.Text)
		}
	}
	return text.String(), res.IsError
}

// postToolsList sends one tools/list request, with a bearer token unless it
// is empty, and returns the HTTP status.
func postToolsList(t *testing.T, endpoint, token string) int {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// tablesContaining lists the tables with a row whose text form contains s,
// plus the credential table if its sealed bytes contain s.
func tablesContaining(t *testing.T, db *sql.DB, s string) []string {
	t.Helper()
	ctx := context.Background()
	rows, err := db.QueryContext(ctx, `SELECT tablename FROM pg_tables WHERE schemaname = 'public' ORDER BY tablename`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	var found []string
	for _, table := range tables {
		var n int
		q := fmt.Sprintf(`SELECT count(*) FROM %s x WHERE strpos(x::text, $1) > 0`, pq.QuoteIdentifier(table))
		if err := db.QueryRowContext(ctx, q, s).Scan(&n); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if n > 0 {
			found = append(found, table)
		}
	}
	var sealed int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM connection_credentials WHERE position(convert_to($1, 'UTF8') IN ciphertext) > 0`, s).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if sealed > 0 {
		found = append(found, "connection_credentials.ciphertext")
	}
	return found
}

// secretUpstream is a remote MCP server with one tool, echo, that answers
// only requests carrying "Authorization: Bearer <secret>".
type secretUpstream struct {
	srv   *httptest.Server
	calls atomic.Int32
}

func newSecretUpstream(t *testing.T, secret string) *secretUpstream {
	t.Helper()
	u := &secretUpstream{}
	up := mcp.NewServer(&mcp.Implementation{Name: "secret-upstream", Version: "1"}, nil)
	schema := json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)
	up.AddTool(&mcp.Tool{Name: "echo", Description: "echo text", InputSchema: schema},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			u.calls.Add(1)
			var in struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(req.Params.Arguments, &in)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo: " + in.Text}}}, nil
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

// webApp is the whole web process (site, console API, OAuth server and
// gateway) wired by web.New, as cmd/mcpkg runs it, behind one test server.
type webApp struct {
	t    *testing.T
	h    *consoleHarness
	site string
}

func newWebApp(t *testing.T) *webApp {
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
	handler = s.Handler()
	return &webApp{t: t, h: h, site: srv.URL}
}

// noRedirects hands redirects back to the caller instead of following them.
var noRedirects = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// do sends one request as who (a session cookie value; "" for nobody) and
// returns the response with its body read.
func (a *webApp) do(method, path, who, contentType, body string) (*http.Response, []byte) {
	a.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r, err := http.NewRequest(method, a.site+path, rd)
	if err != nil {
		a.t.Fatal(err)
	}
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	r.Header.Set("Origin", a.site)
	if who != "" {
		r.AddCookie(&http.Cookie{Name: authn.SessionCookie, Value: who})
	}
	resp, err := noRedirects.Do(r)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

// syncBuffer collects log output from several goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func randomHex(t *testing.T) string {
	t.Helper()
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

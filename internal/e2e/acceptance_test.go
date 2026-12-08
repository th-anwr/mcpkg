//go:build acceptance

package e2e

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/lib/pq"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/console"
	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
)

// Milestone acceptance gates (M1 to M4) from the rev 1.5 implementation
// handoff. Each test is named after its milestone, and while the feature is
// missing its failure message starts with NOT BUILT. The acceptance build tag
// keeps them out of the normal test run and the deploy gate:
//
//	TEST_DATABASE_URL=... go test -tags acceptance ./internal/e2e -run '^TestM[0-9]_' -v
//
// Table, route and error names come from the handoff. If an ADR picks another
// name, change the test in the same pull request. docs/ACCEPTANCE.md lists
// every gate.

// runtimeRole is the database role that the web, scheduler and worker
// processes log in as after M1 (handoff 5.1). Migrations create it, and deploy
// sets its password. Change the name here if the M1 ADR picks another.
const runtimeRole = "mcpkg_app"

// TestM1_RuntimeRoleIsRestricted: the app's database login is not a
// superuser, owner or BYPASSRLS role, and with no workspace scope it sees no
// tenant rows, even after RESET ROLE (handoff 5.1, S1).
func TestM1_RuntimeRoleIsRestricted(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	var super, bypass, createRole, createDB bool
	err := conn.QueryRowContext(ctx, `SELECT rolsuper, rolbypassrls, rolcreaterole, rolcreatedb FROM pg_roles WHERE rolname = $1`, runtimeRole).
		Scan(&super, &bypass, &createRole, &createDB)
	if errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("NOT BUILT (M1, handoff 5.1): migrations create no %s role, so the app still logs in as the database owner, a superuser", runtimeRole)
	}
	if err != nil {
		t.Fatal(err)
	}
	if super || bypass || createRole || createDB {
		t.Errorf("%s: superuser=%v bypassrls=%v createrole=%v createdb=%v, want all false", runtimeRole, super, bypass, createRole, createDB)
	}
	var owned int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM pg_class c JOIN pg_roles r ON r.oid = c.relowner
		WHERE r.rolname = $1 AND c.relnamespace = 'public'::regnamespace`, runtimeRole).Scan(&owned); err != nil {
		t.Fatal(err)
	}
	if owned > 0 {
		t.Errorf("%s owns %d tables or sequences; an owner bypasses row-level security", runtimeRole, owned)
	}
	var canCreate, tenant bool
	if err := conn.QueryRowContext(ctx, `SELECT has_schema_privilege($1, 'public', 'CREATE'), pg_has_role($1, 'mcpkg_tenant', 'MEMBER')`, runtimeRole).
		Scan(&canCreate, &tenant); err != nil {
		t.Fatal(err)
	}
	if canCreate {
		t.Errorf("%s can create objects in schema public", runtimeRole)
	}
	if !tenant {
		t.Errorf("%s can't switch to mcpkg_tenant, which workspace queries use", runtimeRole)
	}

	// Tenant rows that the runtime role must not see without a workspace scope.
	one := func(q string, args ...any) int64 {
		t.Helper()
		var v int64
		if err := conn.QueryRowContext(ctx, q, args...).Scan(&v); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return v
	}
	acct := one(`INSERT INTO accounts (idp, subject, display_name) VALUES ('test', 'm1', 'm1') RETURNING id`)
	ws := one(`INSERT INTO workspaces (public_id, name, created_by, trial_ends_at) VALUES ('ws-m1', 'M1', $1, now() + interval '30 days') RETURNING id`, acct)
	owner := one(`INSERT INTO principals (workspace_id, kind, account_id, role) VALUES ($1, 'member', $2, 'owner') RETURNING id`, ws, acct)
	c := one(`INSERT INTO connections (workspace_id, owner_id, scope, name, endpoint_url, custody_mode)
		VALUES ($1, $2, 'workspace', 'github', 'https://api.example.com/mcp', 'managed') RETURNING id`, ws, owner)
	one(`INSERT INTO connection_credentials (connection_id, workspace_id, kind, key_id, nonce, ciphertext, updated_by)
		VALUES ($1, $2, 'bearer', 'k1', '\x00', '\x00', $3) RETURNING connection_id`, c, ws, owner)

	// Log in as the runtime role, the way the app will.
	if _, err := conn.ExecContext(ctx, `ALTER ROLE `+runtimeRole+` LOGIN PASSWORD 'acceptance'`); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	ownerLogin := u.User.Username()
	u.User = url.UserPassword(runtimeRole, "acceptance")
	rt, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	rt.SetMaxOpenConns(1)
	for _, q := range []string{
		`SELECT count(*) FROM connection_credentials`,
		`SELECT count(*) FROM connections`,
		`SELECT count(*) FROM principals`,
	} {
		for _, setup := range []string{"RESET ROLE", "SET ROLE mcpkg_tenant"} {
			if _, err := rt.ExecContext(ctx, setup); err != nil {
				t.Errorf("as %s, %s: %v", runtimeRole, setup, err)
				continue
			}
			var n int
			if err := rt.QueryRowContext(ctx, q).Scan(&n); err == nil && n > 0 {
				t.Errorf("as %s after %s, with no workspace scope, %s = %d; want 0 or permission denied", runtimeRole, setup, q, n)
			}
		}
	}
	if _, err := rt.ExecContext(ctx, `RESET ROLE`); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.ExecContext(ctx, `ALTER TABLE connections ADD COLUMN m1_probe int`); err == nil {
		t.Errorf("%s can change the schema", runtimeRole)
	}
	if _, err := rt.ExecContext(ctx, `SET ROLE `+pq.QuoteIdentifier(ownerLogin)); err == nil {
		t.Errorf("%s can switch to the owner role %s", runtimeRole, ownerLogin)
	}
}

// TestM1_AccessTokensLastFifteenMinutes: new MCP access tokens last at most
// 15 minutes; refresh keeps clients connected (handoff 5.2, S5).
func TestM1_AccessTokensLastFifteenMinutes(t *testing.T) {
	a := newWebApp(t)
	alice := a.h.signIn("alice")
	resp, body := a.do(http.MethodPost, "/api/v1/workspaces", alice, "application/json", `{"name":"Acme"}`)
	var ws struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &ws); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create workspace: HTTP %d %s", resp.StatusCode, body)
	}
	resp, body = a.do(http.MethodPost, "/api/v1/workspaces/"+ws.ID+"/gateways", alice, "application/json", `{"name":"Engineering","kind":"shared"}`)
	var gw struct {
		PublicID string `json:"public_id"`
	}
	if err := json.Unmarshal(body, &gw); err != nil || resp.StatusCode != http.StatusCreated || gw.PublicID == "" {
		t.Fatalf("create gateway: HTTP %d %s", resp.StatusCode, body)
	}
	tok := a.oauthToken(alice, a.site+"/mcp/"+gw.PublicID)
	if exp, _ := tok["expires_in"].(float64); exp <= 0 || exp > 900 {
		t.Errorf("NOT BUILT (M1, S5): MCP access tokens last %v seconds; want at most 900 (15 minutes)", tok["expires_in"])
	}
}

// TestM1_RateLimitsOnPublicEndpoints: one address can't hammer search or
// sign-in; the site answers 429 (handoff S4). The counts are generous upper
// bounds, not the limits themselves.
func TestM1_RateLimitsOnPublicEndpoints(t *testing.T) {
	a := newWebApp(t)
	for _, c := range []struct {
		path  string
		tries int
	}{
		{"/api/search?q=github", 300},
		{"/auth/github/start", 120},
	} {
		limited := false
		for i := 0; i < c.tries && !limited; i++ {
			resp, _ := a.do(http.MethodGet, c.path, "", "", "")
			limited = resp.StatusCode == http.StatusTooManyRequests
		}
		if !limited {
			t.Errorf("NOT BUILT (M1, S4): %d requests from one address to %s were never refused with 429", c.tries, c.path)
		}
	}
}

// TestM1_CaddyKeepsOAuthCodesOutOfLogs: OAuth codes and states never reach
// Caddy's access log (handoff 3, credential ingress). That log records each
// request URI, so callback query strings, and the response headers, so the
// Location header that carries mcpkg's own authorization codes. This checks
// the config only; on staging, also check that the log has no "code=".
func TestM1_CaddyKeepsOAuthCodesOutOfLogs(t *testing.T) {
	b, err := os.ReadFile("../../deploy/Caddyfile")
	if err != nil {
		t.Fatal(err)
	}
	caddy := string(b)
	skips := func(path string) bool { return strings.Contains(caddy, "log_skip") && strings.Contains(caddy, path) }
	// The default console encoder logs the full request URI (query included)
	// and the response headers without naming either, so an unmodified
	// `format console` must fail. The config needs an explicit field
	// allowlist (or log_skip for the sensitive paths).
	if !strings.Contains(caddy, "format filter") && !(skips("/auth/") && skips(console.UpstreamCallbackPath) && skips("/oauth/authorize")) {
		t.Errorf("NOT BUILT (M1, handoff 3): Caddy uses the default encoder, which logs full request URIs and response headers; use an explicit filtered format or log_skip the OAuth paths")
	}
	if strings.Contains(caddy, "request>uri") && !(skips("/auth/") && skips(console.UpstreamCallbackPath)) {
		t.Errorf("NOT BUILT (M1, handoff 3): Caddy logs full request URIs, so codes and states from /auth/{provider}/callback and %s reach the access log", console.UpstreamCallbackPath)
	}
	if strings.Contains(caddy, "resp_headers>Location") && !skips("/oauth/authorize") {
		t.Error("NOT BUILT (M1, handoff 3): Caddy logs response headers, so the authorization code in the Location header of /oauth/authorize reaches the access log")
	}
}

// TestM2_CatalogueConnector: /mcp/catalogue is a read-only MCP endpoint that
// any signed-in person can authorize without a workspace, with the catalogue
// tools (handoff 7, F3).
func TestM2_CatalogueConnector(t *testing.T) {
	a := newWebApp(t)
	resource := a.site + "/mcp/catalogue"
	meta := a.site + "/.well-known/oauth-protected-resource/mcp/catalogue"
	resp, body := a.do(http.MethodPost, "/mcp/catalogue", "", "application/json", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), `resource_metadata="`+meta+`"`) {
		t.Fatalf("NOT BUILT (M2, F3): /mcp/catalogue should answer 401 with resource_metadata=%q; got HTTP %d %q %s", meta, resp.StatusCode, resp.Header.Get("WWW-Authenticate"), body)
	}
	resp, body = a.do(http.MethodGet, "/.well-known/oauth-protected-resource/mcp/catalogue", "", "", "")
	var prm struct {
		Resource string `json:"resource"`
	}
	if err := json.Unmarshal(body, &prm); err != nil || resp.StatusCode != http.StatusOK || prm.Resource != resource {
		t.Fatalf("NOT BUILT (M2, F3): catalogue resource metadata: HTTP %d %s", resp.StatusCode, body)
	}

	// carol has no workspace.
	carol := a.h.signIn("carol")
	access, _ := a.oauthToken(carol, resource)["access_token"].(string)
	s := mcpSession(t, resource, access)
	ctx := context.Background()
	list, err := s.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, tool := range list.Tools {
		have[tool.Name] = true
	}
	for _, want := range []string{"catalogue_search", "catalogue_server", "catalogue_install"} {
		if !have[want] {
			t.Errorf("catalogue tool %s is missing; have %v", want, have)
		}
	}
	if text, failed := callTool(ctx, s, "catalogue_search", map[string]any{"query": "github"}); failed {
		t.Errorf("catalogue_search failed: %s", text)
	}
}

// TestM3_OwnerGatewaySchema: one canonical gateway per owner account, with
// workspace attachments, in new tables; the legacy gateways table keeps its
// meaning (handoff 5.3).
func TestM3_OwnerGatewaySchema(t *testing.T) {
	conn := testDB(t)
	if !tableExists(t, conn, "owner_gateways") {
		t.Fatal("NOT BUILT (M3, handoff 5.3): there is no owner_gateways table")
	}
	for _, c := range []struct {
		table   string
		columns string
	}{
		{"owner_gateways", "owner_account_id"},
		{"gateway_workspaces", "owner_gateway_id,workspace_id"},
	} {
		if !hasUniqueOn(t, conn, c.table, c.columns) {
			t.Errorf("NOT BUILT (M3, handoff 5.3): no unique constraint on %s (%s)", c.table, c.columns)
		}
	}
	if !tableExists(t, conn, "owner_gateway_connections") {
		t.Error("NOT BUILT (M3, handoff 5.3): there is no owner_gateway_connections table")
	}
	if hasUniqueOn(t, conn, "gateways", "owner_id") {
		t.Error("the legacy gateways table must not get a unique owner constraint (handoff 5.3)")
	}
}

// TestM3_OwnerGatewayEndpoint: provisioning is idempotent under a race, the
// owner endpoint is its own OAuth resource, and a legacy gateway token is
// refused there (handoff 5.3 and 7).
func TestM3_OwnerGatewayEndpoint(t *testing.T) {
	a := newWebApp(t)
	alice := a.h.signIn("alice")
	var wg sync.WaitGroup
	codes, ids := make([]int, 2), make([]string, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], ids[i] = a.provisionOwnerGateway(alice)
		}()
	}
	wg.Wait()
	for _, code := range codes {
		if code != http.StatusOK && code != http.StatusCreated {
			t.Fatalf("NOT BUILT (M3, handoff 7): POST /api/v1/me/owner-gateway answered HTTP %d", code)
		}
	}
	if ids[0] == "" || ids[0] != ids[1] {
		t.Fatalf("two provisioning requests gave gateways %q and %q; want one", ids[0], ids[1])
	}

	path := "/mcp/owner/" + ids[0]
	meta := a.site + "/.well-known/oauth-protected-resource" + path
	resp, _ := a.do(http.MethodPost, path, "", "application/json", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), `resource_metadata="`+meta+`"`) {
		t.Errorf("owner gateway with no token: HTTP %d %q; want 401 pointing at %s", resp.StatusCode, resp.Header.Get("WWW-Authenticate"), meta)
	}

	// A token for one of alice's legacy workspace gateways.
	resp, body := a.do(http.MethodPost, "/api/v1/workspaces", alice, "application/json", `{"name":"Acme"}`)
	var ws struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &ws); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create workspace: HTTP %d %s", resp.StatusCode, body)
	}
	base := "/api/v1/workspaces/" + ws.ID
	resp, body = a.do(http.MethodPost, base+"/gateways", alice, "application/json", `{"name":"Mine","kind":"personal"}`)
	var gw struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(body, &gw); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create gateway: HTTP %d %s", resp.StatusCode, body)
	}
	resp, body = a.do(http.MethodPost, fmt.Sprintf("%s/gateways/%d/tokens", base, gw.ID), alice, "application/json", `{"name":"legacy"}`)
	var tok struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || resp.StatusCode != http.StatusCreated || tok.Token == "" {
		t.Fatalf("legacy token: HTTP %d %s", resp.StatusCode, body)
	}
	if code := postToolsList(t, a.site+path, tok.Token); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Errorf("a legacy gateway token was accepted at the owner gateway: HTTP %d", code)
	}
}

// TestM4_CredentialModeSchema: account selection (shared or per_member) is a
// checked column with a shared default, and member credentials live in their
// own tenant table keyed by connection and member (handoff 5.2).
func TestM4_CredentialModeSchema(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	var def sql.NullString
	err := conn.QueryRowContext(ctx, `SELECT column_default FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'connections' AND column_name = 'credential_mode'`).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) {
		t.Fatal("NOT BUILT (M4, handoff 5.2): connections.credential_mode is missing")
	}
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(def.String, "'shared'") {
		t.Errorf("connections.credential_mode defaults to %q; want 'shared', so existing rows keep their shared credential", def.String)
	}
	var check string
	if err := conn.QueryRowContext(ctx, `SELECT coalesce(string_agg(pg_get_constraintdef(oid), ' '), '') FROM pg_constraint
		WHERE conrelid = 'public.connections'::regclass AND contype = 'c' AND pg_get_constraintdef(oid) LIKE '%credential_mode%'`).Scan(&check); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(check, "'shared'") || !strings.Contains(check, "'per_member'") {
		t.Errorf("connections.credential_mode check is %q; want shared and per_member only", check)
	}

	if !tableExists(t, conn, "member_credentials") {
		t.Fatal("NOT BUILT (M4, handoff 5.2): there is no member_credentials table")
	}
	if !hasUniqueOn(t, conn, "member_credentials", "connection_id,principal_id") {
		t.Error("member_credentials needs a key on (connection_id, principal_id)")
	}
	var rls bool
	var policies, fks int
	if err := conn.QueryRowContext(ctx, `SELECT c.relrowsecurity,
		(SELECT count(*) FROM pg_policies p WHERE p.schemaname = 'public' AND p.tablename = 'member_credentials'),
		(SELECT count(*) FROM pg_constraint f WHERE f.conrelid = c.oid AND f.contype = 'f' AND cardinality(f.conkey) = 2
			AND f.confrelid IN ('public.connections'::regclass, 'public.principals'::regclass))
		FROM pg_class c WHERE c.oid = 'public.member_credentials'::regclass`).Scan(&rls, &policies, &fks); err != nil {
		t.Fatal(err)
	}
	if !rls || policies == 0 {
		t.Errorf("member_credentials: row-level security %v with %d policies; want it on, with a tenant policy", rls, policies)
	}
	if fks < 2 {
		t.Errorf("member_credentials has %d composite foreign keys to connections and principals; want (workspace_id, connection_id) and (workspace_id, principal_id)", fks)
	}
}

// TestM4_MissingMemberCredentialNeverFallsBack: in per_member mode a member
// without their own credential is told to connect it, and the provider never
// sees the shared credential on their behalf (handoff 2 and 5.2).
func TestM4_MissingMemberCredentialNeverFallsBack(t *testing.T) {
	up := newSecretUpstream(t, "shared-secret")
	w := newWorld(t, up)
	conn := w.connection("team", "workspace", w.aliceID, up.srv.URL)
	w.setCredential(w.alice, conn, "shared-secret")
	gw := w.gateway(w.alice, "Team", "shared", conn)
	w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, w.bobID, gw))
	w.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, w.bobID, conn))
	if _, err := w.h.store.DB.ExecContext(w.ctx, `UPDATE connections SET credential_mode = 'per_member', version = version + 1 WHERE id = $1`, conn); err != nil {
		t.Fatalf("NOT BUILT (M4, handoff 5.2): can't set credential_mode: %v", err)
	}
	token, endpoint := w.token(w.bob, gw)
	s := w.session(endpoint, token)
	before := up.calls.Load()
	text, failed := callTool(w.ctx, s, fmt.Sprintf("c%d__echo", conn), map[string]any{"text": "x"})
	if !failed {
		t.Errorf("bob's call ran with the shared credential: %s", text)
	}
	if !strings.Contains(text, "member_connect_required") {
		t.Errorf("bob should be told to connect his own account (member_connect_required); got %q", text)
	}
	if up.calls.Load() != before {
		t.Error("the provider ran a call for bob with alice's shared credential")
	}
}

// TestM1_AppRunsAsRuntimeRole: the whole app — authn, console and gateway —
// running on a connection pool that logs in as mcpkg_app, works end to end.
// This proves the restricted role supports pooled, scoped context (handoff
// 5.1, ADR-0009), not just that the role's attributes look right.
func TestM1_AppRunsAsRuntimeRole(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, `ALTER ROLE `+runtimeRole+` LOGIN PASSWORD 'acceptance'`); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(runtimeRole, "acceptance")
	rt, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	rt.SetMaxOpenConns(4)

	// authn + console on the runtime pool.
	store := authn.DBStore{DB: rt}
	auth := authn.New([]*authn.Provider{authn.GitHub("id", "secret")}, store, "https://mcpkg.test", "key", nil)
	api := console.New(rt, auth, "https://mcpkg.test", quietLog())
	h := &consoleHarness{t: t, api: api, store: store}
	alice := h.signIn("alice-runtime")

	ws := h.call(alice, http.MethodPost, "/api/v1/workspaces", `{"name":"Acme"}`)
	if ws.code != http.StatusCreated {
		t.Fatalf("create workspace as %s: HTTP %d %v", runtimeRole, ws.code, ws.body)
	}
	base := "/api/v1/workspaces/" + ws.body["id"].(string)
	me := h.call(alice, http.MethodGet, "/api/v1/me", "")
	list, _ := me.body["workspaces"].([]any)
	if me.code != http.StatusOK || len(list) != 1 {
		t.Fatalf("me as %s: HTTP %d %v", runtimeRole, me.code, me.body)
	}

	// Connection: inserted directly, because the console API refuses loopback
	// endpoints; everything else goes through the app under the runtime role.
	var wsID int64
	if err := conn.QueryRowContext(ctx, `SELECT id FROM workspaces WHERE public_id = $1`, ws.body["id"]).Scan(&wsID); err != nil {
		t.Fatal(err)
	}
	up := newSecretUpstream(t, "runtime-secret")
	connID := h.id("connection", h.call(alice, http.MethodPost, base+"/connections", `{"name":"echo","endpoint_url":"https://api.example.com/mcp"}`))
	if _, err := conn.ExecContext(ctx, `UPDATE connections SET endpoint_url = $1 WHERE id = $2`, up.srv.URL, connID); err != nil {
		t.Fatal(err)
	}
	h.expect("credential", h.call(alice, http.MethodPut, fmt.Sprintf("%s/connections/%d/credential", base, connID),
		`{"kind":"bearer","value":"runtime-secret"}`), http.StatusNoContent)
	gw := h.id("gateway", h.call(alice, http.MethodPost, base+"/gateways", `{"name":"Team","kind":"shared"}`))
	h.expect("select connection", h.call(alice, http.MethodPut, fmt.Sprintf("%s/gateways/%d/connections/%d", base, gw, connID), ""), http.StatusNoContent)
	tok := h.call(alice, http.MethodPost, fmt.Sprintf("%s/gateways/%d/tokens", base, gw), `{"name":"t"}`)
	token, _ := tok.body["token"].(string)
	if tok.code != http.StatusCreated || token == "" {
		t.Fatalf("gateway token as %s: HTTP %d %v", runtimeRole, tok.code, tok.body)
	}

	// Gateway on the runtime pool, calling the secret upstream.
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	key, err := custody.NewServerKey(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(up.srv.Certificate())
	g := gateway.New(rt, key, egress.Client(egress.Options{AllowLoopback: true, RootCAs: pool}), quietLog())
	mux := http.NewServeMux()
	mux.Handle("/mcp/{gateway}", g.Handler())
	srv := httptest.NewServer(mux)
	defer srv.Close()
	endpoint := srv.URL + "/mcp/" + strings.TrimPrefix(tok.body["url"].(string), "https://mcpkg.test/mcp/")
	s := mcpSession(t, endpoint, token)
	if text, failed := callTool(ctx, s, fmt.Sprintf("c%d__echo", connID), map[string]any{"text": "hi"}); failed || text != "echo: hi" {
		t.Fatalf("call as %s: %q (failed=%v)", runtimeRole, text, failed)
	}
}

// --- M1 remainder: ADR-0010/0011/0012 gates (failing until built) -----------

func columnExists(t *testing.T, conn *sql.DB, table, column string) bool {
	t.Helper()
	var ok bool
	if err := conn.QueryRowContext(context.Background(), `SELECT EXISTS (
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2)`, table, column).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

// TestM1_KMSEnvelopeAndBroker: the storage contract of ADR-0010. The v2
// crypto behavior, wrap contexts and the no-fallback rule are covered by the
// custody/broker unit tests that ship with the implementation.
func TestM1_KMSEnvelopeAndBroker(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	var def sql.NullString
	err := conn.QueryRowContext(ctx, `SELECT column_default FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'connection_credentials' AND column_name = 'envelope_version'`).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) {
		t.Fatal("NOT BUILT (M1, ADR-0010): connection_credentials has no envelope_version column, so credentials still open only under the single server key")
	}
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(def.String, "'v1'") {
		t.Errorf("envelope_version defaults to %q; want 'v1' so legacy rows keep their exact format", def.String)
	}
	for _, col := range []string{"wrapped_dek", "wrap_key_ref", "wrap_version", "key_version", "credential_revision"} {
		if !columnExists(t, conn, "connection_credentials", col) {
			t.Errorf("NOT BUILT (M1, ADR-0010): connection_credentials.%s is missing", col)
		}
	}
}

// TestM1_DurableAuditAndOutbox: the ADR-0011 storage and append contract.
func TestM1_DurableAuditAndOutbox(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	var roleExists bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'mcpkg_app')`).Scan(&roleExists); err != nil {
		t.Fatal(err)
	}
	if !roleExists {
		t.Fatal("NOT BUILT (M1, ADR-0011): the mcpkg_app role is missing (depends on ADR-0009, merge that PR first)")
	}
	for _, tbl := range []string{"audit_events", "outbox"} {
		if !tableExists(t, conn, tbl) {
			t.Fatalf("NOT BUILT (M1, ADR-0011): there is no %s table", tbl)
		}
	}
	var canUpdate, canDelete bool
	if err := conn.QueryRowContext(ctx, `SELECT has_table_privilege('mcpkg_app', 'audit_events', 'UPDATE'),
		has_table_privilege('mcpkg_app', 'audit_events', 'DELETE')`).Scan(&canUpdate, &canDelete); err != nil {
		t.Fatal(err)
	}
	if canUpdate || canDelete {
		t.Errorf("mcpkg_app can %s audit_events; audit rows must be append-only for the runtime role (ADR-0011)",
			map[bool]string{true: "UPDATE", false: "DELETE"}[canUpdate])
	}
}

// TestM1_AlertsAndTestedRestore: the ADR-0012 operations scripts exist and
// cover the required failure classes. Delivery and restore drills themselves
// are owner-run runbook exercises; CI can only check the scripts.
func TestM1_AlertsAndTestedRestore(t *testing.T) {
	b, err := os.ReadFile("../../scripts/alerts.sh")
	if err != nil {
		t.Fatalf("NOT BUILT (M1, ADR-0012): scripts/alerts.sh is missing")
	}
	for _, want := range []string{"ALERT_URL", "healthz", "disk", "backup"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("scripts/alerts.sh must cover %q (external destination, reachability, disk and backup age)", want)
		}
	}
	if _, err := os.ReadFile("../../scripts/restore-drill.sh"); err != nil {
		t.Errorf("NOT BUILT (M1, ADR-0012): scripts/restore-drill.sh is missing")
	}
	if _, err := os.ReadFile("../../scripts/backup.sh"); err != nil {
		t.Errorf("NOT BUILT (M1, ADR-0012): scripts/backup.sh is missing")
	}
}

// hiddenInput matches the consent page's hidden form fields.
var hiddenInput = regexp.MustCompile(`<input type="hidden" name="([^"]*)" value="([^"]*)">`)

// oauthToken runs the MCP OAuth flow (ADR-0005) through the real consent page
// for who and resource, and returns the token endpoint's JSON answer.
func (a *webApp) oauthToken(who, resource string) map[string]any {
	t := a.t
	t.Helper()
	const redirect = "http://127.0.0.1:9/cb"
	resp, body := a.do(http.MethodPost, "/oauth/register", "", "application/json", `{"client_name":"Acceptance","redirect_uris":["`+redirect+`"]}`)
	var reg struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(body, &reg); err != nil || resp.StatusCode != http.StatusCreated || reg.ClientID == "" {
		t.Fatalf("register a client: HTTP %d %s", resp.StatusCode, body)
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
		t.Fatalf("consent page for %s: HTTP %d %s", resource, resp.StatusCode, body)
	}
	form := url.Values{}
	for _, m := range hiddenInput.FindAllStringSubmatch(string(body), -1) {
		form.Set(html.UnescapeString(m[1]), html.UnescapeString(m[2]))
	}
	form.Set("decision", "approve")
	resp, body = a.do(http.MethodPost, "/oauth/authorize", who, "application/x-www-form-urlencoded", form.Encode())
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusFound || loc.Query().Get("code") == "" {
		t.Fatalf("approve: HTTP %d %q %s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	exchange := url.Values{}
	exchange.Set("grant_type", "authorization_code")
	exchange.Set("code", loc.Query().Get("code"))
	exchange.Set("client_id", reg.ClientID)
	exchange.Set("redirect_uri", redirect)
	exchange.Set("code_verifier", verifier)
	exchange.Set("resource", resource)
	resp, body = a.do(http.MethodPost, "/oauth/token", "", "application/x-www-form-urlencoded", exchange.Encode())
	var tok map[string]any
	if err := json.Unmarshal(body, &tok); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("token: HTTP %d %s", resp.StatusCode, body)
	}
	return tok
}

// provisionOwnerGateway asks for who's owner gateway and returns the HTTP
// status and the gateway's public id. It runs in goroutines, so it reports a
// failed request as status 0 instead of stopping the test.
func (a *webApp) provisionOwnerGateway(who string) (int, string) {
	r, err := http.NewRequest(http.MethodPost, a.site+"/api/v1/me/owner-gateway", strings.NewReader(`{}`))
	if err != nil {
		return 0, ""
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", a.site)
	r.AddCookie(&http.Cookie{Name: authn.SessionCookie, Value: who})
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	var out struct {
		PublicID string `json:"public_id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out.PublicID
}

// hasUniqueOn reports whether table has a unique index (a primary key
// counts) on exactly these columns, given sorted and comma-separated.
func hasUniqueOn(t *testing.T, conn *sql.DB, table, columns string) bool {
	t.Helper()
	var n int
	if err := conn.QueryRowContext(context.Background(), `SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indrelid
		WHERE c.relname = $1 AND c.relnamespace = 'public'::regnamespace AND i.indisunique
		AND (SELECT string_agg(a.attname, ',' ORDER BY a.attname) FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attnum = ANY(i.indkey)) = $2`,
		table, columns).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func tableExists(t *testing.T, conn *sql.DB, table string) bool {
	t.Helper()
	var ok bool
	if err := conn.QueryRowContext(context.Background(), `SELECT to_regclass('public.' || $1) IS NOT NULL`, table).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

//go:build acceptance

package e2e

// Release-blocker gates. Each one fails on main until its issue is fixed:
// fix the code, not the gate. These gates belong to the reviewer, who moves
// each one into the baseline go job once it passes in CI.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/broker"
	"github.com/mcpkg/mcpkg/internal/console"
	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
	"github.com/mcpkg/mcpkg/internal/upstream"
)

// --- B2 (N44): Caddy keeps OAuth codes out of its access log -----------------

// TestM1_CaddyKeepsOAuthCodesOutOfLogs: OAuth codes and states never reach
// Caddy's access log (handoff 3, credential ingress). By default that log
// records each request URI, query included, so the codes and states on
// /auth/{provider}/callback and the upstream callback, and each response's
// headers, so the Location header that carries mcpkg's own authorization
// codes from /oauth/authorize. The config must filter both fields, or skip
// logging those paths. This reads the config; CI also runs caddy validate on
// it (B1). On staging, also check that the log has no "code=".
func TestM1_CaddyKeepsOAuthCodesOutOfLogs(t *testing.T) {
	b, err := os.ReadFile("../../deploy/Caddyfile")
	if err != nil {
		t.Fatal(err)
	}
	lines := caddyLines(string(b))
	if !caddyHas(lines, "log") {
		return
	}
	skips := func(path string) bool {
		return (caddyHas(lines, "log_skip") || caddyHas(lines, "skip_log")) && caddyMentions(lines, path)
	}
	if !caddyFiltersURI(lines) && !(skips("/auth/") && skips(console.UpstreamCallbackPath)) {
		t.Errorf("NOT BUILT (M1, N44): Caddy logs full request URIs, so codes and states from /auth/{provider}/callback and %s reach the access log; filter request>uri (delete it, or delete code and state with a query filter), or log_skip those paths", console.UpstreamCallbackPath)
	}
	if !caddyFiltersLocation(lines) && !skips("/oauth/authorize") {
		t.Error("NOT BUILT (M1, N44): Caddy logs response headers, so the authorization code in the Location header of /oauth/authorize reaches the access log; add resp_headers delete (or resp_headers>Location delete), or log_skip /oauth/authorize")
	}
}

// caddyLines returns the Caddyfile's lines, comments and blank lines left
// out, each split into fields.
func caddyLines(text string) [][]string {
	var out [][]string
	for _, line := range strings.Split(text, "\n") {
		for i := 0; i < len(line); i++ {
			if line[i] == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
				line = line[:i]
				break
			}
		}
		if f := strings.Fields(line); len(f) > 0 {
			out = append(out, f)
		}
	}
	return out
}

// caddyHas: some line starts with the directive.
func caddyHas(lines [][]string, directive string) bool {
	for _, f := range lines {
		if f[0] == directive {
			return true
		}
	}
	return false
}

// caddyMentions: some field contains s.
func caddyMentions(lines [][]string, s string) bool {
	for _, f := range lines {
		for _, w := range f {
			if strings.Contains(w, s) {
				return true
			}
		}
	}
	return false
}

// caddyFiltersURI: a log filter deletes, replaces or hashes the request URI,
// or removes both the code and the state query parameters from it.
func caddyFiltersURI(lines [][]string) bool {
	for i, f := range lines {
		if f[0] != "request>uri" || len(f) < 2 {
			continue
		}
		switch f[1] {
		case "delete", "replace", "hash":
			return true
		case "query":
			removed := map[string]bool{}
			for _, q := range lines[i+1:] {
				if q[0] == "}" {
					break
				}
				if len(q) >= 2 && (q[0] == "delete" || q[0] == "replace" || q[0] == "hash") {
					removed[q[1]] = true
				}
			}
			if removed["code"] && removed["state"] {
				return true
			}
		}
	}
	return false
}

// caddyFiltersLocation: a log filter deletes the response headers, or
// deletes, replaces or hashes the Location header.
func caddyFiltersLocation(lines [][]string) bool {
	for _, f := range lines {
		if len(f) < 2 {
			continue
		}
		if f[0] == "resp_headers" && f[1] == "delete" {
			return true
		}
		if strings.EqualFold(f[0], "resp_headers>Location") && (f[1] == "delete" || f[1] == "replace" || f[1] == "hash") {
			return true
		}
	}
	return false
}

// --- N1: the catalogue connector serves listed tools only --------------------

// TestM2_CatalogueRefusesHiddenTools: the catalogue connector serves only
// listed tools, as the website does. A tool that failed its checks, or that a
// reviewer hid, is never found by catalogue_search, and catalogue_server and
// catalogue_install refuse it.
func TestM2_CatalogueRefusesHiddenTools(t *testing.T) {
	a := newWebApp(t)
	ctx := context.Background()
	db := a.h.store.DB
	for _, tool := range []struct{ slug, visibility string }{{"listed-probe", "listed"}, {"hidden-probe", "hidden"}} {
		if _, err := db.ExecContext(ctx, `INSERT INTO tools (slug, name, description, repo_url, visibility) VALUES ($1, $1, $2, $3, $4)`,
			tool.slug, tool.slug+" description", "https://github.com/example/"+tool.slug, tool.visibility); err != nil {
			t.Fatal(err)
		}
	}
	resource := a.site + "/mcp/catalogue"
	access, _ := a.oauthToken(a.h.signIn("carol"), resource)["access_token"].(string)
	s := mcpSession(t, resource, access)

	if text, failed := callTool(ctx, s, "catalogue_search", map[string]any{"query": "probe"}); failed || !strings.Contains(text, "listed-probe") || strings.Contains(text, "hidden-probe") {
		t.Errorf("N1: catalogue_search for \"probe\" should find listed-probe and not hidden-probe: %q (failed=%v)", text, failed)
	}
	for _, name := range []string{"catalogue_server", "catalogue_install"} {
		if text, failed := callTool(ctx, s, name, map[string]any{"name": "listed-probe"}); failed || !strings.Contains(text, "listed-probe") {
			t.Fatalf("%s for a listed tool: %q (failed=%v)", name, text, failed)
		}
		text, _ := callTool(ctx, s, name, map[string]any{"name": "hidden-probe"})
		if strings.Contains(text, "hidden-probe description") || strings.Contains(text, "github.com/example/hidden-probe") || strings.Contains(text, `"methods"`) {
			t.Errorf("NOT BUILT (M2, N1): %s serves the hidden tool hidden-probe: %q", name, text)
		}
	}
}

// --- R1: member credentials work under the runtime role ----------------------

// TestM1_MemberCredentialUnderRuntimeRole: a member's own credential works
// when the whole app runs on an mcpkg_app pool, as in production (ADR-0009,
// ADR-0015). Outside a workspace scope that role sees no tenant rows, so the
// gateway must read member credentials inside the scope, as it does shared
// ones.
func TestM1_MemberCredentialUnderRuntimeRole(t *testing.T) {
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

	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	key, err := custody.NewServerKey(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rand.Read(raw)
	keys, err := custody.NewSoftwareKeys(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	store := authn.DBStore{DB: rt}
	auth := authn.New([]*authn.Provider{authn.GitHub("id", "secret")}, store, "https://mcpkg.test", "key", nil)
	api := console.New(rt, auth, "https://mcpkg.test", quietLog())
	api.Custody = key
	api.Broker = broker.New(rt, keys, key, quietLog())
	h := &consoleHarness{t: t, api: api, store: store}
	need := func(what string, r resp, code int) {
		t.Helper()
		if r.code != code {
			t.Fatalf("%s as %s: HTTP %d %v, want %d", what, runtimeRole, r.code, r.body, code)
		}
	}
	alice, bob := h.signIn("alice-runtime"), h.signIn("bob-runtime")

	ws := h.call(alice, http.MethodPost, "/api/v1/workspaces", `{"name":"Acme"}`)
	need("create workspace", ws, http.StatusCreated)
	base := "/api/v1/workspaces/" + ws.body["id"].(string)
	link, _ := h.call(alice, http.MethodPost, base+"/invites", `{}`).body["url"].(string)
	if !strings.Contains(link, "#") {
		t.Fatalf("invite as %s: no invite link (%q)", runtimeRole, link)
	}
	need("bob joins", h.call(bob, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+link[strings.Index(link, "#")+1:]+`"}`), http.StatusOK)
	var bobID int64
	if err := conn.QueryRowContext(ctx, `SELECT p.id FROM principals p
		JOIN accounts a ON a.id = p.account_id JOIN workspaces w ON w.id = p.workspace_id
		WHERE w.public_id = $1 AND a.subject = 'bob-runtime'`, ws.body["id"]).Scan(&bobID); err != nil {
		t.Fatal(err)
	}

	// A connection that starts shared, with alice's credential, then
	// switches to per_member, where bob calls with his own.
	up := newKeyUpstream(t)
	connID := h.id("connection", h.call(alice, http.MethodPost, base+"/connections",
		`{"name":"echo","endpoint_url":"https://api.example.com/mcp","scope":"workspace"}`))
	if _, err := conn.ExecContext(ctx, `UPDATE connections SET endpoint_url = $1 WHERE id = $2`, up.srv.URL, connID); err != nil {
		t.Fatal(err)
	}
	need("shared credential", h.call(alice, http.MethodPut, fmt.Sprintf("%s/connections/%d/credential", base, connID),
		`{"kind":"bearer","value":"alice-shared-secret"}`), http.StatusNoContent)
	gw := h.id("gateway", h.call(alice, http.MethodPost, base+"/gateways", `{"name":"Team","kind":"shared"}`))
	need("select connection", h.call(alice, http.MethodPut, fmt.Sprintf("%s/gateways/%d/connections/%d", base, gw, connID), ""), http.StatusNoContent)
	h.id("grant", h.call(alice, http.MethodPost, base+"/grants", fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, bobID, gw)))
	h.id("grant", h.call(alice, http.MethodPost, base+"/grants", fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, bobID, connID)))
	tok := h.call(bob, http.MethodPost, fmt.Sprintf("%s/gateways/%d/tokens", base, gw), `{"name":"t"}`)
	need("bob's gateway token", tok, http.StatusCreated)
	token, _ := tok.body["token"].(string)
	gwURL, _ := tok.body["url"].(string)

	pool := x509.NewCertPool()
	pool.AddCert(up.srv.Certificate())
	g := gateway.New(rt, key, egress.Client(egress.Options{AllowLoopback: true, RootCAs: pool}), quietLog())
	g.Broker = broker.New(rt, keys, key, quietLog())
	mux := http.NewServeMux()
	mux.Handle("/mcp/{gateway}", g.Handler())
	srv := httptest.NewServer(mux)
	defer srv.Close()
	s := mcpSession(t, srv.URL+"/mcp/"+strings.TrimPrefix(gwURL, "https://mcpkg.test/mcp/"), token)
	tool := fmt.Sprintf("c%d__echo", connID)

	// Control: while the connection is shared, bob's call works as
	// mcpkg_app, so a failure below is about the member credential.
	if text, failed := callTool(ctx, s, tool, map[string]any{"text": "shared"}); failed || text != "echo: shared" || up.calls("alice-shared-secret") != 1 {
		t.Fatalf("setup: bob's call on the shared connection, as %s: %q (failed=%v)", runtimeRole, text, failed)
	}

	need("per_member", h.call(alice, http.MethodPatch, fmt.Sprintf("%s/connections/%d", base, connID), `{"credential_mode":"per_member"}`), http.StatusNoContent)
	need("bob's credential", h.call(bob, http.MethodPut, fmt.Sprintf("%s/connections/%d/member-credential", base, connID),
		`{"kind":"bearer","value":"bob-runtime-secret"}`), http.StatusNoContent)
	text, failed := callTool(ctx, s, tool, map[string]any{"text": "own"})
	if failed || text != "echo: own" || up.calls("bob-runtime-secret") != 1 {
		t.Errorf("NOT BUILT (M1, R1): bob's call with his own credential, as %s: %q (failed=%v); the gateway must read member credentials inside the workspace scope", runtimeRole, text, failed)
	}
	if n := up.calls("alice-shared-secret"); n != 1 {
		t.Errorf("M1, R1: the provider ran %d more call(s) with the shared credential after the switch to per_member", n-1)
	}
}

// --- R6 and R2: a per_member call never runs with the shared credential ------

// keyUpstream is an MCP provider that accepts any bearer token and counts the
// tools/call requests made with each, so a gate can tell whose credential
// reached the provider.
type keyUpstream struct {
	srv *httptest.Server
	mu  sync.Mutex
	got map[string]int
}

func newKeyUpstream(t *testing.T) *keyUpstream {
	t.Helper()
	u := &keyUpstream{got: map[string]int{}}
	up := mcp.NewServer(&mcp.Implementation{Name: "key-upstream", Version: "1"}, nil)
	schema := json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)
	up.AddTool(&mcp.Tool{Name: "echo", Description: "echo text", InputSchema: schema},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var in struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(req.Params.Arguments, &in)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo: " + in.Text}}}, nil
		})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return up }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	u.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var msg struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(body, &msg) == nil && msg.Method == "tools/call" {
			u.mu.Lock()
			u.got[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]++
			u.mu.Unlock()
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// calls returns how many tools/call requests carried the bearer token.
func (u *keyUpstream) calls(token string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.got[token]
}

// newMemberGateway starts a gateway on the world's database that trusts the
// upstream, opens shared credentials with the world's custody key, and opens
// member credentials with a fresh envelope-v2 key service. The console API
// gets the same broker, so members can store their own credentials through
// it. It returns the gateway's base URL and the key service.
func newMemberGateway(t *testing.T, w *world, up *keyUpstream) (string, custody.KeyService) {
	t.Helper()
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	keys, err := custody.NewSoftwareKeys(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	db := w.h.store.DB
	key := w.h.api.Custody
	w.h.api.Broker = broker.New(db, keys, key, quietLog())
	pool := x509.NewCertPool()
	pool.AddCert(up.srv.Certificate())
	g := gateway.New(db, key, egress.Client(egress.Options{AllowLoopback: true, RootCAs: pool}), quietLog())
	g.Broker = broker.New(db, keys, key, quietLog())
	mux := http.NewServeMux()
	mux.Handle("/mcp/{gateway}", g.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, keys
}

// TestM4_PerMemberCallNeverUsesSharedCredential (R6): a call on a per_member
// connection runs with the caller's own credential or not at all (ADR-0015).
// The shared credential never reaches the provider, even when the member's
// credential is deleted after the call was admitted, or when the gateway
// can't look the credential up after admission.
func TestM4_PerMemberCallNeverUsesSharedCredential(t *testing.T) {
	ctx := context.Background()
	up := newKeyUpstream(t)
	w := newWorld(t)
	db := w.h.store.DB
	cid := w.connection("team", "workspace", w.aliceID, up.srv.URL)
	w.setCredential(w.alice, cid, "alice-shared-secret")
	gw := w.gateway(w.alice, "Team", "shared", cid)
	w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, w.bobID, gw))
	w.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, w.bobID, cid))
	gwURL, _ := newMemberGateway(t, w, up)
	mode := w.h.call(w.alice, http.MethodPatch, fmt.Sprintf("%s/connections/%d", w.base, cid), `{"credential_mode":"per_member"}`)
	if mode.code != http.StatusNoContent {
		t.Fatalf("switch to per_member: HTTP %d %v", mode.code, mode.body)
	}
	memberCred := fmt.Sprintf("%s/connections/%d/member-credential", w.base, cid)
	storeBobs := func() {
		t.Helper()
		if r := w.h.call(w.bob, http.MethodPut, memberCred, `{"kind":"bearer","value":"bob-secret"}`); r.code != http.StatusNoContent {
			t.Fatalf("bob stores his credential: HTTP %d %v", r.code, r.body)
		}
	}
	storeBobs()
	token, ep := w.token(w.bob, gw)
	s := mcpSession(t, gwURL+strings.TrimPrefix(ep, w.gwURL), token)
	tool := fmt.Sprintf("c%d__echo", cid)

	// Bob's own credential works, so the cases below test the fallback only.
	if text, failed := callTool(ctx, s, tool, map[string]any{"text": "hi"}); failed || text != "echo: hi" || up.calls("bob-secret") == 0 {
		t.Fatalf("bob's call with his own credential: %q (failed=%v, provider calls with it: %d)", text, failed, up.calls("bob-secret"))
	}

	// call makes one more call as bob. Refusing it is fine, and so is
	// running it with bob's credential; the shared credential is not.
	call := func(t *testing.T) {
		t.Helper()
		shared, own := up.calls("alice-shared-secret"), up.calls("bob-secret")
		text, failed := callTool(ctx, s, tool, map[string]any{"text": "again"})
		if n := up.calls("alice-shared-secret") - shared; n != 0 {
			t.Errorf("NOT BUILT (M4, R6): the provider ran bob's call on a per_member connection with the shared credential (%d call(s); result %q, failed=%v)", n, text, failed)
		}
		if !failed && up.calls("bob-secret") == own {
			t.Errorf("R6: the call succeeded (%q), but the provider never saw bob's credential", text)
		}
	}

	t.Run("credential deleted after admission", func(t *testing.T) {
		// Deletes the caller's member credential in the admission
		// transaction, right after the gateway checked it.
		if _, err := db.ExecContext(ctx, `
			CREATE FUNCTION acceptance_drop_member_credential() RETURNS trigger
			LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
			BEGIN
				DELETE FROM member_credentials
				WHERE workspace_id = NEW.workspace_id AND connection_id = NEW.connection_id AND principal_id = NEW.principal_id;
				RETURN NEW;
			END $$;
			CREATE TRIGGER acceptance_drop_member_credential AFTER INSERT ON invocations
				FOR EACH ROW EXECUTE FUNCTION acceptance_drop_member_credential();`); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.ExecContext(ctx, `DROP TRIGGER acceptance_drop_member_credential ON invocations`); err != nil {
				t.Error(err)
			}
		}()
		call(t)
	})

	t.Run("lookup fails after admission", func(t *testing.T) {
		storeBobs()
		// The credential check fails whenever it runs outside a workspace
		// scope, as on a pooled connection after admission.
		var exists bool
		if err := db.QueryRowContext(ctx, `SELECT to_regprocedure('mcpkg_member_credential_exists(bigint,bigint,bigint)') IS NOT NULL`).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Log("mcpkg_member_credential_exists is gone, so there is no lookup to break; checking the call as it is")
		} else if _, err := db.ExecContext(ctx, `
			ALTER FUNCTION mcpkg_member_credential_exists(bigint, bigint, bigint) RENAME TO acceptance_member_credential_exists;
			CREATE FUNCTION mcpkg_member_credential_exists(p_workspace bigint, p_connection bigint, p_principal bigint)
			RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
			BEGIN
				IF coalesce(current_setting('mcpkg.workspace_id', true), '') = '' THEN
					RAISE EXCEPTION 'acceptance: member credential lookup outside a workspace scope';
				END IF;
				RETURN acceptance_member_credential_exists(p_workspace, p_connection, p_principal);
			END $$;
			GRANT EXECUTE ON FUNCTION mcpkg_member_credential_exists(bigint, bigint, bigint) TO PUBLIC;`); err != nil {
			t.Fatal(err)
		}
		call(t)
	})
}

// TestM4_PerMemberRefusedForOAuthConnections (R2): members can't sign in to an
// OAuth provider with their own account yet, so an OAuth connection can't be
// switched to per_member, and a per_member call never sends the shared OAuth
// token, even on a connection that was switched before the fix.
func TestM4_PerMemberRefusedForOAuthConnections(t *testing.T) {
	ctx := context.Background()
	up := newKeyUpstream(t)
	w := newWorld(t)
	db := w.h.store.DB
	cid := w.connection("crm", "workspace", w.aliceID, up.srv.URL)
	// The shared OAuth account, stored as the upstream sign-in stores it.
	sealed, err := upstream.Seal(w.h.api.Custody, upstream.Credential{Tokens: upstream.Tokens{AccessToken: "shared-oauth-token"}},
		upstream.CredentialBinding(w.wsID, cid, 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO connection_credentials
			(connection_id, workspace_id, kind, header_name, key_id, nonce, ciphertext, version, updated_by)
		VALUES ($1, $2, $3, 'Authorization', $4, $5, $6, 1, $7)`,
		cid, w.wsID, upstream.Kind, sealed.KeyID, sealed.Nonce, sealed.Ciphertext, w.aliceID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE connections SET status = 'ready' WHERE workspace_id = $1 AND id = $2`, w.wsID, cid); err != nil {
		t.Fatal(err)
	}
	gw := w.gateway(w.alice, "Team", "shared", cid)
	w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, w.bobID, gw))
	w.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, w.bobID, cid))
	gwURL, keys := newMemberGateway(t, w, up)

	// The console refuses per_member on an OAuth connection.
	if r := w.h.call(w.alice, http.MethodPatch, fmt.Sprintf("%s/connections/%d", w.base, cid), `{"credential_mode":"per_member"}`); r.code != http.StatusConflict {
		t.Errorf("NOT BUILT (M4, R2): switching an OAuth connection to per_member: HTTP %d %v, want 409 until members can sign in to the provider themselves", r.code, r.body)
	}

	// A connection switched before the fix: bob's call never sends the
	// shared OAuth token.
	if _, err := db.ExecContext(ctx, `UPDATE connections SET credential_mode = 'per_member' WHERE workspace_id = $1 AND id = $2`, w.wsID, cid); err != nil {
		t.Logf("the database refuses per_member on an OAuth connection: %v", err)
		return
	}
	if r := w.h.call(w.bob, http.MethodPut, fmt.Sprintf("%s/connections/%d/member-credential", w.base, cid), `{"kind":"bearer","value":"bob-secret"}`); r.code != http.StatusNoContent {
		// Refused by the console: store one directly, as an older row would be.
		env, err := custody.SealV2(ctx, keys, []byte("bob-secret"), custody.BindingV2{
			WorkspaceID: w.wsID, ConnectionID: cid, Version: 1, Kind: "bearer",
			HeaderName: "Authorization", Subject: "member:" + fmt.Sprint(w.bobID),
			CustodyMode: "managed", KeyVersion: 1, Revision: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO member_credentials
				(workspace_id, connection_id, principal_id, kind, header_name, key_id, nonce, ciphertext,
				 envelope_version, wrapped_dek, wrap_key_ref, wrap_version, key_version, credential_revision, version, updated_by)
			VALUES ($1, $2, $3, 'bearer', 'Authorization', $4, $5, $6, 'v2', $7, $8, $9, 1, 1, 1, $3)`,
			w.wsID, cid, w.bobID, env.WrapKeyRef, env.Nonce, env.Ciphertext, env.WrappedDEK, env.WrapKeyRef, env.WrapVersion); err != nil {
			t.Fatal(err)
		}
	}
	token, ep := w.token(w.bob, gw)
	s := mcpSession(t, gwURL+strings.TrimPrefix(ep, w.gwURL), token)
	text, failed := callTool(ctx, s, fmt.Sprintf("c%d__echo", cid), map[string]any{"text": "hi"})
	if n := up.calls("shared-oauth-token"); n != 0 {
		t.Errorf("NOT BUILT (M4, R2): the provider ran bob's per_member call with the shared OAuth token (%d call(s); result %q, failed=%v)", n, text, failed)
	}
}

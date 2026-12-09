//go:build acceptance

package e2e

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/mcpkg/mcpkg/internal/authn"
)

// Milestone acceptance gates for M2 to M4 from the rev 1.5 implementation
// handoff. Each test is named after its milestone, and while the feature is
// missing its failure message starts with NOT BUILT. The acceptance build tag
// keeps them out of the normal test run and the deploy gate:
//
//	TEST_DATABASE_URL=... go test -tags acceptance ./internal/e2e -run '^TestM[0-9]_' -v
//
// The M1 gates passed and now live in baseline_m1_test.go, in the normal test
// run. Table, route and error names come from the handoff. If an ADR picks
// another name, change the test in the same pull request. docs/ACCEPTANCE.md
// lists every gate.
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

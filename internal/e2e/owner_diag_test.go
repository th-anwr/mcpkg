package e2e

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
)

// TestOwnerGatewayStopsListingAfterRemoval replicates the reviewer's
// TestM3_OwnerGatewayActsAsTheCaller in the go job: after alice leaves the
// workspace, her owner gateway must list and call nothing from it.
func TestOwnerGatewayStopsListingAfterRemoval(t *testing.T) {
	ctx := context.Background()
	up := newSecretUpstream(t, "team-secret")
	w := newWorld(t, up, newSecretUpstream(t, "unused"))
	conn := w.connection("team", "workspace", w.aliceID, up.srv.URL)
	w.setCredential(w.alice, conn, "team-secret")
	_ = w.gateway(w.alice, "Team", "shared", conn)

	// Provision alice's owner gateway through the console API.
	r := w.h.call(w.alice, http.MethodPost, "/api/v1/me/owner-gateway", "{}")
	pub, _ := r.body["public_id"].(string)
	if pub == "" {
		t.Fatalf("provision owner gateway: %d %v", r.code, r.body)
	}

	// Write an owner token directly, like the gate's fallback helper.
	token := "mcpkg_oat_diag" + pub
	if _, err := w.h.store.DB.ExecContext(ctx, `INSERT INTO oauth_clients (client_id, client_name, redirect_uris)
		VALUES ('diag', 'diag', ARRAY['http://127.0.0.1:9/cb']) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(token))
	if _, err := w.h.store.DB.ExecContext(ctx, `INSERT INTO oauth_tokens (client_id, resource, owner_gateway_id, access_hash, refresh_hash, access_expires_at, refresh_expires_at)
		SELECT 'diag', 'owner', id, $1, $1, now() + interval '15 minutes', now() + interval '1 day'
		FROM owner_gateways WHERE public_id = $2`, sum[:], pub); err != nil {
		t.Fatal(err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(up.srv.Certificate())
	// Same v1 custody key as the world's console, so the team credential opens.
	g := gateway.New(w.h.store.DB, w.h.api.Custody, egress.Client(egress.Options{AllowLoopback: true, RootCAs: pool}), quietLog())
	g.SiteURL = "http://diag"
	mux := http.NewServeMux()
	mux.Handle("/mcp/owner/{gateway}", g.OwnerHandler())
	srv := httptest.NewServer(mux)
	defer srv.Close()
	s := mcpSession(t, srv.URL+"/mcp/owner/"+pub, token)

	names := diagSearch(t, s, "")
	if len(names) == 0 {
		t.Fatalf("setup: alice's owner gateway lists nothing")
	}

	// Alice leaves; bob becomes owner (written directly, like the gate).
	if _, err := w.h.store.DB.ExecContext(ctx, `UPDATE principals SET role = 'member', status = 'removed' WHERE id = $1`, w.aliceID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.h.store.DB.ExecContext(ctx, `UPDATE principals SET role = 'owner' WHERE id = $1`, w.bobID); err != nil {
		t.Fatal(err)
	}
	// Diagnostics: what the owner gateway sees now.
	var ogAccount, wsID int64
	if err := w.h.store.DB.QueryRowContext(ctx, `SELECT owner_account_id FROM owner_gateways WHERE public_id = $1`, pub).Scan(&ogAccount); err != nil {
		t.Fatal(err)
	}
	if err := w.h.store.DB.QueryRowContext(ctx, `SELECT id FROM workspaces LIMIT 1`).Scan(&wsID); err != nil {
		t.Fatal(err)
	}
	t.Logf("owner_account_id=%d wsID=%d aliceID=%d bobID=%d", ogAccount, wsID, w.aliceID, w.bobID)
	prows, err := w.h.store.DB.QueryContext(ctx, `SELECT p.id, p.account_id, p.status, p.role FROM principals p WHERE p.workspace_id = $1`, wsID)
	if err != nil {
		t.Fatal(err)
	}
	for prows.Next() {
		var pid, acct int64
		var status, role string
		if err := prows.Scan(&pid, &acct, &status, &role); err != nil {
			t.Fatal(err)
		}
		t.Logf("principal id=%d account=%d status=%s role=%s", pid, acct, status, role)
	}
	_ = prows.Close()
	grows, err := w.h.store.DB.QueryContext(ctx, `SELECT owner_gateway_id, workspace_id FROM gateway_workspaces`)
	if err != nil {
		t.Fatal(err)
	}
	for grows.Next() {
		var og, ws int64
		if err := grows.Scan(&og, &ws); err != nil {
			t.Fatal(err)
		}
		t.Logf("attachment og=%d ws=%d", og, ws)
	}
	_ = grows.Close()
	if after := diagSearch(t, s, ""); len(after) != 0 {
		t.Fatalf("after alice was removed, her owner gateway still lists %v", after)
	}
}

// diagSearch runs search_tools through the session and returns the names.
func diagSearch(t *testing.T, s *mcp.ClientSession, query string) []string {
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

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// TestAuditCommitsWithTheChange: every wired security-relevant change writes
// its audit row (and, for gateway calls, its outbox row) in the same
// transaction, and the audit table is append-only for the runtime role
// (ADR-0011).
func TestAuditCommitsWithTheChange(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	h := newConsoleHarness(t)
	alice, bob := h.signIn("alice-audit"), h.signIn("bob-audit")

	ws := h.call(alice, http.MethodPost, "/api/v1/workspaces", `{"name":"Acme"}`)
	if ws.code != http.StatusCreated {
		t.Fatalf("create workspace: %d %v", ws.code, ws.body)
	}
	base := "/api/v1/workspaces/" + ws.body["id"].(string)
	var wsID int64
	if err := conn.QueryRowContext(ctx, `SELECT id FROM workspaces WHERE public_id = $1`, ws.body["id"]).Scan(&wsID); err != nil {
		t.Fatal(err)
	}
	link, _ := h.call(alice, http.MethodPost, base+"/invites", `{}`).body["url"].(string)
	h.expect("bob joins", h.call(bob, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+link[strings.Index(link, "#")+1:]+`"}`), http.StatusOK)

	ids := map[string]int64{}
	for _, x := range h.call(alice, http.MethodGet, base, "").body["members"].([]any) {
		m := x.(map[string]any)
		ids[m["name"].(string)] = int64(m["id"].(float64))
	}
	gw := h.id("gateway", h.call(alice, http.MethodPost, base+"/gateways", `{"name":"G","kind":"shared"}`))
	h.expect("grant bob", h.call(alice, http.MethodPost, base+"/grants",
		fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, ids["bob-audit"], gw)), http.StatusCreated)
	h.expect("remove bob", h.call(alice, http.MethodDelete, fmt.Sprintf("%s/members/%d", base, ids["bob-audit"]), ""), http.StatusNoContent)

	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := conn.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// One audit row per wired action, all scoped to this workspace.
	for action, want := range map[string]int{
		"workspace.create": 1, "invite.accept": 1, "grant.create": 1, "member.remove": 1,
	} {
		if n := count(`SELECT count(*) FROM audit_events WHERE workspace_id = $1 AND action = $2`, wsID, action); n < want {
			t.Errorf("audit %s: %d rows, want at least %d", action, n, want)
		}
	}
	// The runtime role can append but never UPDATE or DELETE audit rows
	// (checked by the gate; re-checked here so the go job guards it too).
	var canUpdate, canDelete bool
	if err := conn.QueryRowContext(ctx, `SELECT has_table_privilege('mcpkg_app', 'audit_events', 'UPDATE'),
		has_table_privilege('mcpkg_app', 'audit_events', 'DELETE')`).Scan(&canUpdate, &canDelete); err != nil {
		t.Fatal(err)
	}
	if canUpdate || canDelete {
		t.Errorf("mcpkg_app can modify audit_events (update=%v delete=%v); audit must be append-only", canUpdate, canDelete)
	}

	// A gateway call writes its admission audit and its outbox row together.
	good := newSecretUpstream(t, "audit-secret")
	refusing := newSecretUpstream(t, "audit-secret-unused")
	w := newWorld(t, good, refusing)
	okConn := w.connection("good", "workspace", w.aliceID, good.srv.URL)
	w.setCredential(w.alice, okConn, "audit-secret")
	okGW := w.gateway(w.alice, "Good", "shared", okConn)
	w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, w.bobID, okGW))
	w.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, w.bobID, okConn))
	token, endpoint := w.token(w.bob, okGW)
	s := w.session(endpoint, token)
	if text, failed := callTool(w.ctx, s, fmt.Sprintf("c%d__echo", okConn), map[string]any{"text": "hi"}); failed || text != "echo: hi" {
		t.Fatalf("call: %q (failed=%v)", text, failed)
	}
	if n := count(`SELECT count(*) FROM audit_events WHERE workspace_id = $1 AND action = 'gateway.call.admit' AND stage = 'admitted'`, w.wsID); n != 1 {
		t.Errorf("gateway.call.admit audit rows: %d, want 1", n)
	}
	if n := count(`SELECT count(*) FROM outbox WHERE topic = 'gateway.call.admitted' AND payload->>'workspace_id' = $1`,
		fmt.Sprint(w.wsID)); n != 1 {
		t.Errorf("outbox rows for the admitted call: %d, want 1", n)
	}
}

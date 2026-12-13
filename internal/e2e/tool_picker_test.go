package e2e

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
)

// TestToolPickerAddsOneRulePerTickedTool covers the access rule dialog's tool
// picker. The tool list carries each tool's input schema for its details, and
// one request adds a rule per ticked tool: all of them or none, audited one by
// one, with one policy epoch step.
func TestToolPickerAddsOneRulePerTickedTool(t *testing.T) {
	h := newConsoleHarness(t)
	db := h.store.DB
	ctx := context.Background()
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	key, err := custody.NewServerKey(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	h.api.Custody = key
	upstream := newMCPUpstream(t)
	pool := x509.NewCertPool()
	pool.AddCert(upstream.srv.Certificate())
	h.api.ListTools = gateway.New(db, key, egress.Client(egress.Options{AllowLoopback: true, RootCAs: pool}), nil).ToolInfos

	alice, bob := h.signIn("alice-picker"), h.signIn("bob-picker")
	ws := h.call(alice, http.MethodPost, "/api/v1/workspaces", `{"name":"Acme"}`)
	if ws.code != http.StatusCreated {
		t.Fatalf("create workspace: %d %v", ws.code, ws.body)
	}
	base := "/api/v1/workspaces/" + ws.body["id"].(string)
	link, _ := h.call(alice, http.MethodPost, base+"/invites", `{}`).body["url"].(string)
	h.expect("bob joins", h.call(bob, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+link[strings.Index(link, "#")+1:]+`"}`), http.StatusOK)
	view := h.call(alice, http.MethodGet, base, "")
	var bobID int64
	for _, x := range view.body["members"].([]any) {
		if m := x.(map[string]any); m["name"] == "bob-picker" {
			bobID = int64(m["id"].(float64))
		}
	}
	gwID := int64(view.body["gateway"].(map[string]any)["id"].(float64))

	// The API refuses loopback endpoints, so the test inserts the upstream
	// connection itself, then puts it in the gateway and saves its credential.
	var wsID, aliceID, connID int64
	if err := db.QueryRowContext(ctx, `SELECT w.id, p.id FROM workspaces w JOIN principals p ON p.workspace_id = w.id AND p.role = 'owner'
		WHERE w.public_id = $1`, ws.body["id"]).Scan(&wsID, &aliceID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO connections (workspace_id, owner_id, scope, name, endpoint_url, custody_mode)
		VALUES ($1, $2, 'workspace', 'fake', $3, 'managed') RETURNING id`, wsID, aliceID, upstream.srv.URL).Scan(&connID); err != nil {
		t.Fatal(err)
	}
	h.expect("add to gateway", h.call(alice, http.MethodPut, fmt.Sprintf("%s/gateways/%d/connections/%d", base, gwID, connID), ""), http.StatusNoContent)
	h.expect("credential", h.call(alice, http.MethodPut, fmt.Sprintf("%s/connections/%d/credential", base, connID), `{"kind":"bearer","value":"upstream-secret"}`), http.StatusNoContent)

	// Each listed tool carries its input schema.
	tools := h.call(alice, http.MethodGet, fmt.Sprintf("%s/connections/%d/tools", base, connID), "")
	list, _ := tools.body["tools"].([]any)
	if tools.code != http.StatusOK || len(list) != 2 {
		t.Fatalf("tools: %d %v", tools.code, tools.body)
	}
	for _, x := range list {
		schema, _ := x.(map[string]any)["input_schema"].(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		if _, ok := props["query"]; !ok {
			t.Errorf("tool %v: no input schema with its query argument", x)
		}
	}

	count := func(q string, args ...any) int64 {
		t.Helper()
		var n int64
		if err := db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	rules := func() int64 {
		return count(`SELECT count(*) FROM access_grants WHERE workspace_id = $1 AND principal_id = $2 AND connection_id = $3`, wsID, bobID, connID)
	}
	epoch := func() int64 { return count(`SELECT policy_epoch FROM workspaces WHERE id = $1`, wsID) }
	audits := func() int64 {
		return count(`SELECT count(*) FROM audit_events WHERE workspace_id = $1 AND action = 'grant.create'`, wsID)
	}
	batch := func(who, body string) resp { return h.call(who, http.MethodPost, base+"/grants/batch", body) }

	// Refused batches add nothing.
	many := make([]string, 201)
	for i := range many {
		many[i] = fmt.Sprintf(`"t%d"`, i)
	}
	for what, body := range map[string]string{
		"no tools":         fmt.Sprintf(`{"principal_id":%d,"connection_id":%d,"tools":[]}`, bobID, connID),
		"an empty name":    fmt.Sprintf(`{"principal_id":%d,"connection_id":%d,"tools":["search"," "]}`, bobID, connID),
		"a long name":      fmt.Sprintf(`{"principal_id":%d,"connection_id":%d,"tools":["%s"]}`, bobID, connID, strings.Repeat("x", 129)),
		"too many tools":   fmt.Sprintf(`{"principal_id":%d,"connection_id":%d,"tools":[%s]}`, bobID, connID, strings.Join(many, ",")),
		"no connection":    fmt.Sprintf(`{"principal_id":%d,"tools":["search"]}`, bobID),
		"no member":        fmt.Sprintf(`{"connection_id":%d,"tools":["search"]}`, connID),
		"a strange effect": fmt.Sprintf(`{"effect":"maybe","principal_id":%d,"connection_id":%d,"tools":["search"]}`, bobID, connID),
	} {
		h.expect(what, batch(alice, body), http.StatusBadRequest)
	}
	h.expect("a member adds rules", batch(bob, fmt.Sprintf(`{"principal_id":%d,"connection_id":%d,"tools":["search"]}`, bobID, connID)), http.StatusForbidden)
	if n := rules(); n != 0 {
		t.Fatalf("refused batches added %d rules", n)
	}

	// A good batch adds one rule per distinct tool.
	before, auditsBefore := epoch(), audits()
	r := batch(alice, fmt.Sprintf(`{"principal_id":%d,"connection_id":%d,"tools":["search"," search ","list_things"]}`, bobID, connID))
	if ids, _ := r.body["ids"].([]any); r.code != http.StatusCreated || len(ids) != 2 {
		t.Fatalf("batch: %d %v", r.code, r.body)
	}
	if n := rules(); n != 2 {
		t.Errorf("rules after the batch: %d, want 2", n)
	}
	if e := epoch(); e != before+1 {
		t.Errorf("the policy epoch went from %d to %d, want one step", before, e)
	}
	if n := audits(); n != auditsBefore+2 {
		t.Errorf("grant.create audit rows went from %d to %d, want two more", auditsBefore, n)
	}

	// Bob may call the ticked tool and not the others.
	h.expect("bob's gateway access", h.call(alice, http.MethodPost, base+"/grants", fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, bobID, gwID)), http.StatusCreated)
	preview := func(tool string) map[string]any {
		return h.call(alice, http.MethodPost, base+"/access-preview",
			fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d,"connection_id":%d,"tool":%q}`, bobID, gwID, connID, tool)).body
	}
	if p := preview("search"); p["allowed"] != true {
		t.Errorf("search, ticked: %v", p)
	}
	if p := preview("delete_repo"); p["allowed"] != false || p["reason"] != "no_connection_grant" {
		t.Errorf("delete_repo, not ticked: %v", p)
	}

	// A deny batch works the same way, and a deny wins.
	h.expect("deny batch", batch(alice, fmt.Sprintf(`{"effect":"deny","principal_id":%d,"connection_id":%d,"tools":["search"]}`, bobID, connID)), http.StatusCreated)
	if p := preview("search"); p["allowed"] != false || p["reason"] != "explicit_deny" {
		t.Errorf("search after the deny: %v", p)
	}
}

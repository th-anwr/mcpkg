package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/console"
)

type consoleHarness struct {
	t     *testing.T
	api   *console.API
	store authn.DBStore
}

type resp struct {
	code int
	body map[string]any
}

func newConsoleHarness(t *testing.T) *consoleHarness {
	db := testDB(t)
	store := authn.DBStore{DB: db}
	auth := authn.New([]*authn.Provider{authn.GitHub("id", "secret")}, store, "https://mcpkg.test", "key", nil)
	return &consoleHarness{t: t, api: console.New(db, auth, "https://mcpkg.test", nil), store: store}
}

// signIn creates an account with a live session and returns its cookie value.
func (h *consoleHarness) signIn(name string) string {
	h.t.Helper()
	ctx := context.Background()
	acct, err := h.store.UpsertAccount(ctx, authn.Identity{IDP: "github", Subject: name, Name: name})
	if err != nil {
		h.t.Fatal(err)
	}
	raw := "session-" + name
	sum := sha256.Sum256([]byte(raw))
	if err := h.store.CreateSession(ctx, acct.ID, sum[:], time.Now().Add(time.Hour), ""); err != nil {
		h.t.Fatal(err)
	}
	return raw
}

func (h *consoleHarness) call(who, method, path, body string) resp {
	h.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, "https://mcpkg.test"+path, rd)
	if method != http.MethodGet {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set("Origin", "https://mcpkg.test")
	r.AddCookie(&http.Cookie{Name: authn.SessionCookie, Value: who})
	rec := httptest.NewRecorder()
	h.api.ServeHTTP(rec, r)
	out := resp{code: rec.Code}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

// id requires a 201 and returns the new object's id.
func (h *consoleHarness) id(what string, r resp) int64 {
	h.t.Helper()
	if r.code != http.StatusCreated {
		h.t.Fatalf("%s: HTTP %d %v", what, r.code, r.body)
	}
	v, _ := r.body["id"].(float64)
	return int64(v)
}

func (h *consoleHarness) expect(what string, r resp, code int) {
	h.t.Helper()
	if r.code != code {
		h.t.Errorf("%s: HTTP %d %v, want %d", what, r.code, r.body, code)
	}
}

func TestConsoleGatewaysAndGrants(t *testing.T) {
	h := newConsoleHarness(t)
	alice, bob := h.signIn("alice"), h.signIn("bob")
	ws := h.call(alice, http.MethodPost, "/api/v1/workspaces", `{"name":"Acme"}`)
	if ws.code != http.StatusCreated {
		t.Fatalf("create workspace: %d %v", ws.code, ws.body)
	}
	base := "/api/v1/workspaces/" + ws.body["id"].(string)
	link, _ := h.call(alice, http.MethodPost, base+"/invites", `{}`).body["url"].(string)
	h.expect("bob joins", h.call(bob, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+link[strings.Index(link, "#")+1:]+`"}`), http.StatusOK)
	ids := map[string]int64{}
	for _, x := range h.call(alice, http.MethodGet, base, "").body["members"].([]any) {
		m := x.(map[string]any)
		ids[m["name"].(string)] = int64(m["id"].(float64))
	}
	aliceID, bobID := ids["alice"], ids["bob"]

	eng := h.id("group", h.call(alice, http.MethodPost, base+"/groups", `{"name":"eng"}`))
	h.expect("a member makes a group", h.call(bob, http.MethodPost, base+"/groups", `{"name":"x"}`), http.StatusForbidden)
	h.expect("add bob to eng", h.call(alice, http.MethodPut, fmt.Sprintf("%s/groups/%d/members/%d", base, eng, bobID), ""), http.StatusNoContent)

	github := h.id("workspace connection", h.call(alice, http.MethodPost, base+"/connections",
		`{"name":"github","endpoint_url":"https://api.example.com/mcp","scope":"workspace"}`))
	h.expect("a member adds a workspace connection", h.call(bob, http.MethodPost, base+"/connections",
		`{"name":"x","endpoint_url":"https://x.example.com/mcp","scope":"workspace"}`), http.StatusForbidden)
	mine := h.id("personal connection", h.call(bob, http.MethodPost, base+"/connections", `{"name":"mine","endpoint_url":"https://mine.example.com/mcp"}`))
	for _, bad := range []string{"http://api.example.com/mcp", "https://10.0.0.5/mcp", "https://localhost/mcp"} {
		h.expect("endpoint "+bad, h.call(alice, http.MethodPost, base+"/connections", `{"name":"bad","endpoint_url":"`+bad+`"}`), http.StatusBadRequest)
	}

	gw := h.id("shared gateway", h.call(alice, http.MethodPost, base+"/gateways", `{"name":"Engineering","kind":"shared"}`))
	h.expect("a member makes a shared gateway", h.call(bob, http.MethodPost, base+"/gateways", `{"name":"x","kind":"shared"}`), http.StatusForbidden)
	h.expect("select github", h.call(alice, http.MethodPut, fmt.Sprintf("%s/gateways/%d/connections/%d", base, gw, github), ""), http.StatusNoContent)
	h.expect("a personal connection in a shared gateway", h.call(alice, http.MethodPut, fmt.Sprintf("%s/gateways/%d/connections/%d", base, gw, mine), ""), http.StatusBadRequest)

	expectPreview := func(step, tool, reason string, allowed bool) {
		t.Helper()
		r := h.call(bob, http.MethodPost, base+"/access-preview", fmt.Sprintf(`{"gateway_id":%d,"connection_id":%d,"tool":%q}`, gw, github, tool))
		if r.code != http.StatusOK || r.body["reason"] != reason || r.body["allowed"] != allowed {
			t.Errorf("%s: preview %d %v, want reason %s, allowed %v", step, r.code, r.body, reason, allowed)
		}
	}
	expectPreview("selected, no grants", "search", "no_gateway_access", false)
	h.id("eng may use the gateway", h.call(alice, http.MethodPost, base+"/grants", fmt.Sprintf(`{"group_id":%d,"gateway_id":%d}`, eng, gw)))
	expectPreview("gateway access only", "search", "no_connection_grant", false)
	h.id("bob may search github", h.call(alice, http.MethodPost, base+"/grants", fmt.Sprintf(`{"principal_id":%d,"connection_id":%d,"tool":"search"}`, bobID, github)))
	expectPreview("tool grant", "search", "allowed", true)
	expectPreview("another tool", "delete_repo", "no_connection_grant", false)
	deny := h.id("deny eng search", h.call(alice, http.MethodPost, base+"/grants",
		fmt.Sprintf(`{"effect":"deny","group_id":%d,"connection_id":%d,"tool":"search"}`, eng, github)))
	expectPreview("a group deny wins", "search", "explicit_deny", false)
	h.expect("remove the deny", h.call(alice, http.MethodDelete, fmt.Sprintf("%s/grants/%d", base, deny), ""), http.StatusNoContent)
	expectPreview("deny removed", "search", "allowed", true)

	h.expect("a grant without a subject", h.call(alice, http.MethodPost, base+"/grants", fmt.Sprintf(`{"gateway_id":%d}`, gw)), http.StatusBadRequest)
	h.expect("a member grants himself", h.call(bob, http.MethodPost, base+"/grants", fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, bobID, github)), http.StatusForbidden)
	h.expect("a member previews someone else", h.call(bob, http.MethodPost, base+"/access-preview",
		fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d,"connection_id":%d,"tool":"search"}`, aliceID, gw, github)), http.StatusForbidden)

	asBob := h.call(bob, http.MethodGet, base+"/access", "")
	if conns, _ := asBob.body["connections"].([]any); asBob.body["grants"] != nil || len(conns) != 2 {
		t.Errorf("a member sees workspace connections and their own, no grants: %v", asBob.body)
	}
	// An owner gets a grants list even when it is empty, so the console can
	// show the form for the first rule.
	ws2 := h.call(alice, http.MethodPost, "/api/v1/workspaces", `{"name":"Empty"}`)
	if g, ok := h.call(alice, http.MethodGet, "/api/v1/workspaces/"+ws2.body["id"].(string)+"/access", "").body["grants"].([]any); !ok || len(g) != 0 {
		t.Errorf("an owner with no rules should get grants: [], got %v (ok=%v)", g, ok)
	}
	if grants, _ := h.call(alice, http.MethodGet, base+"/access", "").body["grants"].([]any); len(grants) != 2 {
		t.Errorf("the owner sees all grants: %v", grants)
	}
}

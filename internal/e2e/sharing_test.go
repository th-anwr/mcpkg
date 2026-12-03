package e2e

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
)

// signInAs is signIn for an account whose provider verified an email address.
func (h *consoleHarness) signInAs(name, email string) string {
	h.t.Helper()
	ctx := context.Background()
	acct, err := h.store.UpsertAccount(ctx, authn.Identity{IDP: "github", Subject: name, Name: name, Email: email})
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

// TestSimpleSharing covers ADR-0007: the default gateway, sharing by email
// with a tool list, accepting or declining, the daily call limit, and leaving.
func TestSimpleSharing(t *testing.T) {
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
	gw := gateway.New(db, key, egress.Client(egress.Options{AllowLoopback: true, RootCAs: pool}), nil)
	h.api.ListTools = gw.ToolInfos
	mux := http.NewServeMux()
	mux.Handle("/mcp/{gateway}", gw.Handler())
	gwSrv := httptest.NewServer(mux)
	defer gwSrv.Close()

	alice := h.signInAs("alice", "alice@example.com")
	bob := h.signInAs("bob", "bob@example.com")
	mallory := h.signInAs("mallory", "mallory@example.com")
	dave := h.signInAs("dave", "dave@example.com")
	noEmail := h.signIn("carol")

	// A new workspace has its default gateway, and its URL is on top.
	ws := h.call(alice, http.MethodPost, "/api/v1/workspaces", `{"name":"Acme"}`)
	if ws.code != http.StatusCreated {
		t.Fatalf("create workspace: %d %v", ws.code, ws.body)
	}
	base := "/api/v1/workspaces/" + ws.body["id"].(string)
	view := h.call(alice, http.MethodGet, base, "")
	gwView, _ := view.body["gateway"].(map[string]any)
	gwURL, _ := gwView["url"].(string)
	gwID := int64(gwView["id"].(float64))
	if !strings.HasPrefix(gwURL, "https://mcpkg.test/mcp/gw_") {
		t.Fatalf("default gateway: %v", view.body)
	}
	endpoint := gwSrv.URL + gwURL[strings.Index(gwURL, "/mcp/"):]

	// A workspace connection added through the API joins the default gateway.
	github := h.id("workspace connection", h.call(alice, http.MethodPost, base+"/connections",
		`{"name":"github","endpoint_url":"https://api.example.com/mcp","scope":"workspace"}`))
	personal := h.id("personal connection", h.call(alice, http.MethodPost, base+"/connections", `{"name":"mine","endpoint_url":"https://mine.example.com/mcp"}`))
	inDefault := map[int64]bool{}
	for _, x := range h.call(alice, http.MethodGet, base+"/access", "").body["gateways"].([]any) {
		g := x.(map[string]any)
		if int64(g["id"].(float64)) == gwID {
			for _, c := range g["connections"].([]any) {
				inDefault[int64(c.(float64))] = true
			}
		}
	}
	if !inDefault[github] || inDefault[personal] {
		t.Errorf("default gateway connections: %v (github %d, personal %d)", inDefault, github, personal)
	}

	// The API refuses loopback endpoints, so the test inserts the upstream
	// connection itself, then puts it in the gateway.
	var wsID, aliceID int64
	if err := db.QueryRowContext(ctx, `SELECT w.id, p.id FROM workspaces w JOIN principals p ON p.workspace_id = w.id AND p.role = 'owner'
		WHERE w.public_id = $1`, ws.body["id"]).Scan(&wsID, &aliceID); err != nil {
		t.Fatal(err)
	}
	var conn int64
	if err := db.QueryRowContext(ctx, `INSERT INTO connections (workspace_id, owner_id, scope, name, endpoint_url, custody_mode)
		VALUES ($1, $2, 'workspace', 'fake', $3, 'managed') RETURNING id`, wsID, aliceID, upstream.srv.URL).Scan(&conn); err != nil {
		t.Fatal(err)
	}
	h.expect("not ready yet", h.call(alice, http.MethodGet, fmt.Sprintf("%s/connections/%d/tools", base, conn), ""), http.StatusConflict)
	h.expect("add to gateway", h.call(alice, http.MethodPut, fmt.Sprintf("%s/gateways/%d/connections/%d", base, gwID, conn), ""), http.StatusNoContent)
	h.expect("credential", h.call(alice, http.MethodPut, fmt.Sprintf("%s/connections/%d/credential", base, conn), `{"kind":"bearer","value":"upstream-secret"}`), http.StatusNoContent)

	// The tool picker lists the server's tools.
	tools := h.call(alice, http.MethodGet, fmt.Sprintf("%s/connections/%d/tools", base, conn), "")
	if list, _ := tools.body["tools"].([]any); tools.code != http.StatusOK || len(list) != 2 {
		t.Fatalf("tools: %d %v", tools.code, tools.body)
	}

	// The owner uses every tool without a rule.
	aliceTok, _ := h.call(alice, http.MethodPost, fmt.Sprintf("%s/gateways/%d/tokens", base, gwID), `{"name":"claude"}`).body["token"].(string)
	connect := func(token string) *mcp.ClientSession {
		t.Helper()
		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
		sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: gwBearer{token, http.DefaultTransport}}}, nil)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(func() { _ = sess.Close() })
		return sess
	}
	toolNames := func(sess *mcp.ClientSession) string {
		t.Helper()
		list, err := sess.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, x := range list.Tools {
			names = append(names, x.Name)
		}
		return strings.Join(names, ",")
	}
	search, deleteRepo := fmt.Sprintf("c%d__search", conn), fmt.Sprintf("c%d__delete_repo", conn)
	if got := toolNames(connect(aliceTok)); got != search+","+deleteRepo && got != deleteRepo+","+search {
		t.Errorf("the owner should see every tool: %s", got)
	}

	// Sharing: checks first.
	share := func(who, body string) resp { return h.call(who, http.MethodPost, base+"/shares", body) }
	h.expect("bad email", share(alice, fmt.Sprintf(`{"email":"bob","tools":[{"connection_id":%d,"tool":"search"}]}`, conn)), http.StatusBadRequest)
	h.expect("no tools", share(alice, `{"email":"bob@example.com","tools":[]}`), http.StatusBadRequest)
	h.expect("a server outside the gateway", share(alice, fmt.Sprintf(`{"email":"bob@example.com","tools":[{"connection_id":%d,"tool":""}]}`, personal)), http.StatusBadRequest)
	h.expect("a non-member shares", share(bob, fmt.Sprintf(`{"email":"x@example.com","tools":[{"connection_id":%d,"tool":""}]}`, conn)), http.StatusNotFound)

	invited := share(alice, fmt.Sprintf(`{"email":"Bob@Example.com","tools":[{"connection_id":%d,"tool":"search"}],"daily_limit":2}`, conn))
	link, _ := invited.body["url"].(string)
	if invited.code != http.StatusCreated || invited.body["status"] != "invited" || !strings.Contains(link, "/invite#") {
		t.Fatalf("share with bob: %d %v", invited.code, invited.body)
	}
	token := link[strings.Index(link, "#")+1:]
	h.expect("another address can't use the link", h.call(mallory, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+token+`"}`), http.StatusForbidden)
	h.expect("no verified address can't use the link", h.call(noEmail, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+token+`"}`), http.StatusForbidden)
	if list, _ := h.call(mallory, http.MethodGet, "/api/v1/invites", "").body["invites"].([]any); len(list) != 0 {
		t.Errorf("mallory sees bob's invitation: %v", list)
	}

	// Bob sees the invitation in his console and accepts it there.
	mine := h.call(bob, http.MethodGet, "/api/v1/invites", "")
	list, _ := mine.body["invites"].([]any)
	if len(list) != 1 {
		t.Fatalf("bob's invitations: %v", mine.body)
	}
	inv := list[0].(map[string]any)
	if inv["workspace"] != "Acme" || inv["from"] != "alice" || inv["daily_limit"] != float64(2) || !strings.Contains(fmt.Sprint(inv["tools"]), "search") {
		t.Errorf("invitation: %v", inv)
	}
	invID := int64(inv["id"].(float64))
	h.expect("mallory accepts bob's invitation by id", h.call(mallory, http.MethodPost, fmt.Sprintf("/api/v1/invites/%d/accept", invID), `{}`), http.StatusNotFound)
	h.expect("bob accepts", h.call(bob, http.MethodPost, fmt.Sprintf("/api/v1/invites/%d/accept", invID), `{}`), http.StatusOK)
	h.expect("the link is used up", h.call(bob, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+token+`"}`), http.StatusGone)

	shared := h.call(bob, http.MethodGet, "/api/v1/shared", "")
	sl, _ := shared.body["shared"].([]any)
	if len(sl) != 1 {
		t.Fatalf("shared with bob: %v", shared.body)
	}
	if s := sl[0].(map[string]any); s["gateway_url"] != gwURL || s["daily_limit"] != float64(2) || s["owner"] != "alice" || !strings.Contains(fmt.Sprint(s["tools"]), "search") {
		t.Errorf("shared with bob: %v", s)
	}

	// Bob connects with the same URL and sees only the shared tool.
	tok := h.call(bob, http.MethodPost, fmt.Sprintf("%s/gateways/%d/tokens", base, gwID), `{"name":"claude"}`)
	bobTok, _ := tok.body["token"].(string)
	if tok.code != http.StatusCreated {
		t.Fatalf("bob's token: %d %v", tok.code, tok.body)
	}
	sess := connect(bobTok)
	if got := toolNames(sess); got != search {
		t.Errorf("bob should see only %s: %s", search, got)
	}
	h.expect("bob can't list a server's tools", h.call(bob, http.MethodGet, fmt.Sprintf("%s/connections/%d/tools", base, conn), ""), http.StatusForbidden)
	h.expect("bob can't share", share(bob, fmt.Sprintf(`{"email":"x@example.com","tools":[{"connection_id":%d,"tool":""}]}`, conn)), http.StatusForbidden)

	// The daily limit: two calls, then a clear refusal that isn't sent upstream.
	callSearch := func() *mcp.CallToolResult {
		t.Helper()
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: search, Arguments: map[string]any{"query": "x"}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	for i := 0; i < 2; i++ {
		if res := callSearch(); res.IsError {
			t.Fatalf("call %d: %+v", i+1, res.Content)
		}
	}
	before := upstream.calls.Load()
	res := callSearch()
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "Daily limit of 2 calls") || upstream.calls.Load() != before {
		t.Errorf("third call should stop at the limit: %+v", res.Content)
	}
	var decision string
	if err := db.QueryRowContext(ctx, `SELECT decision FROM invocations WHERE workspace_id = $1 AND state = 'denied' ORDER BY id DESC LIMIT 1`, wsID).Scan(&decision); err != nil || decision != "daily_limit_reached" {
		t.Errorf("ledger decision: %q %v", decision, err)
	}
	var bobID int64
	if err := db.QueryRowContext(ctx, `SELECT p.id FROM principals p JOIN accounts a ON a.id = p.account_id WHERE p.workspace_id = $1 AND a.subject = 'bob'`, wsID).Scan(&bobID); err != nil {
		t.Fatal(err)
	}
	preview := h.call(alice, http.MethodPost, base+"/access-preview", fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d,"connection_id":%d,"tool":"search"}`, bobID, gwID, conn))
	if preview.body["reason"] != "daily_limit_reached" {
		t.Errorf("preview at the limit: %v", preview.body)
	}
	h.expect("bob can't lift his limit", h.call(bob, http.MethodPatch, fmt.Sprintf("%s/members/%d", base, bobID), `{"daily_call_limit":null}`), http.StatusForbidden)
	h.expect("lift the limit", h.call(alice, http.MethodPatch, fmt.Sprintf("%s/members/%d", base, bobID), `{"daily_call_limit":null}`), http.StatusOK)
	if res := callSearch(); res.IsError {
		t.Errorf("call after the limit was lifted: %+v", res.Content)
	}

	// Sharing again with a member changes their tools at once. Without
	// expires_in_days, their access ends when it did.
	bobEnds := func() any {
		for _, x := range h.call(alice, http.MethodGet, base, "").body["members"].([]any) {
			if m := x.(map[string]any); m["name"] == "bob" {
				if tl, _ := m["tools"].([]any); len(tl) > 0 {
					return tl[0].(map[string]any)["expires_at"]
				}
			}
		}
		return nil
	}
	updated := share(alice, fmt.Sprintf(`{"principal_id":%d,"tools":[{"connection_id":%d,"tool":"search"}],"expires_in_days":30}`, bobID, conn))
	if updated.code != http.StatusOK || updated.body["status"] != "updated" {
		t.Fatalf("share with a member: %d %v", updated.code, updated.body)
	}
	ends := bobEnds()
	if ends == nil {
		t.Fatal("bob's access should end in 30 days")
	}
	updated = share(alice, fmt.Sprintf(`{"principal_id":%d,"tools":[{"connection_id":%d,"tool":""},{"connection_id":%d,"tool":"search"}]}`, bobID, conn, conn))
	if updated.code != http.StatusOK || updated.body["status"] != "updated" {
		t.Fatalf("share with a member again: %d %v", updated.code, updated.body)
	}
	if got := bobEnds(); got != ends {
		t.Errorf("bob's access should still end at %v, not %v", ends, got)
	}
	if got := toolNames(connect(bobTok)); !strings.Contains(got, deleteRepo) {
		t.Errorf("bob should now see every tool: %s", got)
	}
	h.expect("the owner already has everything", share(alice, fmt.Sprintf(`{"email":"alice@example.com","tools":[{"connection_id":%d,"tool":""}]}`, conn)), http.StatusConflict)

	// The People view: you, tools and today's calls.
	view = h.call(alice, http.MethodGet, base, "")
	for _, x := range view.body["members"].([]any) {
		m := x.(map[string]any)
		switch m["name"] {
		case "alice":
			if m["you"] != true {
				t.Errorf("alice should be you: %v", m)
			}
		case "bob":
			if m["calls_today"] != float64(3) || m["daily_call_limit"] != nil || !strings.Contains(fmt.Sprint(m["tools"]), "tool:]") {
				t.Errorf("bob in the people view: %v", m)
			}
		}
	}

	// Declining frees the seat; cancelling removes the invitation.
	h.expect("share with dave", share(alice, fmt.Sprintf(`{"email":"dave@example.com","tools":[{"connection_id":%d,"tool":"search"}],"expires_in_days":7}`, conn)), http.StatusCreated)
	dl, _ := h.call(dave, http.MethodGet, "/api/v1/invites", "").body["invites"].([]any)
	if len(dl) != 1 {
		t.Fatalf("dave's invitations: %v", dl)
	}
	daveInv := int64(dl[0].(map[string]any)["id"].(float64))
	h.expect("dave declines", h.call(dave, http.MethodPost, fmt.Sprintf("/api/v1/invites/%d/decline", daveInv), `{}`), http.StatusNoContent)
	h.expect("declined is final", h.call(dave, http.MethodPost, fmt.Sprintf("/api/v1/invites/%d/accept", daveInv), `{}`), http.StatusGone)
	if open, _ := h.call(alice, http.MethodGet, base, "").body["invites"].([]any); len(open) != 0 {
		t.Errorf("a declined invitation is still open: %v", open)
	}
	again := share(alice, fmt.Sprintf(`{"email":"dave@example.com","tools":[{"connection_id":%d,"tool":"search"}]}`, conn))
	h.expect("cancel", h.call(alice, http.MethodDelete, fmt.Sprintf("%s/invites/%d", base, int64(again.body["id"].(float64))), ""), http.StatusNoContent)
	if dl, _ := h.call(dave, http.MethodGet, "/api/v1/invites", "").body["invites"].([]any); len(dl) != 0 {
		t.Errorf("a cancelled invitation is still shown: %v", dl)
	}

	// Leaving ends access at once; the owner can't leave or be removed.
	h.expect("the owner can't leave", h.call(alice, http.MethodPost, base+"/leave", `{}`), http.StatusConflict)
	h.expect("the owner can't remove herself", h.call(alice, http.MethodDelete, fmt.Sprintf("%s/members/%d", base, aliceID), ""), http.StatusBadRequest)
	h.expect("bob can't remove the owner", h.call(bob, http.MethodDelete, fmt.Sprintf("%s/members/%d", base, aliceID), ""), http.StatusForbidden)
	h.expect("bob leaves", h.call(bob, http.MethodPost, base+"/leave", `{}`), http.StatusNoContent)
	if sl, _ := h.call(bob, http.MethodGet, "/api/v1/shared", "").body["shared"].([]any); len(sl) != 0 {
		t.Errorf("bob still sees the workspace: %v", sl)
	}
	h.expect("bob is out", h.call(bob, http.MethodGet, base, ""), http.StatusNotFound)
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	if s, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: gwBearer{bobTok, http.DefaultTransport}}}, nil); err == nil {
		if _, err := s.ListTools(ctx, nil); err == nil {
			t.Error("bob's token still works after he left")
		}
		_ = s.Close()
	}

	// Removing someone works the same way.
	back := share(alice, fmt.Sprintf(`{"email":"bob@example.com","tools":[{"connection_id":%d,"tool":"search"}]}`, conn))
	h.expect("bob comes back", h.call(bob, http.MethodPost, fmt.Sprintf("/api/v1/invites/%d/accept", int64(back.body["id"].(float64))), `{}`), http.StatusOK)
	h.expect("remove bob", h.call(alice, http.MethodDelete, fmt.Sprintf("%s/members/%d", base, bobID), ""), http.StatusNoContent)
	h.expect("bob is out again", h.call(bob, http.MethodGet, base, ""), http.StatusNotFound)
}

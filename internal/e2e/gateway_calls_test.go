package e2e

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
)

// mcpUpstream is a remote MCP server with two tools that requires
// "Authorization: Bearer upstream-secret".
type mcpUpstream struct {
	srv   *httptest.Server
	calls atomic.Int32
	mu    sync.Mutex
	auths []string
}

func newMCPUpstream(t *testing.T) *mcpUpstream {
	f := &mcpUpstream{}
	up := mcp.NewServer(&mcp.Implementation{Name: "fake-upstream", Version: "1"}, nil)
	schema := json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}}}`)
	for _, name := range []string{"search", "delete_repo"} {
		up.AddTool(&mcp.Tool{Name: name, Description: name + " things", InputSchema: schema},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				f.calls.Add(1)
				var in struct {
					Query string `json:"query"`
				}
				_ = json.Unmarshal(req.Params.Arguments, &in)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: name + ": " + in.Query}}}, nil
			})
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return up }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer upstream-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

type gwBearer struct {
	token string
	base  http.RoundTripper
}

func (b gwBearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

func TestGatewayEndToEnd(t *testing.T) {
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
	mux := http.NewServeMux()
	mux.Handle("/mcp/{gateway}", gw.Handler())
	gwSrv := httptest.NewServer(mux)
	defer gwSrv.Close()

	// Workspace with alice (owner) and bob (member).
	alice, bob := h.signIn("alice"), h.signIn("bob")
	ws := h.call(alice, http.MethodPost, "/api/v1/workspaces", `{"name":"Acme"}`)
	if ws.code != http.StatusCreated {
		t.Fatalf("create workspace: %d %v", ws.code, ws.body)
	}
	base := "/api/v1/workspaces/" + ws.body["id"].(string)
	link, _ := h.call(alice, http.MethodPost, base+"/invites", `{}`).body["url"].(string)
	h.expect("bob joins", h.call(bob, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+link[strings.Index(link, "#")+1:]+`"}`), http.StatusOK)
	var wsID, aliceID, bobID int64
	if err := db.QueryRowContext(ctx, `SELECT w.id, (SELECT p.id FROM principals p JOIN accounts a ON a.id = p.account_id WHERE p.workspace_id = w.id AND a.subject = 'alice'),
		(SELECT p.id FROM principals p JOIN accounts a ON a.id = p.account_id WHERE p.workspace_id = w.id AND a.subject = 'bob')
		FROM workspaces w WHERE w.public_id = $1`, ws.body["id"]).Scan(&wsID, &aliceID, &bobID); err != nil {
		t.Fatal(err)
	}

	// The API refuses loopback endpoints, so the test inserts the connection itself.
	var conn int64
	if err := db.QueryRowContext(ctx, `INSERT INTO connections (workspace_id, owner_id, scope, name, endpoint_url, custody_mode)
		VALUES ($1, $2, 'workspace', 'fake', $3, 'managed') RETURNING id`, wsID, aliceID, upstream.srv.URL).Scan(&conn); err != nil {
		t.Fatal(err)
	}
	h.expect("bob can't set the credential", h.call(bob, http.MethodPut, fmt.Sprintf("%s/connections/%d/credential", base, conn), `{"value":"x"}`), http.StatusForbidden)
	h.expect("alice sets the credential", h.call(alice, http.MethodPut, fmt.Sprintf("%s/connections/%d/credential", base, conn), `{"kind":"bearer","value":"upstream-secret"}`), http.StatusNoContent)
	var stored []byte
	if err := db.QueryRowContext(ctx, `SELECT ciphertext FROM connection_credentials WHERE connection_id = $1`, conn).Scan(&stored); err != nil || strings.Contains(string(stored), "upstream-secret") {
		t.Fatalf("credential stored in plaintext or missing: %v", err)
	}

	gwID := h.id("gateway", h.call(alice, http.MethodPost, base+"/gateways", `{"name":"Engineering","kind":"shared"}`))
	h.expect("select", h.call(alice, http.MethodPut, fmt.Sprintf("%s/gateways/%d/connections/%d", base, gwID, conn), ""), http.StatusNoContent)
	h.expect("bob's token before any grant", h.call(bob, http.MethodPost, fmt.Sprintf("%s/gateways/%d/tokens", base, gwID), `{"name":"claude"}`), http.StatusForbidden)
	h.id("bob may enter", h.call(alice, http.MethodPost, base+"/grants", fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, bobID, gwID)))
	searchGrant := h.id("bob may search", h.call(alice, http.MethodPost, base+"/grants", fmt.Sprintf(`{"principal_id":%d,"connection_id":%d,"tool":"search"}`, bobID, conn)))
	tok := h.call(bob, http.MethodPost, fmt.Sprintf("%s/gateways/%d/tokens", base, gwID), `{"name":"claude"}`)
	token, _ := tok.body["token"].(string)
	gwURL, _ := tok.body["url"].(string)
	if tok.code != http.StatusCreated || !strings.HasPrefix(token, "mcpkg_gw_") || !strings.Contains(gwURL, "/mcp/gw_") {
		t.Fatalf("token: %d %v", tok.code, tok.body)
	}
	endpoint := gwSrv.URL + gwURL[strings.Index(gwURL, "/mcp/"):]

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: gwBearer{token, http.DefaultTransport}}}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer sess.Close()
	list, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("c%d__search", conn)
	if len(list.Tools) != 1 || list.Tools[0].Name != want || !strings.HasPrefix(list.Tools[0].Description, "[fake] ") {
		t.Fatalf("bob should see only %s: %+v", want, list.Tools)
	}
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: want, Arguments: map[string]any{"query": "mcp"}})
	if err != nil || res.IsError || len(res.Content) != 1 || res.Content[0].(*mcp.TextContent).Text != "search: mcp" {
		t.Fatalf("call: %+v %v", res, err)
	}
	// Discovery mode (ADR-0006): only search_tools and call_tool are listed,
	// and calls still go through the same broker.
	h.expect("bob can't change a shared gateway", h.call(bob, http.MethodPatch, fmt.Sprintf("%s/gateways/%d", base, gwID), `{"tool_mode":"discovery"}`), http.StatusForbidden)
	h.expect("discovery mode", h.call(alice, http.MethodPatch, fmt.Sprintf("%s/gateways/%d", base, gwID), `{"tool_mode":"discovery"}`), http.StatusOK)
	dl, err := sess.ListTools(ctx, nil)
	if err != nil || len(dl.Tools) != 2 {
		t.Fatalf("discovery tools: %+v %v", dl, err)
	}
	if names := dl.Tools[0].Name + "," + dl.Tools[1].Name; names != "call_tool,search_tools" && names != "search_tools,call_tool" {
		t.Fatalf("discovery tools: %s", names)
	}
	found, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "search_tools", Arguments: map[string]any{"query": "search"}})
	if err != nil || !strings.Contains(found.Content[0].(*mcp.TextContent).Text, want) || strings.Contains(found.Content[0].(*mcp.TextContent).Text, "delete_repo") {
		t.Fatalf("search_tools: %+v %v", found, err)
	}
	viaCall, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "call_tool", Arguments: map[string]any{"name": want, "arguments": map[string]any{"query": "deep"}}})
	if err != nil || viaCall.IsError || viaCall.Content[0].(*mcp.TextContent).Text != "search: deep" {
		t.Fatalf("call_tool: %+v %v", viaCall, err)
	}
	hidden, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "call_tool", Arguments: map[string]any{"name": fmt.Sprintf("c%d__delete_repo", conn)}})
	if err != nil || !hidden.IsError {
		t.Errorf("call_tool reached a tool bob may not use: %+v %v", hidden, err)
	}
	h.expect("direct mode", h.call(alice, http.MethodPatch, fmt.Sprintf("%s/gateways/%d", base, gwID), `{"tool_mode":"direct"}`), http.StatusOK)

	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: fmt.Sprintf("c%d__delete_repo", conn), Arguments: map[string]any{}}); err == nil {
		t.Error("a tool bob may not use was callable")
	}
	upstream.mu.Lock()
	for _, a := range upstream.auths {
		if strings.Contains(a, "mcpkg_gw_") || (a != "Bearer upstream-secret") {
			t.Errorf("upstream saw Authorization %q", a)
		}
	}
	upstream.mu.Unlock()

	// Revoking the tool grant hides the tool and stops calls (G04).
	h.expect("revoke", h.call(alice, http.MethodDelete, fmt.Sprintf("%s/grants/%d", base, searchGrant), ""), http.StatusNoContent)
	before := upstream.calls.Load()
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: want, Arguments: map[string]any{"query": "again"}}); err == nil {
		t.Error("call worked after the grant was revoked")
	}
	if upstream.calls.Load() != before {
		t.Error("the upstream server was called after the grant was revoked")
	}

	// The ledger has the call, and usage reports it.
	var state string
	var est, reqBytes int
	if err := db.QueryRowContext(ctx, `SELECT state, est_tokens, request_bytes FROM invocations WHERE workspace_id = $1 AND tool_name = 'search' ORDER BY id LIMIT 1`, wsID).
		Scan(&state, &est, &reqBytes); err != nil || state != "succeeded" || est <= 0 || reqBytes <= 0 {
		t.Errorf("ledger: %s est=%d req=%d err=%v", state, est, reqBytes, err)
	}
	usage := h.call(bob, http.MethodGet, base+"/usage?days=1", "")
	if rows, _ := usage.body["rows"].([]any); usage.code != http.StatusOK || len(rows) != 1 || rows[0].(map[string]any)["calls"] != float64(2) {
		t.Errorf("usage: %d %v", usage.code, usage.body)
	}

	// Tokens: unknown, other gateway's, and a lapsed plan.
	post := func(tok string) int {
		t.Helper()
		r, _ := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post(""); code != http.StatusUnauthorized {
		t.Errorf("no token: %d", code)
	}
	if code := post("mcpkg_gw_unknown"); code != http.StatusUnauthorized {
		t.Errorf("unknown token: %d", code)
	}
	mineGW := h.id("alice's personal gateway", h.call(alice, http.MethodPost, base+"/gateways", `{"name":"Mine","kind":"personal"}`))
	aliceTok, _ := h.call(alice, http.MethodPost, fmt.Sprintf("%s/gateways/%d/tokens", base, mineGW), `{"name":"x"}`).body["token"].(string)
	if code := post(aliceTok); code != http.StatusForbidden {
		t.Errorf("another gateway's token: %d, want 403", code)
	}
	if _, err := db.ExecContext(ctx, `UPDATE workspaces SET trial_ends_at = now() - interval '1 day' WHERE id = $1`, wsID); err != nil {
		t.Fatal(err)
	}
	if code := post(token); code != http.StatusPaymentRequired {
		t.Errorf("lapsed plan: %d, want 402", code)
	}
}

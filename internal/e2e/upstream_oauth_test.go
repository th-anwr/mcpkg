package e2e

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
	"github.com/mcpkg/mcpkg/internal/upstream/oauthtest"
)

// TestUpstreamOAuth signs a workspace in to a remote MCP server with OAuth
// (ADR-0008), calls it through the gateway, refreshes the token, asks for a
// new sign-in once the server revokes it, and uses a client the owner pasted.
func TestUpstreamOAuth(t *testing.T) {
	h := newConsoleHarness(t)
	db := h.store.DB
	ctx := context.Background()
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	key, err := custody.NewServerKey(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	fake := oauthtest.New(t)
	hc := egress.Client(egress.Options{AllowLoopback: true, RootCAs: fake.Pool}) // httptest servers share one certificate
	h.api.Custody, h.api.HTTP = key, hc
	pages := http.NewServeMux()
	h.api.UpstreamRoutes(pages)
	gw := gateway.New(db, key, hc, nil)
	mux := http.NewServeMux()
	mux.Handle("/mcp/{gateway}", gw.Handler())
	gwSrv := httptest.NewServer(mux)
	defer gwSrv.Close()

	alice, bob := h.signIn("alice"), h.signIn("bob")
	ws := h.call(alice, http.MethodPost, "/api/v1/workspaces", `{"name":"Acme"}`)
	if ws.code != http.StatusCreated {
		t.Fatalf("create workspace: %d %v", ws.code, ws.body)
	}
	wsPublic := ws.body["id"].(string)
	base := "/api/v1/workspaces/" + wsPublic
	link, _ := h.call(alice, http.MethodPost, base+"/invites", `{}`).body["url"].(string)
	h.expect("bob joins", h.call(bob, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+link[strings.Index(link, "#")+1:]+`"}`), http.StatusOK)
	var wsID, aliceID, gwID int64
	if err := db.QueryRowContext(ctx, `SELECT w.id, (SELECT p.id FROM principals p JOIN accounts a ON a.id = p.account_id WHERE p.workspace_id = w.id AND a.subject = 'alice'),
		(SELECT g.id FROM gateways g WHERE g.workspace_id = w.id AND g.is_default)
		FROM workspaces w WHERE w.public_id = $1`, wsPublic).Scan(&wsID, &aliceID, &gwID); err != nil {
		t.Fatal(err)
	}
	// The API refuses loopback endpoints, so the test inserts connections itself.
	addServer := func(name, endpoint string) int64 {
		var id int64
		if err := db.QueryRowContext(ctx, `INSERT INTO connections (workspace_id, owner_id, scope, name, endpoint_url, custody_mode)
			VALUES ($1, $2, 'workspace', $3, $4, 'managed') RETURNING id`, wsID, aliceID, name, endpoint).Scan(&id); err != nil {
			t.Fatal(err)
		}
		h.expect("add "+name+" to the gateway", h.call(alice, http.MethodPut, fmt.Sprintf("%s/gateways/%d/connections/%d", base, gwID, id), ""), http.StatusNoContent)
		return id
	}
	conn := addServer("tracker", fake.URL+"/mcp")
	oauth := fmt.Sprintf("%s/connections/%d/oauth", base, conn)

	// Only those who manage the server may sign it in.
	h.expect("bob can't probe", h.call(bob, http.MethodGet, oauth, ""), http.StatusForbidden)
	h.expect("bob can't start", h.call(bob, http.MethodPost, oauth+"/start", `{}`), http.StatusForbidden)
	probe := h.call(alice, http.MethodGet, oauth, "")
	if probe.code != http.StatusOK || probe.body["oauth"] != true || probe.body["issuer"] != fake.URL+"/as" || probe.body["registration"] != "registered" {
		t.Fatalf("probe: %d %v", probe.code, probe.body)
	}

	browser := *hc
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	authorize := func(path, body string) string { return authorizeAt(t, h, alice, &browser, path, body, fake.URL) }
	callback := func(who, back string) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, back, nil)
		r.AddCookie(&http.Cookie{Name: authn.SessionCookie, Value: who})
		rec := httptest.NewRecorder()
		pages.ServeHTTP(rec, r)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("callback: %d", rec.Code)
		}
		return rec.Header().Get("Location")
	}
	connected := "/console?oauth=connected#" + wsPublic + "/connections"
	doc := httptest.NewRecorder()
	pages.ServeHTTP(doc, httptest.NewRequest(http.MethodGet, "https://mcpkg.test/oauth/upstream/client.json", nil))
	if doc.Code != http.StatusOK || !strings.Contains(doc.Body.String(), `"client_id":"https://mcpkg.test/oauth/upstream/client.json"`) {
		t.Errorf("client metadata document: %d %s", doc.Code, doc.Body.String())
	}
	status := func() (string, string) {
		var s, kind string
		if err := db.QueryRowContext(ctx, `SELECT cn.status, COALESCE(cc.kind, '') FROM connections cn
			LEFT JOIN connection_credentials cc ON cc.connection_id = cn.id WHERE cn.id = $1`, conn).Scan(&s, &kind); err != nil {
			t.Fatal(err)
		}
		return s, kind
	}

	// The first token ends within a minute, so the gateway refreshes it at
	// once; later ones last an hour.
	fake.SetExpiresIn(30)
	back := authorize(oauth, `{}`)
	if got := callback(bob, back); got != "/console?oauth_error=account" {
		t.Errorf("bob finished alice's sign-in: %q", got)
	}
	if got := callback(alice, back); got != connected {
		t.Fatalf("alice's sign-in: %q", got)
	}
	if got := callback(alice, back); got != "/console?oauth_error=expired" {
		t.Errorf("a sign-in worked twice: %q", got)
	}
	if s, kind := status(); s != "ready" || kind != "oauth" {
		t.Fatalf("after sign-in: %s %s", s, kind)
	}
	var sealed []byte
	if err := db.QueryRowContext(ctx, `SELECT ciphertext FROM connection_credentials WHERE connection_id = $1`, conn).Scan(&sealed); err != nil ||
		strings.Contains(string(sealed), "access-") || strings.Contains(string(sealed), "refresh-") {
		t.Fatalf("tokens stored in plaintext or missing: %v", err)
	}
	fake.SetExpiresIn(3600)

	tok := h.call(alice, http.MethodPost, fmt.Sprintf("%s/gateways/%d/tokens", base, gwID), `{"name":"claude"}`)
	token, _ := tok.body["token"].(string)
	gwURL, _ := tok.body["url"].(string)
	if tok.code != http.StatusCreated {
		t.Fatalf("token: %d %v", tok.code, tok.body)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: gwSrv.URL + gwURL[strings.Index(gwURL, "/mcp/"):],
		HTTPClient: &http.Client{Transport: gwBearer{token, http.DefaultTransport}}}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer sess.Close()
	whoami := fmt.Sprintf("c%d__whoami", conn)
	listed := func() bool {
		t.Helper()
		list, err := sess.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range list.Tools {
			if tool.Name == whoami {
				return true
			}
		}
		return false
	}
	call := func() (string, bool) {
		t.Helper()
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: whoami, Arguments: map[string]any{}})
		if err != nil {
			return err.Error(), true
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
	if !listed() {
		t.Fatal("whoami is not listed after sign-in")
	}
	if got, isErr := call(); isErr || got != "access-2" || fake.Refreshes() != 1 {
		t.Fatalf("call after the refresh: %q %v, %d refreshes", got, isErr, fake.Refreshes())
	}

	// A token the server stopped accepting early is refreshed once.
	fake.RevokeAccess()
	if got, isErr := call(); isErr || got != "access-3" || fake.Refreshes() != 2 {
		t.Fatalf("call after the server refused the token: %q %v, %d refreshes", got, isErr, fake.Refreshes())
	}
	for _, seen := range fake.Seen() {
		if strings.HasPrefix(seen, "mcpkg_gw_") {
			t.Fatal("the upstream server was sent the gateway token")
		}
	}

	// When the refresh token stops working too, only a new sign-in helps.
	if !listed() {
		t.Fatal("whoami is not listed")
	}
	fake.RevokeAll()
	if got, isErr := call(); !isErr || !strings.Contains(got, "sign in again") {
		t.Fatalf("call after the sign-in ended: %q %v", got, isErr)
	}
	if s, _ := status(); s != "reconnect_required" {
		t.Fatalf("status after the sign-in ended: %s", s)
	}
	var class string
	if err := db.QueryRowContext(ctx, `SELECT error_class FROM invocations WHERE connection_id = $1 ORDER BY id DESC LIMIT 1`, conn).Scan(&class); err != nil || class != "signin" {
		t.Errorf("ledger: %q %v", class, err)
	}
	if listed() {
		t.Error("whoami is still listed while its sign-in has ended")
	}
	access := h.call(alice, http.MethodGet, base+"/access", "")
	if cs, _ := access.body["connections"].([]any); len(cs) != 1 || cs[0].(map[string]any)["credential"] != "oauth" || cs[0].(map[string]any)["status"] != "reconnect_required" {
		t.Errorf("access list: %v", access.body["connections"])
	}

	// Declining at the server changes nothing; signing in again does.
	fake.Deny = true
	if got := callback(alice, authorize(oauth, `{}`)); got != "/console?oauth_error=denied#"+wsPublic+"/connections" {
		t.Errorf("declined sign-in: %q", got)
	}
	fake.Deny = false
	if got := callback(alice, authorize(oauth, `{}`)); got != connected {
		t.Fatalf("second sign-in: %q", got)
	}
	if got, isErr := call(); isErr || !strings.HasPrefix(got, "access-") {
		t.Fatalf("call after signing in again: %q %v", got, isErr)
	}

	// A server without registration needs a client the owner made; mcpkg
	// keeps it, sealed, for the next sign-in.
	manual := oauthtest.New(t)
	manual.NoRegistration = true
	conn2 := addServer("wiki", manual.URL+"/mcp")
	oauth2 := fmt.Sprintf("%s/connections/%d/oauth", base, conn2)
	if p := h.call(alice, http.MethodGet, oauth2, ""); p.body["registration"] != "manual" || p.body["has_client"] != false {
		t.Fatalf("probe: %v", p.body)
	}
	if r := h.call(alice, http.MethodPost, oauth2+"/start", `{}`); r.code != http.StatusOK || r.body["needs_client"] != true ||
		r.body["redirect_uri"] != "https://mcpkg.test/oauth/upstream/callback" {
		t.Fatalf("start without a client: %d %v", r.code, r.body)
	}
	manual.AddClient("pasted", "pw", "client_secret_basic", "https://mcpkg.test/oauth/upstream/callback")
	if got := callback(alice, authorizeAt(t, h, alice, &browser, oauth2, `{"client_id":"pasted","client_secret":"pw"}`, manual.URL)); got != connected {
		t.Fatalf("sign-in with a pasted client: %q", got)
	}
	if p := h.call(alice, http.MethodGet, oauth2, ""); p.body["has_client"] != true {
		t.Errorf("the pasted client was not kept: %v", p.body)
	}
	if got := callback(alice, authorizeAt(t, h, alice, &browser, oauth2, `{}`, manual.URL)); got != connected {
		t.Fatalf("sign-in again with the kept client: %q", got)
	}
}

// authorizeAt starts a sign-in and plays the browser at the fake
// authorization server at asURL. It returns where that server sends the
// browser back to.
func authorizeAt(t *testing.T, h *consoleHarness, who string, browser *http.Client, path, body, asURL string) string {
	t.Helper()
	r := h.call(who, http.MethodPost, path+"/start", body)
	u, _ := r.body["authorize_url"].(string)
	if r.code != http.StatusOK || !strings.HasPrefix(u, asURL+"/as/authorize?") {
		t.Fatalf("start: %d %v", r.code, r.body)
	}
	res, err := browser.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	back := res.Header.Get("Location")
	if !strings.HasPrefix(back, "https://mcpkg.test/oauth/upstream/callback?") {
		t.Fatalf("the authorization server sent the browser to %q", back)
	}
	return back
}

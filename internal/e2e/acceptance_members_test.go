//go:build acceptance

package e2e

// Gates for R4, R5 and R7 (per_member connections), owned by the reviewer.
// Each one fails on main until its issue is fixed: fix the code, not the gate.
// The reviewer removes the build tag once they pass, so they run in the go
// job.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/broker"
	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
)

// listUpstream is an MCP provider whose tool list depends on the bearer
// token: tools maps a token to the one tool it sees, and any other token sees
// fallback. It counts every JSON-RPC method per token.
type listUpstream struct {
	srv *httptest.Server
	mu  sync.Mutex
	got map[string]int
}

func newListUpstream(t *testing.T, tools map[string]string, fallback string) *listUpstream {
	t.Helper()
	u := &listUpstream{got: map[string]int{}}
	schema := json.RawMessage(`{"type":"object","properties":{}}`)
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		name := fallback
		if n, ok := tools[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]; ok {
			name = n
		}
		s := mcp.NewServer(&mcp.Implementation{Name: "list-upstream", Version: "1"}, nil)
		s.AddTool(&mcp.Tool{Name: name, Description: "the " + name + " tool", InputSchema: schema},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: name}}}, nil
			})
		return s
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	u.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var msg struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(body, &msg) == nil && msg.Method != "" {
			u.mu.Lock()
			u.got[msg.Method+" "+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]++
			u.mu.Unlock()
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// count returns how many requests for method carried the bearer token.
func (u *listUpstream) count(method, token string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.got[method+" "+token]
}

// newListGateway starts a gateway on the world's database that trusts the
// upstream, as newMemberGateway does, and also serves the console's share
// dialog (GET …/connections/{id}/tools) from it. It returns the gateway's base
// URL.
func newListGateway(t *testing.T, w *world, up *listUpstream) string {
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
	w.h.api.ListTools = g.ToolInfos
	mux := http.NewServeMux()
	mux.Handle("/mcp/{gateway}", g.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// gateMember signs name in and has them accept an invite to the world's
// workspace. It returns their session and principal id.
func gateMember(t *testing.T, w *world, name string) (string, int64) {
	t.Helper()
	who := w.h.signIn(name)
	link, _ := w.h.call(w.alice, http.MethodPost, w.base+"/invites", `{}`).body["url"].(string)
	i := strings.Index(link, "#")
	if i < 0 {
		t.Fatalf("invite link %q has no token", link)
	}
	if r := w.h.call(who, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+link[i+1:]+`"}`); r.code != http.StatusOK {
		t.Fatalf("%s joins: HTTP %d %v", name, r.code, r.body)
	}
	var id int64
	if err := w.h.store.DB.QueryRowContext(w.ctx, `SELECT p.id FROM principals p JOIN accounts a ON a.id = p.account_id
		WHERE p.workspace_id = $1 AND a.subject = $2`, w.wsID, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return who, id
}

// gateToolNames lists the session's tools.
func gateToolNames(ctx context.Context, t *testing.T, s *mcp.ClientSession) []string {
	t.Helper()
	res, err := s.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	var out []string
	for _, tl := range res.Tools {
		out = append(out, tl.Name)
	}
	return out
}

// perMemberConnection sets up a workspace connection to up with alice's
// shared credential, a shared gateway for it, grants for each principal, and
// switches the connection to per_member. It returns the connection and
// gateway ids.
func perMemberConnection(t *testing.T, w *world, up *listUpstream, principals ...int64) (int64, int64) {
	t.Helper()
	cid := w.connection("team", "workspace", w.aliceID, up.srv.URL)
	w.setCredential(w.alice, cid, "alice-shared-secret")
	gw := w.gateway(w.alice, "Team", "shared", cid)
	for _, p := range principals {
		w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, p, gw))
		w.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, p, cid))
	}
	if r := w.h.call(w.alice, http.MethodPatch, fmt.Sprintf("%s/connections/%d", w.base, cid), `{"credential_mode":"per_member"}`); r.code != http.StatusNoContent {
		t.Fatalf("switch to per_member: HTTP %d %v", r.code, r.body)
	}
	return cid, gw
}

// TestM4_PerMemberToolListsStayApart (R4): on a per_member connection, each
// member's tool list comes from their own account. One member's list is never
// served to another member, or to the console's share dialog.
func TestM4_PerMemberToolListsStayApart(t *testing.T) {
	ctx := context.Background()
	up := newListUpstream(t, map[string]string{"bob-secret": "bobs_tool", "carol-secret": "carols_tool"}, "shared_tool")
	w := newWorld(t)
	carol, carolID := gateMember(t, w, "carol")
	gwURL := newListGateway(t, w, up)
	cid, gw := perMemberConnection(t, w, up, w.bobID, carolID)
	memberCred := fmt.Sprintf("%s/connections/%d/member-credential", w.base, cid)
	for _, m := range []struct{ who, secret string }{{w.bob, "bob-secret"}, {carol, "carol-secret"}} {
		if r := w.h.call(m.who, http.MethodPut, memberCred, `{"kind":"bearer","value":"`+m.secret+`"}`); r.code != http.StatusNoContent {
			t.Fatalf("a member stores their credential: HTTP %d %v", r.code, r.body)
		}
	}
	list := func(who string) []string {
		token, ep := w.token(who, gw)
		return gateToolNames(ctx, t, mcpSession(t, gwURL+strings.TrimPrefix(ep, w.gwURL), token))
	}
	prefix := fmt.Sprintf("c%d__", cid)

	// Bob lists first, so a list cached for him would reach carol.
	if got := list(w.bob); !strings.Contains(strings.Join(got, " "), prefix+"bobs_tool") {
		t.Fatalf("bob's list on a per_member connection is %v; want his own %s", got, prefix+"bobs_tool")
	}
	got := strings.Join(list(carol), " ")
	if strings.Contains(got, "bobs_tool") || !strings.Contains(got, prefix+"carols_tool") {
		t.Errorf("NOT BUILT (M4, R4): carol's list on a per_member connection is [%s]; want her own %s and never bob's tools", got, prefix+"carols_tool")
	}

	// The share dialog lists the connection's tools with its own credential.
	r := w.h.call(w.alice, http.MethodGet, fmt.Sprintf("%s/connections/%d/tools", w.base, cid), "")
	b, _ := json.Marshal(r.body)
	if r.code != http.StatusOK {
		t.Fatalf("share dialog tool list: HTTP %d %s", r.code, b)
	}
	if strings.Contains(string(b), "bobs_tool") || strings.Contains(string(b), "carols_tool") {
		t.Errorf("NOT BUILT (M4, R4): the share dialog shows a member's own tools: %s", b)
	}
}

// TestM4_MemberCredentialProbeIsNotPublic (R5): mcpkg_member_credential_exists
// runs as its owner and takes any workspace id, so whoever can call it can
// probe other workspaces. Nothing needs it since R1 and R6, so neither the
// app's login role nor the role workspace queries run as may call it (or it
// is gone).
func TestM4_MemberCredentialProbeIsNotPublic(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	for _, role := range []string{runtimeRole, "mcpkg_tenant"} {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE "+role); err != nil {
			_ = tx.Rollback()
			t.Fatalf("SET ROLE %s: %v", role, err)
		}
		var found bool
		err = tx.QueryRowContext(ctx, `SELECT mcpkg_member_credential_exists(1, 1, 1)`).Scan(&found)
		_ = tx.Rollback()
		switch {
		case err == nil:
			t.Errorf("NOT BUILT (M4, R5): role %s can call mcpkg_member_credential_exists, a SECURITY DEFINER probe that takes any workspace id", role)
		case !strings.Contains(err.Error(), "permission denied for function") && !strings.Contains(err.Error(), "does not exist"):
			t.Errorf("role %s calling mcpkg_member_credential_exists: %v; want permission denied, or no such function", role, err)
		}
	}
}

// TestM4_NoSharedListingForMembersWithoutCredential (R7): a member with no
// credential of their own on a per_member connection never sees the tools
// that the shared account lists, in direct or discovery mode, and listing for
// them never sends the shared credential to the provider. ADR-0015: the shared
// account is never used on a member's behalf.
func TestM4_NoSharedListingForMembersWithoutCredential(t *testing.T) {
	ctx := context.Background()
	up := newListUpstream(t, nil, "shared_tool")
	w := newWorld(t)
	gwURL := newListGateway(t, w, up)
	cid, gw := perMemberConnection(t, w, up, w.bobID)

	// An admin opens the share dialog first, so the shared account's list
	// can sit in the gateway's cache. TestM4_PerMemberToolListsStayApart
	// checks the dialog itself.
	if r := w.h.call(w.alice, http.MethodGet, fmt.Sprintf("%s/connections/%d/tools", w.base, cid), ""); r.code != http.StatusOK {
		t.Logf("share dialog tool list: HTTP %d %v", r.code, r.body)
	}
	tool := fmt.Sprintf("c%d__shared_tool", cid)
	token, ep := w.token(w.bob, gw)
	for _, mode := range []string{"direct", "discovery"} {
		t.Run(mode, func(t *testing.T) {
			if r := w.h.call(w.alice, http.MethodPatch, fmt.Sprintf("%s/gateways/%d", w.base, gw), `{"tool_mode":"`+mode+`"}`); r.code != http.StatusOK {
				t.Fatalf("tool_mode %s: HTTP %d %v", mode, r.code, r.body)
			}
			before := up.count("tools/list", "alice-shared-secret")
			s := mcpSession(t, gwURL+strings.TrimPrefix(ep, w.gwURL), token)
			seen := strings.Join(gateToolNames(ctx, t, s), " ")
			if mode == "discovery" {
				text, _ := callTool(ctx, s, "search_tools", map[string]any{"query": "shared_tool"})
				seen += " " + text
			}
			if n := up.count("tools/list", "alice-shared-secret") - before; n != 0 {
				t.Errorf("NOT BUILT (M4, R7): listing tools for bob, who has no credential of his own, sent the shared credential to the provider %d time(s) (%s mode)", n, mode)
			}
			if strings.Contains(seen, tool) {
				t.Errorf("NOT BUILT (M4, R7): bob, who has no credential of his own, sees %s, listed with the shared account (%s mode)", tool, mode)
			}
		})
	}
}

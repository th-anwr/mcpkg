package e2e

import (
	"bytes"
	"context"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
)

// Gates for strict call dispatch (GATEWAY_DISPATCH=strict), the first stage
// of the remaining backend patches' dispatch registry: only approved tools
// are listed and called, arguments must match the approved schema, an
// approval covers one exact call, an Idempotency-Key stops repeats, and a
// daily budget bounds the workspace. With the flag off nothing changes.

// strictWorld is a world whose gateway runs strict dispatch: alice's shared
// connection to one upstream, in a shared gateway bob may use.
type strictWorld struct {
	*world
	up         *secretUpstream
	conn, gwID int64
}

func newStrictWorld(t *testing.T) *strictWorld {
	t.Helper()
	up := newSecretUpstream(t, "strict-secret")
	w := newWorld(t, up)
	pool := x509.NewCertPool()
	pool.AddCert(up.srv.Certificate())
	// The gateway's errors are kept and shown if the test fails.
	logs := &syncBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("strict gateway log:\n%s", logs.String())
		}
	})
	gw := gateway.New(w.h.store.DB, w.h.api.Custody, egress.Client(egress.Options{AllowLoopback: true, RootCAs: pool}),
		slog.New(slog.NewTextHandler(logs, nil)))
	gw.Strict, gw.ArgumentKey = true, bytes.Repeat([]byte{7}, gateway.ArgumentKeySize)
	mux := http.NewServeMux()
	mux.Handle("/mcp/{gateway}", gw.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	w.gwURL = srv.URL
	w.h.api.StrictDispatch, w.h.api.RefreshSchema = true, gw.RefreshSchema
	sw := &strictWorld{world: w, up: up}
	sw.conn = w.connection("strict", "workspace", w.aliceID, up.srv.URL)
	w.setCredential(w.alice, sw.conn, "strict-secret")
	sw.gwID = w.gateway(w.alice, "Strict", "shared", sw.conn)
	w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, w.bobID, sw.gwID))
	return sw
}

// strictClient sends a gateway token and, per call, strict dispatch's
// Idempotency-Key and X-Mcpkg-Approval headers.
type strictClient struct {
	token string
	mu    sync.Mutex
	extra map[string]string
}

func (c *strictClient) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+c.token)
	c.mu.Lock()
	for k, v := range c.extra {
		r.Header.Set(k, v)
	}
	c.mu.Unlock()
	return http.DefaultTransport.RoundTrip(r)
}

func (c *strictClient) set(header, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if value == "" {
		delete(c.extra, header)
		return
	}
	c.extra[header] = value
}

// strictSession opens an MCP session at the strict gateway as who.
func (sw *strictWorld) strictSession(who string) (*mcp.ClientSession, *strictClient) {
	sw.t.Helper()
	token, endpoint := sw.token(who, sw.gwID)
	hc := &strictClient{token: token, extra: map[string]string{}}
	client := mcp.NewClient(&mcp.Implementation{Name: "strict-test", Version: "1"}, nil)
	s, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: endpoint,
		HTTPClient: &http.Client{Transport: hc}}, nil)
	if err != nil {
		sw.t.Fatalf("connect to %s: %v", endpoint, err)
	}
	sw.t.Cleanup(func() { _ = s.Close() })
	return s, hc
}

func (sw *strictWorld) schemaPath() string {
	return fmt.Sprintf("%s/connections/%d/schema", sw.base, sw.conn)
}

// approveSchema has alice re-list the connection's tools, read what was
// observed and approve it. It returns the approved digest.
func (sw *strictWorld) approveSchema() string {
	sw.t.Helper()
	sw.h.expect("refresh the schema", sw.h.call(sw.alice, http.MethodPost, fmt.Sprintf("%s/connections/%d/schema-refresh", sw.base, sw.conn), ""),
		http.StatusNoContent)
	r := sw.h.call(sw.alice, http.MethodGet, sw.schemaPath(), "")
	digest, _ := r.body["observed_digest"].(string)
	if r.code != http.StatusOK || digest == "" {
		sw.t.Fatalf("read the schema: HTTP %d %v", r.code, r.body)
	}
	sw.h.expect("approve the schema", sw.h.call(sw.alice, http.MethodPost, sw.base+"/schema-approval",
		fmt.Sprintf(`{"connection_id":%d,"subject":"owner","digest":%q}`, sw.conn, digest)), http.StatusNoContent)
	return digest
}

func (sw *strictWorld) echo() string { return fmt.Sprintf("c%d__echo", sw.conn) }

// lastDecision is the newest invocation's state and decision.
func (sw *strictWorld) lastDecision() (string, string) {
	sw.t.Helper()
	var state, decision string
	if err := sw.h.store.DB.QueryRowContext(sw.ctx, `SELECT state, decision FROM invocations
		WHERE workspace_id = $1 ORDER BY id DESC LIMIT 1`, sw.wsID).Scan(&state, &decision); err != nil {
		sw.t.Fatal(err)
	}
	return state, decision
}

func TestStrictDispatch_OnlyApprovedToolsAreListedAndCalled(t *testing.T) {
	sw := newStrictWorld(t)
	sw.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, sw.bobID, sw.conn))
	s, _ := sw.strictSession(sw.bob)

	if names := gateToolNames(sw.ctx, t, s); slices.Contains(names, sw.echo()) {
		t.Fatalf("tools before any schema approval: %v; want %s hidden", names, sw.echo())
	}
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "hi"}); !failed {
		t.Fatalf("a call before schema approval returned %q; want it refused", text)
	}
	if n := sw.up.calls.Load(); n != 0 {
		t.Fatalf("the upstream got %d calls before its tools were approved; want 0", n)
	}

	// Bob's listing recorded what the shared credential sees, for review.
	r := sw.h.call(sw.alice, http.MethodGet, sw.schemaPath(), "")
	digest, _ := r.body["observed_digest"].(string)
	if r.code != http.StatusOK || digest == "" || r.body["approved"] != false || !strings.Contains(fmt.Sprint(r.body["tools"]), "echo") {
		t.Fatalf("observed schema: HTTP %d %v; want the echo tool, not yet approved", r.code, r.body)
	}
	approve := func(digest string) string {
		return fmt.Sprintf(`{"connection_id":%d,"subject":"owner","digest":%q}`, sw.conn, digest)
	}
	sw.h.expect("bob approves tools he doesn't manage", sw.h.call(sw.bob, http.MethodPost, sw.base+"/schema-approval", approve(digest)), http.StatusForbidden)
	sw.h.expect("bob reads the owner subject's tools", sw.h.call(sw.bob, http.MethodGet, sw.schemaPath(), ""), http.StatusForbidden)
	sw.h.expect("approve tools nobody observed", sw.h.call(sw.alice, http.MethodPost, sw.base+"/schema-approval", approve("go-json-tools-v2:other")),
		http.StatusConflict)
	sw.h.expect("alice approves", sw.h.call(sw.alice, http.MethodPost, sw.base+"/schema-approval", approve(digest)), http.StatusNoContent)

	if names := gateToolNames(sw.ctx, t, s); !slices.Contains(names, sw.echo()) {
		t.Fatalf("tools after approval: %v; want %s", names, sw.echo())
	}
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "hi"}); failed || text != "echo: hi" {
		t.Fatalf("an approved call returned %q (failed: %v); want echo: hi", text, failed)
	}
	if n := sw.up.calls.Load(); n != 1 {
		t.Errorf("the upstream got %d calls; want 1", n)
	}

	// What the call was authorized against is on record, and it was charged.
	var argDigest, schemaDigest, state string
	var dispatched, snapshot bool
	if err := sw.h.store.DB.QueryRowContext(sw.ctx, `SELECT argument_digest, schema_digest, state, dispatched_at IS NOT NULL,
			authorization_snapshot IS NOT NULL
		FROM invocations WHERE workspace_id = $1 ORDER BY id DESC LIMIT 1`, sw.wsID).
		Scan(&argDigest, &schemaDigest, &state, &dispatched, &snapshot); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(argDigest, "hmac-sha256-v1:") || schemaDigest != digest || state != "succeeded" || !dispatched || !snapshot {
		t.Errorf("recorded call: argument digest %q, schema %q, state %s, dispatched %v, snapshot %v; want a keyed digest, schema %s, succeeded, dispatched, snapshot",
			argDigest, schemaDigest, state, dispatched, snapshot, digest)
	}
	var used, reserved int64
	if err := sw.h.store.DB.QueryRowContext(sw.ctx, `SELECT used_units, reserved_units FROM workspace_usage_buckets
		WHERE workspace_id = $1`, sw.wsID).Scan(&used, &reserved); err != nil {
		t.Fatal(err)
	}
	if used != 1 || reserved != 0 {
		t.Errorf("workspace budget: %d used, %d reserved; want 1 used, 0 reserved", used, reserved)
	}

	// Arguments that don't match the approved input schema never leave mcpkg.
	text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": 5})
	if !failed || !strings.Contains(text, "input schema") {
		t.Errorf("a call with a number for a string returned %q (failed: %v); want it refused for the input schema", text, failed)
	}
	if state, decision := sw.lastDecision(); state != "denied" || decision != "invalid_arguments" {
		t.Errorf("the mismatched call was recorded %s/%s; want denied/invalid_arguments", state, decision)
	}
	if n := sw.up.calls.Load(); n != 1 {
		t.Errorf("the upstream got %d calls; want still 1", n)
	}
}

func TestStrictDispatch_IdempotencyKeyStopsRepeats(t *testing.T) {
	sw := newStrictWorld(t)
	sw.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, sw.bobID, sw.conn))
	sw.approveSchema()
	s, hc := sw.strictSession(sw.bob)

	hc.set("Idempotency-Key", "order-0001")
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "once"}); failed || text != "echo: once" {
		t.Fatalf("first call: %q (failed: %v)", text, failed)
	}
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "once"}); !failed || !strings.Contains(text, "already exists") {
		t.Errorf("the same call with the same key: %q (failed: %v); want it answered as a repeat", text, failed)
	}
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "twice"}); !failed || !strings.Contains(text, "different call") {
		t.Errorf("another call with the same key: %q (failed: %v); want it refused", text, failed)
	}
	hc.set("Idempotency-Key", "short")
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "once"}); !failed || !strings.Contains(text, "8 to 128") {
		t.Errorf("a 5-character key: %q (failed: %v); want it refused", text, failed)
	}
	if n := sw.up.calls.Load(); n != 1 {
		t.Errorf("the upstream got %d calls; want 1", n)
	}
	hc.set("Idempotency-Key", "")
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "once"}); failed || text != "echo: once" {
		t.Errorf("the same call without a key: %q (failed: %v); want it sent", text, failed)
	}
	if n := sw.up.calls.Load(); n != 2 {
		t.Errorf("the upstream got %d calls; want 2", n)
	}
}

func TestStrictDispatch_ApprovalCoversOneExactCall(t *testing.T) {
	sw := newStrictWorld(t)
	sw.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d,"require_approval":true}`, sw.bobID, sw.conn))
	sw.approveSchema()
	s, hc := sw.strictSession(sw.bob)

	if names := gateToolNames(sw.ctx, t, s); !slices.Contains(names, sw.echo()) {
		t.Fatalf("tools: %v; want %s listed, since strict dispatch supports approvals", names, sw.echo())
	}
	text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "pay 5"})
	m := regexp.MustCompile(`invocation (\d+)`).FindStringSubmatch(text)
	if !failed || m == nil {
		t.Fatalf("a call that needs approval returned %q (failed: %v); want it held, naming its invocation", text, failed)
	}
	request := fmt.Sprintf("%s/invocations/%s/approval", sw.base, m[1])
	sw.h.expect("alice puts up bob's call", sw.h.call(sw.alice, http.MethodPost, request, ""), http.StatusConflict)
	r := sw.h.call(sw.bob, http.MethodPost, request, "")
	id, _ := r.body["approval_id"].(string)
	if r.code != http.StatusCreated || id == "" {
		t.Fatalf("bob puts up his call: HTTP %d %v", r.code, r.body)
	}
	sw.h.expect("bob puts it up twice", sw.h.call(sw.bob, http.MethodPost, request, ""), http.StatusConflict)
	decide := fmt.Sprintf(`{"id":%q,"allow":true}`, id)
	sw.h.expect("bob approves his own call", sw.h.call(sw.bob, http.MethodPost, sw.base+"/approval-decision", decide), http.StatusForbidden)
	sw.h.expect("alice approves", sw.h.call(sw.alice, http.MethodPost, sw.base+"/approval-decision", decide), http.StatusNoContent)
	sw.h.expect("alice approves again", sw.h.call(sw.alice, http.MethodPost, sw.base+"/approval-decision", decide), http.StatusConflict)

	hc.set("X-Mcpkg-Approval", id)
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "pay 500"}); !failed {
		t.Errorf("other arguments under the approval returned %q; want them held", text)
	}
	if n := sw.up.calls.Load(); n != 0 {
		t.Fatalf("the upstream got %d calls before the approved one; want 0", n)
	}
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "pay 5"}); failed || text != "echo: pay 5" {
		t.Fatalf("the approved call: %q (failed: %v)", text, failed)
	}
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "pay 5"}); !failed {
		t.Errorf("the approved call a second time returned %q; want the approval used up", text)
	}
	if n := sw.up.calls.Load(); n != 1 {
		t.Errorf("the upstream got %d calls; want exactly the approved one", n)
	}
}

func TestStrictDispatch_BudgetAndSchemaChangesStopCalls(t *testing.T) {
	sw := newStrictWorld(t)
	sw.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, sw.bobID, sw.conn))
	sw.approveSchema()
	s, _ := sw.strictSession(sw.bob)
	db := sw.h.store.DB

	if _, err := db.ExecContext(sw.ctx, `UPDATE workspaces SET logical_daily_limit = 1 WHERE id = $1`, sw.wsID); err != nil {
		t.Fatal(err)
	}
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "1"}); failed {
		t.Fatalf("the first call of a 1-call day: %q", text)
	}
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "2"}); !failed || !strings.Contains(text, "Daily limit of 1") {
		t.Errorf("the second call of a 1-call day: %q (failed: %v); want the daily limit", text, failed)
	}
	if n := sw.up.calls.Load(); n != 1 {
		t.Errorf("the upstream got %d calls; want 1", n)
	}
	if _, err := db.ExecContext(sw.ctx, `UPDATE workspaces SET logical_daily_limit = 10000 WHERE id = $1`, sw.wsID); err != nil {
		t.Fatal(err)
	}
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "3"}); failed {
		t.Fatalf("a call after raising the limit: %q", text)
	}

	// The upstream's tools change (as a later listing would record): calls
	// stop until someone approves the new tools.
	if _, err := db.ExecContext(sw.ctx, `INSERT INTO schema_snapshots (workspace_id, connection_id, subject, digest, definition)
		VALUES ($1, $2, 'owner', 'go-json-tools-v2:changed', '[]')`, sw.wsID, sw.conn); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(sw.ctx, `UPDATE schema_registry SET observed_digest = 'go-json-tools-v2:changed'
		WHERE workspace_id = $1 AND connection_id = $2`, sw.wsID, sw.conn); err != nil {
		t.Fatal(err)
	}
	if text, failed := callTool(sw.ctx, s, sw.echo(), map[string]any{"text": "4"}); !failed {
		t.Errorf("a call after the tools changed returned %q; want it refused", text)
	}
	if names := gateToolNames(sw.ctx, t, s); slices.Contains(names, sw.echo()) {
		t.Errorf("tools after they changed: %v; want %s hidden until approved again", names, sw.echo())
	}
	if n := sw.up.calls.Load(); n != 2 {
		t.Errorf("the upstream got %d calls; want 2", n)
	}
}

func TestStrictDispatch_IsOffByDefault(t *testing.T) {
	up := newSecretUpstream(t, "legacy-secret")
	w := newWorld(t, up)
	conn := w.connection("legacy", "workspace", w.aliceID, up.srv.URL)
	w.setCredential(w.alice, conn, "legacy-secret")
	gw := w.gateway(w.alice, "Legacy", "shared", conn)
	w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, w.bobID, gw))
	w.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, w.bobID, conn))
	token, endpoint := w.token(w.bob, gw)
	s := w.session(endpoint, token)
	if text, failed := callTool(w.ctx, s, fmt.Sprintf("c%d__echo", conn), map[string]any{"text": "hi"}); failed || text != "echo: hi" {
		t.Fatalf("a call through the default gateway: %q (failed: %v)", text, failed)
	}
	var snapshot bool
	if err := w.h.store.DB.QueryRowContext(w.ctx, `SELECT authorization_snapshot IS NOT NULL FROM invocations
		WHERE workspace_id = $1 ORDER BY id DESC LIMIT 1`, w.wsID).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot {
		t.Error("the default dispatch recorded a strict authorization snapshot")
	}
	w.h.expect("read the schema", w.h.call(w.alice, http.MethodGet, fmt.Sprintf("%s/connections/%d/schema", w.base, conn), ""),
		http.StatusNotFound)
	w.h.expect("schema approval", w.h.call(w.alice, http.MethodPost, w.base+"/schema-approval",
		fmt.Sprintf(`{"connection_id":%d,"subject":"owner","digest":"x"}`, conn)), http.StatusNotFound)
	w.h.expect("approval decision", w.h.call(w.alice, http.MethodPost, w.base+"/approval-decision", `{"id":"x","allow":true}`),
		http.StatusNotFound)
}

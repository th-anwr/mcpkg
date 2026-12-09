package e2e

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mcpkg/mcpkg/internal/broker"
	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
)

// TestMemberCredentialUsedWhenPresent: on a per_member connection the gateway
// dispatches with the caller's own credential (never the shared one), and a
// member without one is refused before the provider sees anything
// (ADR-0015; the refusal itself is also the M4 gate).
func TestMemberCredentialUsedWhenPresent(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	up := newSecretUpstream(t, "bob-secret")
	w := newWorld(t, up, newSecretUpstream(t, "unused"))
	okConn := w.connection("team", "workspace", w.aliceID, up.srv.URL)
	w.setCredential(w.alice, okConn, "alice-shared-secret") // the shared account
	okGW := w.gateway(w.alice, "Team", "shared", okConn)
	w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, w.bobID, okGW))
	w.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, w.bobID, okConn))

	// Bob's own credential, envelope v2 under a software key service.
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	sw, err := custody.NewSoftwareKeys(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	env, err := custody.SealV2(ctx, sw, []byte("bob-secret"), custody.BindingV2{
		WorkspaceID: w.wsID, ConnectionID: okConn, Version: 1, Kind: "bearer",
		HeaderName: "Authorization", Subject: "member:" + fmt.Sprint(w.bobID),
		CustodyMode: "managed", KeyVersion: 1, Revision: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO member_credentials
			(workspace_id, connection_id, principal_id, kind, header_name, key_id, nonce, ciphertext,
			 envelope_version, wrapped_dek, wrap_key_ref, wrap_version, key_version, credential_revision, version, updated_by)
		VALUES ($1, $2, $3, 'bearer', 'Authorization', $4, $5, $6, 'v2', $7, $8, $9, 1, 1, 1, $3)`,
		w.wsID, okConn, w.bobID, env.WrapKeyRef, env.Nonce, env.Ciphertext, env.WrappedDEK, env.WrapKeyRef, env.WrapVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE connections SET credential_mode = 'per_member' WHERE workspace_id = $1 AND id = $2`, w.wsID, okConn); err != nil {
		t.Fatal(err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(up.srv.Certificate())
	// Legacy key from the world (v1 shared credential) plus the software key
	// service for bob's v2 member credential.
	logs := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	g := gateway.New(conn, w.h.api.Custody, egress.Client(egress.Options{AllowLoopback: true, RootCAs: pool}), logger)
	g.Broker = broker.New(conn, sw, w.h.api.Custody, logger)
	defer func() {
		if t.Failed() {
			t.Logf("gateway logs:\n%s", logs.String())
		}
	}()
	mux := http.NewServeMux()
	mux.Handle("/mcp/{gateway}", g.Handler())
	srv := httptest.NewServer(mux)
	defer srv.Close()
	var pub string
	if err := conn.QueryRowContext(ctx, `SELECT public_id FROM gateways WHERE workspace_id=$1 AND id=$2`, w.wsID, okGW).Scan(&pub); err != nil {
		t.Fatal(err)
	}
	token, _ := w.token(w.bob, okGW)
	s := mcpSession(t, srv.URL+"/mcp/"+pub, token)

	// The upstream accepts only "bob-secret": a successful echo proves the
	// member's credential was used, not alice's shared one.
	if text, failed := callTool(ctx, s, fmt.Sprintf("c%d__echo", okConn), map[string]any{"text": "hi"}); failed || text != "echo: hi" {
		t.Fatalf("bob's call with his own credential: %q (failed=%v)", text, failed)
	}
	// Bob loses his credential: the next call is refused with the connect
	// hint, and the provider sees nothing new.
	if _, err := conn.ExecContext(ctx, `DELETE FROM member_credentials WHERE workspace_id=$1 AND connection_id=$2 AND principal_id=$3`,
		w.wsID, okConn, w.bobID); err != nil {
		t.Fatal(err)
	}
	before := up.calls.Load()
	text, failed := callTool(ctx, s, fmt.Sprintf("c%d__echo", okConn), map[string]any{"text": "hi"})
	if !failed {
		t.Fatalf("call without a member credential ran: %q", text)
	}
	if up.calls.Load() != before {
		t.Error("the provider ran a call after bob's credential was removed")
	}
	// This upstream accepts only bob's secret, so even the direct-mode
	// shared-credential tool listing is refused here: the call is rejected
	// either at discovery (unknown tool) or at admission
	// (member_connect_required — which TestM4_MissingMemberCredentialNeverFallsBack
	// covers with a shared-secret upstream).
	if !strings.Contains(text, "member_connect_required") && !strings.Contains(text, "unknown tool") {
		t.Errorf("unexpected refusal message: %q", text)
	}
}

// TestMemberMissingCredentialRefused replicates the M4 gate's flow through the
// world's own gateway (single upstream, no member credential): the call is
// refused with member_connect_required and the provider sees nothing.
func TestMemberMissingCredentialRefused(t *testing.T) {
	up := newSecretUpstream(t, "shared-secret")
	w := newWorld(t, up)
	conn := w.connection("team", "workspace", w.aliceID, up.srv.URL)
	w.setCredential(w.alice, conn, "shared-secret")
	gw := w.gateway(w.alice, "Team", "shared", conn)
	w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, w.bobID, gw))
	w.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, w.bobID, conn))
	if _, err := w.h.store.DB.ExecContext(w.ctx, `UPDATE connections SET credential_mode = 'per_member', version = version + 1 WHERE id = $1`, conn); err != nil {
		t.Fatal(err)
	}
	token, endpoint := w.token(w.bob, gw)
	s := w.session(endpoint, token)
	before := up.calls.Load()
	text, failed := callTool(w.ctx, s, fmt.Sprintf("c%d__echo", conn), map[string]any{"text": "x"})
	if !failed || !strings.Contains(text, "member_connect_required") {
		t.Fatalf("bob should be refused with member_connect_required; got %q (failed=%v)", text, failed)
	}
	if up.calls.Load() != before {
		t.Error("the provider ran a call for bob with alice's shared credential")
	}
}

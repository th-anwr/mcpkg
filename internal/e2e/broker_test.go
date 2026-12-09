package e2e

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mcpkg/mcpkg/internal/broker"
	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
)

// TestBrokerV2Boundary: an envelope-v2 credential is applied by the broker
// only; the gateway holds no plaintext, a tampered wrapped DEK fails the call,
// and the secret appears in no reply, log or readable table (ADR-0010).
func TestBrokerV2Boundary(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	up := newSecretUpstream(t, "v2-canary-secret")
	w := newWorld(t, up, newSecretUpstream(t, "unused"))
	okConn := w.connection("good", "workspace", w.aliceID, up.srv.URL)
	w.setCredential(w.alice, okConn, "placeholder-v1") // creates the row; reshaped below
	okGW := w.gateway(w.alice, "Good", "shared", okConn)
	w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, w.bobID, okGW))
	w.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, w.bobID, okConn))

	// Seal the canary as envelope v2 under a software key service and put the
	// row into v2 shape (console v2 sealing ships with the shared-credential
	// milestone; this test proves the broker boundary).
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	sw, err := custody.NewSoftwareKeys(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	env, err := custody.SealV2(ctx, sw, []byte("v2-canary-secret"), custody.BindingV2{
		WorkspaceID: w.wsID, ConnectionID: okConn, Version: 1, Kind: "bearer",
		HeaderName: "Authorization", Subject: "owner", CustodyMode: "managed", KeyVersion: 1, Revision: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE connection_credentials SET envelope_version='v2', wrapped_dek=$1,
			wrap_key_ref=$2, wrap_version=$3, key_version=$4, credential_revision=1, key_id=$2, nonce=$5, ciphertext=$6, version=1
		WHERE workspace_id=$7 AND connection_id=$8`,
		env.WrappedDEK, env.WrapKeyRef, env.WrapVersion, env.KeyVersion, env.Nonce, env.Ciphertext, w.wsID, okConn); err != nil {
		t.Fatal(err)
	}

	// Gateway with a broker that holds the key service and no legacy key: the
	// v2 path is the only one that can work.
	pool := x509.NewCertPool()
	pool.AddCert(up.srv.Certificate())
	g := gateway.New(conn, nil, egress.Client(egress.Options{AllowLoopback: true, RootCAs: pool}), quietLog())
	g.Broker = broker.New(conn, sw, nil, quietLog())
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
	if text, failed := callTool(ctx, s, fmt.Sprintf("c%d__echo", okConn), map[string]any{"text": "hi"}); failed || text != "echo: hi" {
		t.Fatalf("v2 call through the broker: %q (failed=%v)", text, failed)
	}

	// Tampering the wrapped DEK makes the broker fail closed; the gateway
	// still cannot fall back to anything else (it has no legacy key).
	var wrapped []byte
	if err := conn.QueryRowContext(ctx, `SELECT wrapped_dek FROM connection_credentials WHERE workspace_id=$1 AND connection_id=$2`, w.wsID, okConn).Scan(&wrapped); err != nil {
		t.Fatal(err)
	}
	wrapped[0] ^= 0xFF
	if _, err := conn.ExecContext(ctx, `UPDATE connection_credentials SET wrapped_dek=$1 WHERE workspace_id=$2 AND connection_id=$3`,
		wrapped, w.wsID, okConn); err != nil {
		t.Fatal(err)
	}
	if _, failed := callTool(ctx, s, fmt.Sprintf("c%d__echo", okConn), map[string]any{"text": "hi"}); !failed {
		t.Fatal("call with a tampered wrapped DEK succeeded")
	}

	// The canary appears nowhere readable.
	for _, reply := range []string{w.logs.String()} {
		if strings.Contains(reply, "v2-canary-secret") {
			t.Error("a log contains the v2 plaintext secret")
		}
	}
	if found := tablesContaining(t, conn, "v2-canary-secret"); len(found) > 0 {
		t.Errorf("the v2 plaintext secret is readable in: %v", found)
	}
}

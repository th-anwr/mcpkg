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

// H2 gates, owned by the reviewer. TestM1_SharedCredentialsAreSealedAsEnvelopeV2
// failed on main until H2 was fixed. TestM1_EnvelopeV2NeverFallsBackToV1 pins
// rules the broker already met. Both run in the go job, which the deploy gate
// requires. If one fails, fix the code, not the gate.

// envelopeKeys returns a fresh dev key service, standing in for KMS.
func envelopeKeys(t *testing.T) custody.KeyService {
	t.Helper()
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	keys, err := custody.NewSoftwareKeys(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// envelopeGateway serves a gateway on the world's database whose broker holds
// keys and the world's server key, and returns its base URL.
func envelopeGateway(t *testing.T, w *world, keys custody.KeyService, up *secretUpstream) string {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(up.srv.Certificate())
	db := w.h.store.DB
	g := gateway.New(db, w.h.api.Custody, egress.Client(egress.Options{AllowLoopback: true, RootCAs: pool}), quietLog())
	g.Broker = broker.New(db, keys, w.h.api.Custody, quietLog())
	mux := http.NewServeMux()
	mux.Handle("/mcp/{gateway}", g.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestM1_SharedCredentialsAreSealedAsEnvelopeV2: with a key service
// configured, the console seals shared credentials as envelope v2 through the
// broker, both a new connection's first one and one that replaces a v1
// credential, and the gateway uses them (H2, ADR-0010). A v1 credential
// written before there was a key service keeps working once there is one.
func TestM1_SharedCredentialsAreSealedAsEnvelopeV2(t *testing.T) {
	const secret = "h2-envelope-canary"
	up := newSecretUpstream(t, secret)
	w := newWorld(t, up)
	db := w.h.store.DB
	stored := func(conn int64) (string, int) {
		t.Helper()
		var version string
		var wrapped []byte
		if err := db.QueryRowContext(w.ctx, `SELECT envelope_version, wrapped_dek FROM connection_credentials
			WHERE workspace_id = $1 AND connection_id = $2`, w.wsID, conn).Scan(&version, &wrapped); err != nil {
			t.Fatal(err)
		}
		return version, len(wrapped)
	}

	// No key service yet: the console stores v1, as before.
	c := w.connection("envelope", "workspace", w.aliceID, up.srv.URL)
	w.setCredential(w.alice, c, secret)
	if version, n := stored(c); version != "v1" || n != 0 {
		t.Fatalf("with no key service, the console stored envelope %q with a %d-byte wrapped DEK; want v1, as before", version, n)
	}
	gw := w.gateway(w.alice, "Envelope", "shared", c)
	w.grant(fmt.Sprintf(`{"principal_id":%d,"gateway_id":%d}`, w.bobID, gw))
	w.grant(fmt.Sprintf(`{"principal_id":%d,"connection_id":%d}`, w.bobID, c))
	token, endpoint := w.token(w.bob, gw)
	keys := envelopeKeys(t)
	url := envelopeGateway(t, w, keys, up) + endpoint[strings.Index(endpoint, "/mcp/"):]
	call := func(when string) {
		t.Helper()
		s := mcpSession(t, url, token)
		if text, failed := callTool(w.ctx, s, fmt.Sprintf("c%d__echo", c), map[string]any{"text": "hi"}); failed || text != "echo: hi" {
			t.Fatalf("%s, a call through a gateway with the key service: %q (failed=%v)", when, text, failed)
		}
	}
	call("with the v1 credential")

	// With a key service, setting the credential again seals it as v2.
	w.h.api.Broker = broker.New(db, keys, w.h.api.Custody, quietLog())
	w.setCredential(w.alice, c, secret)
	if version, n := stored(c); version != "v2" || n == 0 {
		t.Fatalf("NOT BUILT (M1, H2): with a key service configured, the console stored envelope %q with a %d-byte wrapped DEK; want v2, sealed through the broker", version, n)
	}
	call("with the v2 credential")

	// A new connection's first credential is v2 too.
	c2 := w.connection("envelope-new", "workspace", w.aliceID, up.srv.URL)
	w.setCredential(w.alice, c2, secret)
	if version, n := stored(c2); version != "v2" || n == 0 {
		t.Errorf("NOT BUILT (M1, H2): a new connection's first credential is envelope %q with a %d-byte wrapped DEK, want v2", version, n)
	}

	if found := tablesContaining(t, db, secret); len(found) > 0 {
		t.Errorf("the plaintext credential is readable in: %v", found)
	}
}

// catchHeader records the Authorization header of the request it sees.
type catchHeader struct{ got string }

func (c *catchHeader) RoundTrip(r *http.Request) (*http.Response, error) {
	c.got = r.Header.Get("Authorization")
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: http.Header{}, Request: r}, nil
}

// TestM1_EnvelopeV2NeverFallsBackToV1: a v2 credential opens only through
// its key service. v1 credentials open exactly as before, with or without a
// key service. A v2 failure never falls back to the server key (H2, ADR-0010
// and handoff 7.12).
func TestM1_EnvelopeV2NeverFallsBackToV1(t *testing.T) {
	ctx := context.Background()
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	legacy, err := custody.NewServerKey(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	keys, other := envelopeKeys(t), envelopeKeys(t)
	const ws, id = int64(7), int64(9)

	env, err := custody.SealV2(ctx, keys, []byte("h2-v2-secret"), custody.BindingV2{WorkspaceID: ws, ConnectionID: id, Version: 1,
		Kind: "bearer", HeaderName: "Authorization", Subject: "owner", CustodyMode: "managed", KeyVersion: 1, Revision: 1})
	if err != nil {
		t.Fatal(err)
	}
	v2 := broker.Connection{ID: id, Kind: "bearer", HeaderName: "Authorization", CredVersion: 1, KeyID: env.WrapKeyRef,
		Nonce: env.Nonce, Ciphertext: env.Ciphertext, EnvelopeVersion: "v2", WrappedDEK: env.WrappedDEK,
		WrapKeyRef: env.WrapKeyRef, WrapVersion: env.WrapVersion, KeyVersion: env.KeyVersion, Revision: env.Revision}
	sealed, err := legacy.Seal([]byte("h2-v1-secret"), custody.Binding{WorkspaceID: ws, ConnectionID: id, Version: 1,
		Kind: "bearer", HeaderName: "Authorization"})
	if err != nil {
		t.Fatal(err)
	}
	v1 := broker.Connection{ID: id, Kind: "bearer", HeaderName: "Authorization", CredVersion: 1, KeyID: sealed.KeyID,
		Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext, EnvelopeVersion: "v1"}

	// authorize returns the Authorization header that the broker sends upstream.
	authorize := func(b *broker.Broker, c broker.Connection) (string, error) {
		catch := &catchHeader{}
		rt, err := b.Transport(ctx, ws, c, catch, "upstream.test", nil)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://upstream.test/mcp", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := rt.RoundTrip(req)
		if err != nil {
			return "", err
		}
		resp.Body.Close()
		return catch.got, nil
	}
	withKeys := broker.New(nil, keys, legacy, nil)
	legacyOnly := broker.New(nil, nil, legacy, nil)
	otherKeys := broker.New(nil, other, legacy, nil)
	keysOnly := broker.New(nil, keys, nil, nil)

	// A v2 credential opens through its key service, and through nothing else.
	if got, err := authorize(withKeys, v2); err != nil || got != "Bearer h2-v2-secret" {
		t.Errorf("a v2 credential through its key service: header %q, error %v", got, err)
	}
	if _, err := authorize(legacyOnly, v2); err == nil {
		t.Error("a broker with no key service opened a v2 credential; v2 must fail closed, never fall back to the server key")
	}
	if _, err := authorize(otherKeys, v2); err == nil {
		t.Error("another key service opened a v2 credential")
	}

	// v1 credentials open exactly as before, with or without a key service.
	for name, b := range map[string]*broker.Broker{"no key service": legacyOnly, "a key service": withKeys} {
		if got, err := authorize(b, v1); err != nil || got != "Bearer h2-v1-secret" {
			t.Errorf("a v1 credential with %s: header %q, error %v; want it to open with the server key, as before", name, got, err)
		}
	}
	if _, err := authorize(keysOnly, v1); err == nil {
		t.Error("a v1 credential opened with no server key")
	}

	// A row marked v2 that holds a v1 sealing, a tampered wrapped DEK and an
	// unknown envelope version never open, so nothing falls back.
	downgraded := v1
	downgraded.EnvelopeVersion = "v2"
	downgraded.WrappedDEK = env.WrappedDEK
	downgraded.WrapKeyRef = env.WrapKeyRef
	downgraded.WrapVersion = env.WrapVersion
	downgraded.KeyVersion = env.KeyVersion
	downgraded.Revision = env.Revision
	tampered := v2
	tampered.WrappedDEK = append([]byte(nil), env.WrappedDEK...)
	tampered.WrappedDEK[len(tampered.WrappedDEK)-1] ^= 0xFF
	unknown := v1
	unknown.EnvelopeVersion = "v3"
	for name, c := range map[string]broker.Connection{"a v1 sealing marked v2": downgraded, "a tampered wrapped DEK": tampered, "an unknown envelope version": unknown} {
		if got, err := authorize(withKeys, c); err == nil {
			t.Errorf("%s opened (header %q); it must fail closed", name, got)
		}
	}
}

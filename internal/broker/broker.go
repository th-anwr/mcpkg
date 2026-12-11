// Package broker is the credential decryption boundary (ADR-0010). The
// gateway asks it to authorize upstream requests; plaintext credentials never
// cross the package boundary. Envelope v2 credentials unwrap through the
// configured KeyService (managed KMS, or the labelled dev SoftwareKeys);
// legacy v1 rows open through the exact old ServerKey path. A v2 unwrap
// failure is an error — there is no downgrade fallback.
package broker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mcpkg/mcpkg/internal/custody"
)

// Connection is the credential row snapshot the caller already has. OAuth
// connections stay on the upstream path for now. UseMember means the
// per_member credential of PrincipalID must open (ADR-0015); the shared
// credential is never a fallback. MemberLoaded marks that the member row's
// fields were read inside the gateway's scoped transaction and copied into
// this snapshot (R1): the broker never reads member_credentials itself.
type Connection struct {
	ID              int64
	Kind            string // bearer | header | none
	HeaderName      string
	CredVersion     int64
	KeyID           string
	Nonce           []byte
	Ciphertext      []byte
	EnvelopeVersion string
	WrappedDEK      []byte
	WrapKeyRef      string
	WrapVersion     int
	KeyVersion      int
	Revision        int
	UseMember       bool
	MemberLoaded    bool
	PrincipalID     int64
}

// Broker owns credential decryption and upstream request authorization.
type Broker struct {
	DB     *sql.DB
	Keys   custody.KeyService // nil until managed KMS or the dev key is configured
	Legacy *custody.ServerKey // v1 decoder only
	Log    *slog.Logger
	Now    func() time.Time
}

// New returns a Broker. keys may be nil: envelope v2 then fails closed.
func New(db *sql.DB, keys custody.KeyService, legacy *custody.ServerKey, log *slog.Logger) *Broker {
	return &Broker{DB: db, Keys: keys, Legacy: legacy, Log: log, Now: time.Now}
}

// ErrNoKey means no key material is configured for this connection's format.
var ErrNoKey = errors.New("broker: no key configured for this credential")

// Transport returns a round tripper that authorizes requests to host with the
// connection's credential. The secret never leaves this package.
func (b *Broker) Transport(ctx context.Context, workspaceID int64, conn Connection, base http.RoundTripper, host string, refused *atomic.Bool) (http.RoundTripper, error) {
	header, value := "", ""
	switch conn.Kind {
	case "none":
	case "bearer", "header":
		plain, err := b.open(ctx, workspaceID, conn)
		if err != nil {
			return nil, err
		}
		if conn.Kind == "bearer" {
			header, value = "Authorization", "Bearer "+string(plain)
		} else {
			header, value = conn.HeaderName, string(plain)
		}
	default:
		return nil, fmt.Errorf("broker: kind %q is not handled by the broker", conn.Kind)
	}
	return credentialTransport{base: base, host: host, header: header, value: value, refused: refused}, nil
}

func (b *Broker) open(ctx context.Context, workspaceID int64, conn Connection) ([]byte, error) {
	if conn.UseMember {
		return b.openMember(ctx, workspaceID, conn)
	}
	switch conn.EnvelopeVersion {
	case "", "v1":
		if b.Legacy == nil {
			return nil, ErrNoKey
		}
		return b.Legacy.Open(custody.Sealed{KeyID: conn.KeyID, Nonce: conn.Nonce, Ciphertext: conn.Ciphertext},
			custody.Binding{WorkspaceID: workspaceID, ConnectionID: conn.ID, Version: conn.CredVersion, Kind: conn.Kind, HeaderName: conn.HeaderName})
	case "v2":
		return custody.OpenV2(ctx, b.Keys, custody.EnvelopeV2{
			Nonce: conn.Nonce, Ciphertext: conn.Ciphertext, WrappedDEK: conn.WrappedDEK,
			WrapKeyRef: conn.WrapKeyRef, WrapVersion: conn.WrapVersion, KeyVersion: conn.KeyVersion, Revision: conn.Revision,
		}, custody.BindingV2{
			WorkspaceID: workspaceID, ConnectionID: conn.ID, Version: conn.CredVersion,
			Kind: conn.Kind, HeaderName: conn.HeaderName, Subject: "owner",
			CustodyMode: "managed", KeyVersion: conn.KeyVersion, Revision: conn.Revision,
		})
	default:
		return nil, fmt.Errorf("broker: unknown envelope version %q", conn.EnvelopeVersion)
	}
}

// openMember opens the caller's own member credential (ADR-0015, R1). The
// row snapshot was read inside the gateway's scoped transaction; the broker
// never reads member_credentials on the bare pool. Member credentials are
// envelope v2 only; a missing snapshot or a v1 row is an error, never a
// fallback to the shared credential.
func (b *Broker) openMember(ctx context.Context, workspaceID int64, conn Connection) ([]byte, error) {
	if !conn.MemberLoaded {
		return nil, errors.New("broker: member_connect_required: no member credential snapshot")
	}
	if conn.EnvelopeVersion != "v2" {
		return nil, errors.New("broker: member credentials must be envelope v2")
	}
	return custody.OpenV2(ctx, b.Keys, custody.EnvelopeV2{
		Nonce: conn.Nonce, Ciphertext: conn.Ciphertext, WrappedDEK: conn.WrappedDEK,
		WrapKeyRef: conn.WrapKeyRef, WrapVersion: conn.WrapVersion, KeyVersion: conn.KeyVersion, Revision: conn.Revision,
	}, custody.BindingV2{
		WorkspaceID: workspaceID, ConnectionID: conn.ID, Version: conn.CredVersion,
		Kind: conn.Kind, HeaderName: conn.HeaderName, Subject: "member:" + strconv.FormatInt(conn.PrincipalID, 10),
		CustodyMode: "managed", KeyVersion: conn.KeyVersion, Revision: conn.Revision,
	})
}

// Executor is *sql.Tx or *sql.DB.
type Executor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// SealCredential stores one credential: envelope v2 when a KeyService is
// configured, the legacy v1 format otherwise. It returns the new version.
func (b *Broker) SealCredential(ctx context.Context, q Executor, workspaceID, connectionID int64, kind, headerName, value string, updatedBy int64) (int64, error) {
	// q must be the caller's transaction, never an autocommit *sql.DB.
	if _, ok := q.(*sql.Tx); !ok {
		return 0, errors.New("broker: credential writes require a transaction")
	}
	var mode string
	if err := q.QueryRowContext(ctx, `SELECT custody_mode FROM connections
		WHERE workspace_id = $1 AND id = $2 FOR UPDATE`, workspaceID, connectionID).Scan(&mode); err != nil {
		return 0, err
	}
	if mode != "managed" {
		return 0, errors.New("broker: owner-unlocked custody requires a verified lease path")
	}
	var version int64
	var envelope string
	err := q.QueryRowContext(ctx, `SELECT version, envelope_version FROM connection_credentials WHERE workspace_id = $1 AND connection_id = $2 FOR UPDATE`,
		workspaceID, connectionID).Scan(&version, &envelope)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if envelope != "" && envelope != "v1" && envelope != "v2" {
		return 0, errors.New("broker: unknown envelope version")
	}
	if envelope == "v2" && b.Keys == nil {
		return 0, errors.New("broker: refusing credential downgrade")
	}
	if err := q.QueryRowContext(ctx, `SELECT nextval('credential_version_seq')`).Scan(&version); err != nil {
		return 0, err
	}
	if b.Keys != nil {
		env, err := custody.SealV2(ctx, b.Keys, []byte(value), custody.BindingV2{
			WorkspaceID: workspaceID, ConnectionID: connectionID, Version: version,
			Kind: kind, HeaderName: headerName, Subject: "owner", CustodyMode: "managed", KeyVersion: 1, Revision: 1,
		})
		if err != nil {
			return 0, err
		}
		_, err = q.ExecContext(ctx, `INSERT INTO connection_credentials
				(connection_id, workspace_id, kind, header_name, key_id, nonce, ciphertext, version, updated_by,
				 envelope_version, wrapped_dek, wrap_key_ref, wrap_version, key_version, credential_revision)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'v2', $10, $11, $12, $13, 1)
			ON CONFLICT (connection_id) DO UPDATE SET kind = EXCLUDED.kind, header_name = EXCLUDED.header_name,
				key_id = EXCLUDED.key_id, nonce = EXCLUDED.nonce, ciphertext = EXCLUDED.ciphertext,
				version = EXCLUDED.version, updated_by = EXCLUDED.updated_by, updated_at = now(),
				envelope_version = 'v2', wrapped_dek = EXCLUDED.wrapped_dek, wrap_key_ref = EXCLUDED.wrap_key_ref,
				wrap_version = EXCLUDED.wrap_version, key_version = EXCLUDED.key_version, credential_revision = EXCLUDED.credential_revision`,
			connectionID, workspaceID, kind, headerName, env.WrapKeyRef, env.Nonce, env.Ciphertext, version, updatedBy,
			env.WrappedDEK, env.WrapKeyRef, env.WrapVersion, env.KeyVersion)
		return version, err
	}
	if b.Legacy == nil {
		return 0, ErrNoKey
	}
	sealed, err := b.Legacy.Seal([]byte(value), custody.Binding{WorkspaceID: workspaceID, ConnectionID: connectionID,
		Version: version, Kind: kind, HeaderName: headerName})
	if err != nil {
		return 0, err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO connection_credentials
			(connection_id, workspace_id, kind, header_name, key_id, nonce, ciphertext, version, updated_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (connection_id) DO UPDATE SET kind = EXCLUDED.kind, header_name = EXCLUDED.header_name,
			key_id = EXCLUDED.key_id, nonce = EXCLUDED.nonce, ciphertext = EXCLUDED.ciphertext,
			version = EXCLUDED.version, updated_by = EXCLUDED.updated_by, updated_at = now(),
			envelope_version = 'v1', wrapped_dek = NULL, wrap_key_ref = '', wrap_version = 0, key_version = 0,
			credential_revision = 1`,
		connectionID, workspaceID, kind, headerName, sealed.KeyID, sealed.Nonce, sealed.Ciphertext, version, updatedBy)
	return version, err
}

// credentialTransport applies the header only to requests for the connection's
// own host and notes 401 refusals (mirrors the gateway's old transport).
type credentialTransport struct {
	base          http.RoundTripper
	host          string
	header, value string
	refused       *atomic.Bool
}

func (t credentialTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	ours := strings.EqualFold(r.URL.Host, t.host)
	if t.header != "" && ours {
		r = r.Clone(r.Context())
		r.Header.Set(t.header, t.value)
	}
	resp, err := t.base.RoundTrip(r)
	if err == nil && ours && resp.StatusCode == http.StatusUnauthorized && t.refused != nil {
		t.refused.Store(true)
	}
	return resp, err
}

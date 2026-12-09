package console

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/policy"
	"github.com/mcpkg/mcpkg/internal/upstream"
)

// Credentials, gateway tokens and usage (ADR-0004).

const (
	TokenPrefix      = "mcpkg_gw_"
	defaultTokenDays = 90
	maxTokenDays     = 365
)

func (a *API) callRoutes() {
	ws := "/api/v1/workspaces/{ws}"
	a.mux.HandleFunc("PUT "+ws+"/connections/{connection}/credential", a.member(a.putCredential))
	a.mux.HandleFunc("DELETE "+ws+"/connections/{connection}/credential", a.member(a.deleteCredential))
	a.mux.HandleFunc("PATCH "+ws+"/connections/{connection}", a.member(a.setConnectionMode))
	a.mux.HandleFunc("PUT "+ws+"/connections/{connection}/member-credential", a.member(a.putMemberCredential))
	a.mux.HandleFunc("DELETE "+ws+"/connections/{connection}/member-credential", a.member(a.deleteMemberCredential))
	a.mux.HandleFunc("POST "+ws+"/gateways/{gateway}/tokens", a.member(a.createToken))
	a.mux.HandleFunc("GET "+ws+"/tokens", a.member(a.listTokens))
	a.mux.HandleFunc("DELETE "+ws+"/tokens/{token}", a.member(a.revokeToken))
	a.mux.HandleFunc("GET "+ws+"/usage", a.member(a.usage))
	a.mux.HandleFunc("GET "+ws+"/apps", a.member(a.listApps))
	a.mux.HandleFunc("DELETE "+ws+"/apps/{app}", a.member(a.revokeApp))
}

var headerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)

var reservedHeaders = map[string]bool{
	"host": true, "content-length": true, "content-type": true, "transfer-encoding": true, "connection": true,
	"cookie": true, "upgrade": true, "te": true, "trailer": true, "accept": true, "mcp-session-id": true, "mcp-protocol-version": true,
}

// putCredential stores the secret mcpkg sends to the upstream server for one
// connection. The value is sealed at once and never returned (§8).
func (a *API) putCredential(w http.ResponseWriter, r *http.Request, acct authn.Account, m Member) {
	if a.Custody == nil {
		writeErr(w, http.StatusServiceUnavailable, "credential storage is not configured on this server")
		return
	}
	cid, ok := pathID(r, "connection")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such connection")
		return
	}
	var in struct {
		Kind       string `json:"kind"`
		HeaderName string `json:"header_name"`
		Value      string `json:"value"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Kind == "" {
		in.Kind = "bearer"
	}
	switch in.Kind {
	case "bearer":
		in.HeaderName = "Authorization"
	case "header":
		if !headerName.MatchString(in.HeaderName) || reservedHeaders[strings.ToLower(in.HeaderName)] {
			writeErr(w, http.StatusBadRequest, "header_name must be a plain HTTP header name, not a reserved one")
			return
		}
	case "none": // the upstream server needs no credential
		in.HeaderName = ""
		if in.Value != "" {
			writeErr(w, http.StatusBadRequest, "kind none takes no value")
			return
		}
	default:
		writeErr(w, http.StatusBadRequest, "kind must be bearer, header or none")
		return
	}
	if in.Kind != "none" && (in.Value == "" || len(in.Value) > 8192 || strings.ContainsAny(in.Value, "\r\n")) {
		writeErr(w, http.StatusBadRequest, "value must be 1 to 8192 characters on one line")
		return
	}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		if err := a.mayManageConnection(ctx, tx, m, cid); err != nil {
			return err
		}
		var version int64
		err := tx.QueryRowContext(ctx, `SELECT version FROM connection_credentials WHERE workspace_id = $1 AND connection_id = $2 FOR UPDATE`,
			m.WorkspaceID, cid).Scan(&version)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		version++
		sealed, err := a.Custody.Seal([]byte(in.Value), custody.Binding{WorkspaceID: m.WorkspaceID, ConnectionID: cid,
			Version: version, Kind: in.Kind, HeaderName: in.HeaderName})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO connection_credentials
				(connection_id, workspace_id, kind, header_name, key_id, nonce, ciphertext, version, updated_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (connection_id) DO UPDATE SET kind = EXCLUDED.kind, header_name = EXCLUDED.header_name,
				key_id = EXCLUDED.key_id, nonce = EXCLUDED.nonce, ciphertext = EXCLUDED.ciphertext,
				version = EXCLUDED.version, updated_by = EXCLUDED.updated_by, updated_at = now()`,
			cid, m.WorkspaceID, in.Kind, in.HeaderName, sealed.KeyID, sealed.Nonce, sealed.Ciphertext, version, m.PrincipalID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE connections SET status = 'ready' WHERE workspace_id = $1 AND id = $2`, m.WorkspaceID, cid); err != nil {
			return err
		}
		// Audit in the same transaction (ADR-0011); the value itself is never recorded.
		return auditAppend(ctx, tx, acct, m, "connection.credential.set",
			map[string]any{"connection_id": cid, "kind": in.Kind})
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) deleteCredential(w http.ResponseWriter, r *http.Request, acct authn.Account, m Member) {
	cid, ok := pathID(r, "connection")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such connection")
		return
	}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		if err := a.mayManageConnection(ctx, tx, m, cid); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM connection_credentials WHERE workspace_id = $1 AND connection_id = $2`, m.WorkspaceID, cid); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE connections SET status = 'pending' WHERE workspace_id = $1 AND id = $2`, m.WorkspaceID, cid); err != nil {
			return err
		}
		return auditAppend(ctx, tx, acct, m, "connection.credential.delete", map[string]any{"connection_id": cid})
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// setConnectionMode: PATCH /api/v1/workspaces/{ws}/connections/{connection}
// {"credential_mode": "shared" | "per_member"} (M4, ADR-0015). Switching to
// per_member starts refusing members without their own credential; the shared
// credential stays stored and returns when the mode switches back.
func (a *API) setConnectionMode(w http.ResponseWriter, r *http.Request, acct authn.Account, m Member) {
	cid, ok := pathID(r, "connection")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such connection")
		return
	}
	var in struct {
		CredentialMode string `json:"credential_mode"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.CredentialMode != "shared" && in.CredentialMode != "per_member" {
		writeErr(w, http.StatusBadRequest, "credential_mode must be shared or per_member")
		return
	}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		if err := a.mayManageConnection(ctx, tx, m, cid); err != nil {
			return err
		}
		// R2: provider OAuth connections have no per-member sign-in yet, so
		// they cannot switch to per_member. A connection without any
		// credential at all can't either: switching first and connecting
		// later would let provider OAuth become the "member" account.
		if in.CredentialMode == "per_member" {
			var kind string
			err := tx.QueryRowContext(ctx, `SELECT COALESCE(cc.kind, '') FROM connection_credentials cc
				WHERE cc.workspace_id = $1 AND cc.connection_id = $2`, m.WorkspaceID, cid).Scan(&kind)
			if errors.Is(err, sql.ErrNoRows) {
				return apiError{http.StatusConflict, "store a credential for this connection first, then switch it to per_member"}
			}
			if err != nil {
				return err
			}
			if kind == upstream.Kind {
				return apiError{http.StatusConflict, "per-member OAuth sign-in isn't built yet: this connection stays shared"}
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE connections SET credential_mode = $3, version = version + 1
			WHERE workspace_id = $1 AND id = $2`, m.WorkspaceID, cid, in.CredentialMode); err != nil {
			return err
		}
		return auditAppend(ctx, tx, acct, m, "connection.credential_mode.set",
			map[string]any{"connection_id": cid, "credential_mode": in.CredentialMode})
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// putMemberCredential: PUT /api/v1/workspaces/{ws}/connections/{connection}
// /member-credential (M4, ADR-0015). The member stores their own provider
// account. Envelope v2 only: it needs the key service, and it never falls
// back to the shared credential.
func (a *API) putMemberCredential(w http.ResponseWriter, r *http.Request, acct authn.Account, m Member) {
	if a.Broker == nil || a.Broker.Keys == nil {
		writeErr(w, http.StatusServiceUnavailable, "per-member credentials need the envelope-v2 key service (BROKER_KEY_MASTER, or the managed KMS adapter)")
		return
	}
	cid, ok := pathID(r, "connection")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such connection")
		return
	}
	var in struct {
		Kind       string `json:"kind"`
		HeaderName string `json:"header_name"`
		Value      string `json:"value"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Kind == "" {
		in.Kind = "bearer"
	}
	switch in.Kind {
	case "bearer":
		in.HeaderName = "Authorization"
	case "header":
		if !headerName.MatchString(in.HeaderName) || reservedHeaders[strings.ToLower(in.HeaderName)] {
			writeErr(w, http.StatusBadRequest, "header_name must be a plain HTTP header name, not a reserved one")
			return
		}
	default:
		writeErr(w, http.StatusBadRequest, "kind must be bearer or header")
		return
	}
	if in.Value == "" || len(in.Value) > 8192 || strings.ContainsAny(in.Value, "\r\n") {
		writeErr(w, http.StatusBadRequest, "value must be 1 to 8192 characters on one line")
		return
	}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		var mode string
		if err := tx.QueryRowContext(ctx, `SELECT credential_mode FROM connections WHERE workspace_id = $1 AND id = $2`,
			m.WorkspaceID, cid).Scan(&mode); err != nil {
			return err
		}
		if mode != "per_member" {
			return apiError{http.StatusConflict, "switch this connection to per_member first"}
		}
		var version int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) + 1 FROM member_credentials
			WHERE workspace_id = $1 AND connection_id = $2 AND principal_id = $3`, m.WorkspaceID, cid, m.PrincipalID).Scan(&version); err != nil {
			return err
		}
		env, err := custody.SealV2(ctx, a.Broker.Keys, []byte(in.Value), custody.BindingV2{
			WorkspaceID: m.WorkspaceID, ConnectionID: cid, Version: version,
			Kind: in.Kind, HeaderName: in.HeaderName, Subject: "member:" + strconv.FormatInt(m.PrincipalID, 10),
			CustodyMode: "managed", KeyVersion: 1, Revision: 1,
		})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO member_credentials
				(workspace_id, connection_id, principal_id, kind, header_name, key_id, nonce, ciphertext,
				 envelope_version, wrapped_dek, wrap_key_ref, wrap_version, key_version, credential_revision, version, updated_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'v2', $9, $10, $11, $12, 1, $13, $14)
			ON CONFLICT (connection_id, principal_id) DO UPDATE SET kind = EXCLUDED.kind, header_name = EXCLUDED.header_name,
				key_id = EXCLUDED.key_id, nonce = EXCLUDED.nonce, ciphertext = EXCLUDED.ciphertext,
				envelope_version = 'v2', wrapped_dek = EXCLUDED.wrapped_dek, wrap_key_ref = EXCLUDED.wrap_key_ref,
				wrap_version = EXCLUDED.wrap_version, key_version = EXCLUDED.key_version,
				credential_revision = EXCLUDED.credential_revision, version = EXCLUDED.version, updated_by = EXCLUDED.updated_by, updated_at = now()`,
			m.WorkspaceID, cid, m.PrincipalID, in.Kind, in.HeaderName, env.WrapKeyRef, env.Nonce, env.Ciphertext,
			env.WrappedDEK, env.WrapKeyRef, env.WrapVersion, env.KeyVersion, version, m.PrincipalID); err != nil {
			return err
		}
		return auditAppend(ctx, tx, acct, m, "connection.member_credential.set", map[string]any{"connection_id": cid})
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteMemberCredential: DELETE .../member-credential. The member's own
// credential goes; per_member calls then refuse with member_connect_required.
func (a *API) deleteMemberCredential(w http.ResponseWriter, r *http.Request, acct authn.Account, m Member) {
	cid, ok := pathID(r, "connection")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such connection")
		return
	}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM member_credentials
			WHERE workspace_id = $1 AND connection_id = $2 AND principal_id = $3`, m.WorkspaceID, cid, m.PrincipalID); err != nil {
			return err
		}
		return auditAppend(ctx, tx, acct, m, "connection.member_credential.delete", map[string]any{"connection_id": cid})
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// mayManageConnection: the connection's owner, or an owner or admin for a
// workspace connection.
func (a *API) mayManageConnection(ctx context.Context, tx *sql.Tx, m Member, cid int64) error {
	var owner int64
	var scope string
	err := tx.QueryRowContext(ctx, `SELECT owner_id, scope FROM connections WHERE workspace_id = $1 AND id = $2`, m.WorkspaceID, cid).Scan(&owner, &scope)
	if errors.Is(err, sql.ErrNoRows) {
		return apiError{http.StatusNotFound, "no such connection"}
	}
	if err != nil {
		return err
	}
	if owner != m.PrincipalID && !(scope == "workspace" && isManager(m)) {
		return apiError{http.StatusForbidden, "only the connection's owner (or an admin, for workspace connections) can change its credential"}
	}
	return nil
}

// createToken issues a gateway token for the caller. It is shown once; only
// its hash is kept. A token works for this one gateway only (G01).
func (a *API) createToken(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	gid, ok := pathID(r, "gateway")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such gateway")
		return
	}
	var in struct {
		Name string `json:"name"`
		Days int    `json:"days"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Days == 0 {
		in.Days = defaultTokenDays
	}
	name, ok := cleanName(in.Name)
	switch {
	case !ok:
		writeErr(w, http.StatusBadRequest, "name must be 1 to 60 characters, for example the client it's for")
		return
	case in.Days < 1 || in.Days > maxTokenDays:
		writeErr(w, http.StatusBadRequest, "days must be 1 to 365")
		return
	case !m.Plan.GatewayAllowed(a.Now()):
		writeErr(w, http.StatusPaymentRequired, "the free month is over; gateway access needs a paid plan")
		return
	}
	token := TokenPrefix + randomToken()
	expires := a.Now().Add(time.Duration(in.Days) * 24 * time.Hour)
	var publicID string
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		d, err := DecideGateway(ctx, tx, m.WorkspaceID, m.PrincipalID, gid, a.Now())
		if err != nil {
			return err
		}
		if !d.Allowed {
			return apiError{http.StatusForbidden, "you don't have access to this gateway (" + d.Reason + ")"}
		}
		if err := tx.QueryRowContext(ctx, `SELECT public_id FROM gateways WHERE workspace_id = $1 AND id = $2`, m.WorkspaceID, gid).Scan(&publicID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO gateway_tokens (workspace_id, gateway_id, principal_id, token_hash, name, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6)`, m.WorkspaceID, gid, m.PrincipalID, hashToken(token), name, expires)
		return err
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"token": token, "url": a.SiteURL + "/mcp/" + publicID,
		"name": name, "expires_at": expires, "note": "Shown once. Send it as 'Authorization: Bearer <token>'."})
}

func (a *API) listTokens(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	type token struct {
		ID          int64      `json:"id"`
		GatewayID   int64      `json:"gateway_id"`
		PrincipalID int64      `json:"principal_id"`
		Name        string     `json:"name"`
		CreatedAt   time.Time  `json:"created_at"`
		ExpiresAt   time.Time  `json:"expires_at"`
		LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
		Revoked     bool       `json:"revoked"`
	}
	out := []token{}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, gateway_id, principal_id, name, created_at, expires_at, last_used_at, revoked_at IS NOT NULL
			FROM gateway_tokens WHERE workspace_id = $1 AND ($2 OR principal_id = $3) ORDER BY id`, m.WorkspaceID, m.Role != "member", m.PrincipalID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x token
			var used sql.NullTime
			if err := rows.Scan(&x.ID, &x.GatewayID, &x.PrincipalID, &x.Name, &x.CreatedAt, &x.ExpiresAt, &used, &x.Revoked); err != nil {
				return err
			}
			if used.Valid {
				x.LastUsedAt = &used.Time
			}
			out = append(out, x)
		}
		return rows.Err()
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

func (a *API) revokeToken(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	id, ok := pathID(r, "token")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such token")
		return
	}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE gateway_tokens SET revoked_at = now()
			WHERE workspace_id = $1 AND id = $2 AND revoked_at IS NULL AND (principal_id = $3 OR $4)`, m.WorkspaceID, id, m.PrincipalID, isManager(m))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return apiError{http.StatusNotFound, "no such token, or it's already revoked"}
		}
		return nil
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// usage: GET /api/v1/workspaces/{ws}/usage?days=7. Counts come from the
// invocation ledger. Members see their own calls; others see everyone's.
// est_tokens is an estimate of payload size, never a model bill (R15).
func (a *API) usage(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	days := 7
	if s := r.URL.Query().Get("days"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 90 {
			writeErr(w, http.StatusBadRequest, "days must be 1 to 90")
			return
		}
		days = n
	}
	type row struct {
		Day          string `json:"day"`
		PrincipalID  int64  `json:"principal_id"`
		ConnectionID int64  `json:"connection_id"`
		Tool         string `json:"tool"`
		State        string `json:"state"`
		Calls        int    `json:"calls"`
		EstTokens    int64  `json:"est_tokens"`
	}
	out := []row{}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT to_char(date_trunc('day', created_at), 'YYYY-MM-DD'), principal_id, connection_id, tool_name, state,
				count(*), COALESCE(sum(est_tokens), 0)
			FROM invocations WHERE workspace_id = $1 AND created_at > now() - make_interval(days => $2) AND ($3 OR principal_id = $4)
			GROUP BY 1, 2, 3, 4, 5 ORDER BY 1, 2, 3, 4, 5`, m.WorkspaceID, days, m.Role != "member", m.PrincipalID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x row
			if err := rows.Scan(&x.Day, &x.PrincipalID, &x.ConnectionID, &x.Tool, &x.State, &x.Calls, &x.EstTokens); err != nil {
				return err
			}
			out = append(out, x)
		}
		return rows.Err()
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "rows": out,
		"note": "est_tokens estimates MCP payload size (bytes / 4); it is not a model provider's bill"})
}

// DecideGateway loads what policy.EnterGateway needs. Run it inside
// InWorkspace.
func DecideGateway(ctx context.Context, tx *sql.Tx, workspaceID, principalID, gatewayID int64, now time.Time) (policy.Decision, error) {
	var p policy.Principal
	var status string
	err := tx.QueryRowContext(ctx, `SELECT role, status FROM principals WHERE workspace_id = $1 AND id = $2`, workspaceID, principalID).Scan(&p.Role, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return policy.Decision{}, apiError{http.StatusNotFound, "no such member"}
	}
	if err != nil {
		return policy.Decision{}, err
	}
	p.ID, p.Active = principalID, status == "active"
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(array_agg(group_id), '{}') FROM group_members WHERE workspace_id = $1 AND principal_id = $2`,
		workspaceID, principalID).Scan(pq.Array(&p.Groups)); err != nil {
		return policy.Decision{}, err
	}
	var kind string
	var owner sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT kind, owner_id FROM gateways WHERE workspace_id = $1 AND id = $2`, workspaceID, gatewayID).Scan(&kind, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return policy.Decision{}, apiError{http.StatusNotFound, "no such gateway"}
	}
	if err != nil {
		return policy.Decision{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, effect, COALESCE(principal_id, 0), COALESCE(group_id, 0), expires_at
		FROM access_grants WHERE workspace_id = $1 AND gateway_id = $2 AND connection_id IS NULL`, workspaceID, gatewayID)
	if err != nil {
		return policy.Decision{}, err
	}
	defer rows.Close()
	var grants []policy.Grant
	for rows.Next() {
		g := policy.Grant{GatewayID: gatewayID}
		var effect string
		var exp sql.NullTime
		if err := rows.Scan(&g.ID, &effect, &g.PrincipalID, &g.GroupID, &exp); err != nil {
			return policy.Decision{}, err
		}
		g.Deny = effect == "deny"
		if exp.Valid {
			t := exp.Time
			g.ExpiresAt = &t
		}
		grants = append(grants, g)
	}
	if err := rows.Err(); err != nil {
		return policy.Decision{}, err
	}
	gw := policy.Gateway{ID: gatewayID, Personal: kind == "personal", OwnerID: owner.Int64}
	return policy.EnterGateway(p, gw, grants, now), nil
}

// listApps shows the MCP clients holding OAuth access (ADR-0005), one row per
// refresh chain. oauth_tokens is read with the app's own role and an explicit
// workspace filter; member() has already checked the caller's membership.
// Members see their own apps; everyone else sees all of them.
func (a *API) listApps(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	type app struct {
		ID          int64     `json:"id"`
		ClientName  string    `json:"client_name"`
		GatewayID   int64     `json:"gateway_id"`
		PrincipalID int64     `json:"principal_id"`
		ConnectedAt time.Time `json:"connected_at"`
		LastRefresh time.Time `json:"last_refresh"`
	}
	out := []app{}
	rows, err := a.DB.QueryContext(r.Context(), `SELECT COALESCE(t.family_id, t.id), c.client_name, t.gateway_id, t.principal_id, min(t.created_at), max(t.created_at)
		FROM oauth_tokens t JOIN oauth_clients c ON c.client_id = t.client_id
		WHERE t.workspace_id = $1 AND ($2 OR t.principal_id = $3)
		GROUP BY 1, 2, 3, 4
		HAVING bool_or(t.revoked_at IS NULL AND t.rotated_at IS NULL AND t.refresh_expires_at > now())
		ORDER BY 6 DESC`, m.WorkspaceID, m.Role != "member", m.PrincipalID)
	if err != nil {
		a.fail(w, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var x app
		if err := rows.Scan(&x.ID, &x.ClientName, &x.GatewayID, &x.PrincipalID, &x.ConnectedAt, &x.LastRefresh); err != nil {
			a.fail(w, err)
			return
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": out})
}

// revokeApp ends an app's OAuth access: every token in its refresh chain.
// Owners and admins may revoke anyone's app.
func (a *API) revokeApp(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	id, ok := pathID(r, "app")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such app")
		return
	}
	res, err := a.DB.ExecContext(r.Context(), `UPDATE oauth_tokens SET revoked_at = now()
		WHERE workspace_id = $1 AND COALESCE(family_id, id) = $2 AND revoked_at IS NULL AND ($3 OR principal_id = $4)`,
		m.WorkspaceID, id, isManager(m), m.PrincipalID)
	if err != nil {
		a.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusNotFound, "no such app, or it's already revoked")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

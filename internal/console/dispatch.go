package console

// Strict call dispatch (GATEWAY_DISPATCH=strict): reviewing and approving a
// connection's tool schema, and asking for and deciding one-call approvals.
// With strict dispatch off, these routes answer 404 as if they didn't exist.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/mcpkg/mcpkg/internal/authn"
)

// approvalWindow is how long a denied call can be put up for approval, and
// how long the approval then stays usable.
const approvalWindow = "10 minutes"

func (a *API) dispatchRoutes() {
	ws := "/api/v1/workspaces/{ws}"
	a.mux.HandleFunc("GET "+ws+"/connections/{connection}/schema", a.strictOnly(a.member(a.readSchema)))
	a.mux.HandleFunc("POST "+ws+"/connections/{connection}/schema-refresh", a.strictOnly(a.member(a.refreshSchema)))
	a.mux.HandleFunc("POST "+ws+"/schema-approval", a.strictOnly(a.member(a.approveSchema)))
	a.mux.HandleFunc("POST "+ws+"/invocations/{invocation}/approval", a.strictOnly(a.member(a.requestApproval)))
	a.mux.HandleFunc("POST "+ws+"/approval-decision", a.strictOnly(a.member(a.decideApproval)))
}

func (a *API) strictOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.StrictDispatch {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}
}

// maySeeSchema: the owner subject (a shared credential's view) is for whoever
// manages the connection; a member subject only for that member, once they
// have connected their own credential.
func (a *API) maySeeSchema(ctx context.Context, tx *sql.Tx, m Member, cid int64, subject string) error {
	if subject == "owner" {
		return a.mayManageConnection(ctx, tx, m, cid)
	}
	if subject != "member:"+strconv.FormatInt(m.PrincipalID, 10) {
		return apiError{http.StatusForbidden, "only that member can see the tools their own account sees"}
	}
	var has bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM member_credentials
		WHERE workspace_id = $1 AND connection_id = $2 AND principal_id = $3)`, m.WorkspaceID, cid, m.PrincipalID).Scan(&has); err != nil {
		return err
	}
	if !has {
		return apiError{http.StatusNotFound, "connect your own account to this connection first"}
	}
	return nil
}

// readSchema returns the tools last observed through one credential
// subject, with the observed and approved digests.
func (a *API) readSchema(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	cid, ok := pathID(r, "connection")
	if !ok {
		writeErr(w, http.StatusNotFound, "connection not found")
		return
	}
	subject := r.URL.Query().Get("subject")
	if subject == "" {
		subject = "owner"
	}
	var definition, observed string
	var approved sql.NullString
	err := InWorkspace(r.Context(), a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		if err := a.maySeeSchema(r.Context(), tx, m, cid, subject); err != nil {
			return err
		}
		err := tx.QueryRowContext(r.Context(), `SELECT d.definition::text, r.observed_digest, r.approved_digest
			FROM schema_registry r JOIN schema_snapshots d ON d.workspace_id = r.workspace_id
				AND d.connection_id = r.connection_id AND d.subject = r.subject AND d.digest = r.observed_digest
			WHERE r.workspace_id = $1 AND r.connection_id = $2 AND r.subject = $3`, m.WorkspaceID, cid, subject).
			Scan(&definition, &observed, &approved)
		if errors.Is(err, sql.ErrNoRows) {
			return apiError{http.StatusNotFound, "no tools have been observed for this connection yet; refresh it first"}
		}
		return err
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"subject": subject, "tools": json.RawMessage(definition),
		"observed_digest": observed, "approved_digest": approved.String, "approved": approved.Valid && approved.String == observed})
}

// refreshSchema re-lists a shared connection's tools now, for review.
// Members' own views are recorded when they list tools at their gateway.
func (a *API) refreshSchema(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	cid, ok := pathID(r, "connection")
	if !ok {
		writeErr(w, http.StatusNotFound, "connection not found")
		return
	}
	if a.RefreshSchema == nil {
		writeErr(w, http.StatusServiceUnavailable, "tool discovery is off on this server")
		return
	}
	err := InWorkspace(r.Context(), a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		if err := a.mayManageConnection(r.Context(), tx, m, cid); err != nil {
			return err
		}
		var mode string
		if err := tx.QueryRowContext(r.Context(), `SELECT COALESCE(credential_mode, 'shared') FROM connections
			WHERE workspace_id = $1 AND id = $2`, m.WorkspaceID, cid).Scan(&mode); err != nil {
			return err
		}
		if mode == "per_member" {
			return apiError{http.StatusConflict, "this connection uses per-member accounts: each member's tools are recorded when they list them"}
		}
		return nil
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	if err := a.RefreshSchema(r.Context(), m.WorkspaceID, cid, m.PrincipalID); err != nil {
		writeErr(w, http.StatusBadGateway, "couldn't list this connection's tools right now")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// approveSchema approves the currently observed tools of one subject. The
// digest must be the observed one, so nobody approves tools they didn't see.
func (a *API) approveSchema(w http.ResponseWriter, r *http.Request, acct authn.Account, m Member) {
	var in struct {
		ConnectionID int64  `json:"connection_id"`
		Subject      string `json:"subject"`
		Digest       string `json:"digest"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Subject == "" || in.Digest == "" {
		writeErr(w, http.StatusBadRequest, "subject and digest are required")
		return
	}
	err := InWorkspace(r.Context(), a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		if err := a.maySeeSchema(r.Context(), tx, m, in.ConnectionID, in.Subject); err != nil {
			return err
		}
		res, err := tx.ExecContext(r.Context(), `UPDATE schema_registry SET approved_digest = $4, approved_by = $5, approved_at = now()
			WHERE workspace_id = $1 AND connection_id = $2 AND subject = $3 AND observed_digest = $4`,
			m.WorkspaceID, in.ConnectionID, in.Subject, in.Digest, m.PrincipalID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(apiError{http.StatusConflict, "the observed tools changed or were never seen; read the schema again"}, err)
		}
		// What may be called changed: calls admitted before this, and open
		// approvals, no longer match.
		if err := bumpEpoch(r.Context(), tx, m.WorkspaceID); err != nil {
			return err
		}
		return auditAppend(r.Context(), tx, acct, m, "schema.approve",
			map[string]any{"connection_id": in.ConnectionID, "subject": in.Subject, "digest": in.Digest})
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// requestApproval puts the caller's own call, denied as approval_required
// in the last ten minutes, up for approval. The approval is for that exact
// call: same gateway, token, connection, tool, arguments, approved schema
// and policy epoch.
func (a *API) requestApproval(w http.ResponseWriter, r *http.Request, acct authn.Account, m Member) {
	inv, ok := pathID(r, "invocation")
	if !ok {
		writeErr(w, http.StatusNotFound, "call not found")
		return
	}
	id := randomToken()
	err := InWorkspace(r.Context(), a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(r.Context(), `INSERT INTO call_approvals (id, workspace_id, principal_id, gateway_id, connection_id,
				invocation_id, tool_name, argument_digest, schema_digest, policy_epoch, oauth_token_id, gateway_token_id, expires_at)
			SELECT $1, workspace_id, principal_id, gateway_id, connection_id, id, tool_name, argument_digest, schema_digest,
				(authorization_snapshot->>'Epoch')::bigint, COALESCE(oauth_token_id, 0), COALESCE(token_id, 0),
				now() + interval '`+approvalWindow+`'
			FROM invocations
			WHERE workspace_id = $2 AND id = $3 AND principal_id = $4 AND state = 'denied' AND decision = 'approval_required'
				AND authorization_snapshot IS NOT NULL AND argument_digest IS NOT NULL AND schema_digest IS NOT NULL
				AND created_at > now() - interval '`+approvalWindow+`'
			ON CONFLICT DO NOTHING`, id, m.WorkspaceID, inv, m.PrincipalID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(apiError{http.StatusConflict, "this call can't be put up for approval: it isn't yours, didn't need approval, is too old, or was already put up"}, err)
		}
		return auditAppend(r.Context(), tx, acct, m, "approval.request", map[string]any{"invocation_id": inv})
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"approval_id": id, "invocation_id": inv})
}

// decideApproval lets an owner or admin approve or refuse an open approval,
// never their own, and only while the workspace's access rules are those
// the call was checked against.
func (a *API) decideApproval(w http.ResponseWriter, r *http.Request, acct authn.Account, m Member) {
	if !isManager(m) {
		writeErr(w, http.StatusForbidden, "only a workspace owner or admin can decide approvals")
		return
	}
	var in struct {
		ID    string `json:"id"`
		Allow bool   `json:"allow"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	err := InWorkspace(r.Context(), a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(r.Context(), `UPDATE call_approvals SET approved_by = $3,
				approved_at = CASE WHEN $4 THEN now() END, revoked_at = CASE WHEN $4 THEN NULL ELSE now() END
			WHERE workspace_id = $1 AND id = $2 AND principal_id <> $3 AND approved_at IS NULL AND revoked_at IS NULL
				AND consumed_by IS NULL AND expires_at > now()
				AND policy_epoch = (SELECT policy_epoch FROM workspaces WHERE id = $1)`, m.WorkspaceID, in.ID, m.PrincipalID, in.Allow)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(apiError{http.StatusConflict, "this approval is decided, expired, your own, or the access rules changed since the call"}, err)
		}
		// The approval id is a capability for one call: the audit trail keeps
		// the call, not the id.
		var inv int64
		if err := tx.QueryRowContext(r.Context(), `SELECT invocation_id FROM call_approvals WHERE workspace_id = $1 AND id = $2`,
			m.WorkspaceID, in.ID).Scan(&inv); err != nil {
			return err
		}
		return auditAppend(r.Context(), tx, acct, m, "approval.decide", map[string]any{"invocation_id": inv, "allow": in.Allow})
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

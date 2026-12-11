package gateway

// Strict call dispatch (GATEWAY_DISPATCH=strict; off by default). A call is
// admitted against a snapshot of everything that authorizes it: the
// caller's membership and token, the plan, the connection and its
// credential version, the approved tool schema and the access decision.
// The arguments must match the approved input schema; a tool whose grant
// requires approval needs an approval for this exact call; an
// Idempotency-Key stops a repeat; and the call reserves one unit of the
// member's and the workspace's daily budgets. Just before dispatch, the
// final gate recomputes the snapshot in the dispatch transaction and
// refuses the call if anything in it changed.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/audit"
	"github.com/mcpkg/mcpkg/internal/console"
	"github.com/mcpkg/mcpkg/internal/plan"
	"github.com/mcpkg/mcpkg/internal/policy"
	"github.com/mcpkg/mcpkg/internal/quota"
	"github.com/mcpkg/mcpkg/internal/strictjson"
	"github.com/mcpkg/mcpkg/internal/upstream"
)

// ArgumentKeySize is the length of GATEWAY_DIGEST_KEY.
const ArgumentKeySize = 32

// admissionTTL is how long an admitted call may wait for dispatch.
const admissionTTL = "2 minutes"

var errDigestKey = errors.New("gateway: strict dispatch needs a 32-byte GATEWAY_DIGEST_KEY")

// dispatchSnapshot is what a strict call was authorized against. It is
// stored with the invocation, and every field must still match at dispatch.
type dispatchSnapshot struct {
	Workspace, Principal, Gateway, Connection, Actor int64
	Epoch, ConnectionVersion, CredentialVersion      int64
	Token, OAuthToken, Grant                         int64
	RequireApproval                                  bool
	Endpoint, CredentialMode, Subject, SchemaDigest  string
}

// refusal is a strict-dispatch refusal whose text the caller may read.
type refusal struct{ reason, text string }

func (r *refusal) Error() string { return r.text }

func strictRefusal(reason, text string) error { return &refusal{reason: reason, text: text} }

// admission is the recorded outcome of admitting one call.
type admission struct {
	id     int64
	state  string // admitted or denied
	reason string
	limit  int64  // the daily limit that refused the call
	detail string // why the arguments don't match the schema
}

// strictHandler is handlerFor under strict dispatch: admit, dial, pass the
// final gate, call, record.
func (g *Gateway) strictHandler(c caller, conn connection, tool string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.Params.Arguments
		start := g.Now()
		a, err := g.admit(ctx, c, conn, tool, args)
		if err != nil {
			var r *refusal
			if errors.As(err, &r) {
				return errorResult(r.text), nil
			}
			g.logErr("strict admission", err)
			return errorResult("mcpkg couldn't record this call, so it was not sent."), nil
		}
		if a.state != "admitted" {
			return errorResult(strictDenial(a, conn)), nil
		}
		if conn.credentialMode == "per_member" {
			c.memberCredential = true // R6: the member's own credential, never the shared one
		}
		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		sess, err := g.dial(cctx, c, conn)
		if errors.Is(err, errSignIn) {
			g.finishStrict(c, a.id, "failed", "signin", len(args), 0, start)
			return errorResult("mcpkg's sign-in to " + conn.name + " has ended, so the call was not sent. Whoever manages this server needs to sign in again under Servers in the mcpkg console."), nil
		}
		if err != nil {
			g.finishStrict(c, a.id, "failed", "connect", len(args), 0, start)
			return errorResult("mcpkg couldn't reach the upstream server, so the call was not sent."), nil
		}
		defer func() { _ = sess.Close() }()
		if err := g.dispatchStrict(cctx, c, a.id); err != nil {
			g.finishStrict(c, a.id, "failed", "dispatch_gate", len(args), 0, start)
			var r *refusal
			if errors.As(err, &r) {
				return errorResult(r.text), nil
			}
			g.logErr("strict dispatch", err)
			return errorResult("The dispatch record could not be committed. The tool call was not sent."), nil
		}
		res, err := sess.CallTool(cctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			// It may or may not have run upstream: never retry automatically (M01).
			g.finishStrict(c, a.id, "unknown", "transport", len(args), 0, start)
			return errorResult("The upstream server didn't answer, so this call may or may not have run. It was not retried."), nil
		}
		out, _ := json.Marshal(res)
		class := ""
		if res.IsError {
			class = "tool_error"
		}
		g.finishStrict(c, a.id, "succeeded", class, len(args), len(out), start)
		return res, nil
	}
}

// strictDenial tells the caller why an admission was denied.
func strictDenial(a admission, conn connection) string {
	switch a.reason {
	case "approval_required":
		return fmt.Sprintf("Approval required for invocation %d. Request approval for it in the mcpkg console; once a workspace owner or admin approves it, "+
			"send the same call again with the header X-Mcpkg-Approval set to the approval id.", a.id)
	case "schema_approval_required":
		return "This connection's tools changed or haven't been approved yet, so the call was not sent. Ask a workspace owner or admin to review and approve them in the mcpkg console."
	case "tool_not_in_schema":
		return "This tool isn't in the approved tool list for this connection, so the call was not sent."
	case "invalid_arguments":
		return "The arguments don't match this tool's approved input schema, so the call was not sent: " + a.detail
	case console.ReasonDailyLimit:
		return fmt.Sprintf("Daily limit of %d calls reached; it resets at 00:00 UTC. Ask a workspace owner or admin to raise it.", a.limit)
	case "member_connect_required":
		if conn.kind == upstream.Kind {
			return "Per-member OAuth sign-in isn't available yet. An admin can switch this connection back to shared."
		}
		return "This connection uses per-member accounts. Connect your own account first (member_connect_required); the shared account is never used on your behalf."
	}
	return "Access denied (" + a.reason + "). Ask a workspace owner or admin for access."
}

// admit records the call as admitted or denied, in one transaction with its
// snapshot, budget reservations, idempotency record, audit event and outbox
// message. A refusal error means nothing was recorded.
func (g *Gateway) admit(ctx context.Context, c caller, conn connection, tool string, args []byte) (admission, error) {
	var a admission
	argDigest, err := g.argumentDigest(args)
	if errors.Is(err, errDigestKey) {
		return a, err
	}
	if err != nil {
		return a, strictRefusal("invalid_arguments", "The call's arguments must be one JSON object without repeated keys, so it was not sent.")
	}
	now := g.Now()
	err = g.inStrictTx(ctx, c, func(tx *sql.Tx, client string) error {
		s, d, err := g.snapshot(ctx, tx, c, conn.id, tool)
		if err != nil {
			return err
		}
		if conn.endpoint != s.Endpoint || conn.credentialMode != s.CredentialMode ||
			(s.CredentialMode != "per_member" && conn.credVersion != s.CredentialVersion) {
			return strictRefusal("connection_changed", "This connection changed while the call was being prepared, so it was not sent. Try again.")
		}
		key, err := g.idempotency(c, s, client, tool, argDigest)
		if err != nil {
			return err
		}
		if err := replayCheck(ctx, tx, s, key); err != nil {
			return err
		}
		a.state, a.reason = "admitted", d.Reason
		switch {
		case !d.Allowed:
			a.state = "denied"
		case s.CredentialMode == "per_member" && (conn.kind == upstream.Kind || s.CredentialVersion == 0):
			a.state, a.reason = "denied", "member_connect_required"
		case s.SchemaDigest == "":
			a.state, a.reason = "denied", "schema_approval_required"
		default:
			reason, detail, err := validateArguments(ctx, tx, s, tool, args)
			if err != nil {
				return err
			}
			if reason != "" {
				a.state, a.reason, a.detail = "denied", reason, detail
			} else if d.RequireApproval {
				ok, err := matchApproval(ctx, tx, c.approvalID, s, tool, argDigest, 0)
				if err != nil {
					return err
				}
				if !ok {
					a.state, a.reason = "denied", "approval_required"
				}
			}
		}
		raw, err := json.Marshal(s)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO invocations (workspace_id, gateway_id, connection_id, principal_id, token_id, tool_name,
				decision, grant_id, state, request_bytes, finished_at, authorization_snapshot, argument_digest, schema_digest, oauth_token_id)
			VALUES ($1, $2, $3, $4, NULLIF($5::bigint, 0), $6, $7, NULLIF($8::bigint, 0), $9, $10, CASE WHEN $9 = 'denied' THEN now() END,
				$11, $12, NULLIF($13, ''), NULLIF($14::bigint, 0)) RETURNING id`,
			s.Workspace, s.Gateway, s.Connection, s.Principal, s.Token, tool, a.reason, s.Grant, a.state, len(args),
			string(raw), argDigest, s.SchemaDigest, s.OAuthToken).Scan(&a.id); err != nil {
			return err
		}
		if a.state == "admitted" {
			limit, err := reserveStrict(ctx, tx, s, a.id, now)
			switch {
			case errors.Is(err, quota.ErrLimit):
				a.state, a.reason, a.limit = "denied", console.ReasonDailyLimit, limit
				if _, err := tx.ExecContext(ctx, `UPDATE invocations SET state = 'denied', decision = $3, finished_at = now()
					WHERE workspace_id = $1 AND id = $2`, s.Workspace, a.id, a.reason); err != nil {
					return err
				}
			case err != nil:
				return err
			default:
				if err := rememberKey(ctx, tx, s, key, a.id); err != nil {
					return err
				}
			}
		}
		ev, err := audit.Append(ctx, tx, audit.Event{
			ActorKind: "principal", ActorID: s.Principal, AccountID: s.Actor,
			WorkspaceID: s.Workspace, GatewayID: s.Gateway,
			Action: "gateway.call.admit", Decision: a.reason, Stage: a.state,
			Payload: map[string]any{"invocation_id": a.id, "connection_id": s.Connection, "tool": tool, "dispatch": "strict"},
		})
		if err != nil {
			return err
		}
		if a.state != "admitted" {
			return nil
		}
		return audit.Outbox(ctx, tx, ev, "gateway.call.admitted",
			map[string]any{"invocation_id": a.id, "workspace_id": s.Workspace, "gateway_id": s.Gateway,
				"connection_id": s.Connection, "tool": tool, "principal_id": s.Principal},
			"inv:"+strconv.FormatInt(a.id, 10))
	})
	return a, err
}

// dispatchStrict is the final gate: in the transaction that marks the call
// dispatched, it recomputes the snapshot and refuses the call unless
// nothing changed, consumes the call's approval, and checks its budget
// reservations. Only after this commits is the call sent.
func (g *Gateway) dispatchStrict(ctx context.Context, c caller, invID int64) error {
	return g.inStrictTx(ctx, c, func(tx *sql.Tx, _ string) error {
		var raw []byte
		var tool, argDigest string
		var fresh bool
		if err := tx.QueryRowContext(ctx, `SELECT authorization_snapshot, tool_name, argument_digest,
				created_at > now() - interval '`+admissionTTL+`'
			FROM invocations WHERE workspace_id = $1 AND id = $2 AND state = 'admitted' FOR UPDATE`, c.workspaceID, invID).
			Scan(&raw, &tool, &argDigest, &fresh); err != nil {
			return err
		}
		if !fresh {
			return strictRefusal("admission_expired", "This call waited too long between admission and dispatch, so it was not sent. Try again.")
		}
		var admitted dispatchSnapshot
		if err := json.Unmarshal(raw, &admitted); err != nil {
			return err
		}
		current, d, err := g.snapshot(ctx, tx, c, admitted.Connection, tool)
		if err != nil {
			return err
		}
		if current != admitted || !d.Allowed || current.SchemaDigest == "" {
			return strictRefusal("authorization_changed", "Access, the connection or its approved tools changed before dispatch, so the call was not sent.")
		}
		if current.RequireApproval {
			ok, err := matchApproval(ctx, tx, c.approvalID, current, tool, argDigest, invID)
			if err != nil {
				return err
			}
			if !ok {
				return strictRefusal("approval_required", "This call's approval was used or withdrawn before dispatch, so the call was not sent.")
			}
		}
		var reserved bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM usage_reservations p
				JOIN workspace_usage_reservations w ON w.workspace_id = p.workspace_id AND w.invocation_id = p.invocation_id
				WHERE p.workspace_id = $1 AND p.invocation_id = $2 AND p.state = 'reserved' AND w.state = 'reserved')`,
			c.workspaceID, invID).Scan(&reserved); err != nil {
			return err
		}
		if !reserved {
			return errors.New("gateway: the call's budget reservation is missing")
		}
		res, err := tx.ExecContext(ctx, `UPDATE invocations SET state = 'dispatched', dispatched_at = now()
			WHERE workspace_id = $1 AND id = $2 AND state = 'admitted'`, c.workspaceID, invID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(errors.New("gateway: invocation is not admitted"), err)
		}
		ev, err := audit.Append(ctx, tx, audit.Event{
			ActorKind: "principal", ActorID: c.principalID, AccountID: current.Actor,
			WorkspaceID: c.workspaceID, GatewayID: c.gatewayID,
			Action: "gateway.call.dispatch", Stage: "dispatched",
			Payload: map[string]any{"invocation_id": invID, "dispatch": "strict"},
		})
		if err != nil {
			return err
		}
		return audit.Outbox(ctx, tx, ev, "gateway.call.dispatched",
			map[string]any{"invocation_id": invID}, "dispatch:"+strconv.FormatInt(invID, 10))
	})
}

// finishStrict records a strict call's outcome and settles its budget
// reservations in the same transaction: a call that may have reached the
// provider is charged, one that never left mcpkg is released.
func (g *Gateway) finishStrict(c caller, invID int64, state, class string, reqBytes, respBytes int, start time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	est := (reqBytes + respBytes) / 4
	err := console.InWorkspace(ctx, g.DB, c.workspaceID, func(tx *sql.Tx) error {
		var previous string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM invocations WHERE workspace_id = $1 AND id = $2 FOR UPDATE`,
			c.workspaceID, invID).Scan(&previous); err != nil {
			return err
		}
		if previous != "admitted" && previous != "dispatched" {
			return errors.New("gateway: terminal transition rejected")
		}
		charge := previous == "dispatched"
		if err := settleWorkspace(ctx, tx, c.workspaceID, invID, charge); err != nil {
			return err
		}
		if err := quota.Finish(ctx, tx, c.workspaceID, invID, charge); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE invocations SET state = $1, error_class = $2, request_bytes = $3, response_bytes = $4,
			est_tokens = $5, duration_ms = $6, finished_at = now() WHERE workspace_id = $7 AND id = $8`,
			state, class, reqBytes, respBytes, est, int(g.Now().Sub(start)/time.Millisecond), c.workspaceID, invID); err != nil {
			return err
		}
		ev, err := audit.Append(ctx, tx, audit.Event{ActorKind: "principal", ActorID: c.principalID,
			WorkspaceID: c.workspaceID, GatewayID: c.gatewayID, Action: "gateway.call.finish", Stage: state, Outcome: state, ErrorClass: class,
			Payload: map[string]any{"invocation_id": invID, "request_bytes": reqBytes, "response_bytes": respBytes}})
		if err != nil {
			return err
		}
		return audit.Outbox(ctx, tx, ev, "gateway.call.finished", map[string]any{}, "finish:"+strconv.FormatInt(invID, 10))
	})
	if err != nil {
		g.logErr("finish call", err)
	}
}

// inStrictTx runs fn in one transaction. As the runtime role, it first
// re-checks an OAuth caller's token and finds its client (a helper the
// tenant role may not call); then it scopes the transaction to the
// workspace for fn. client names who sent the call, for Idempotency-Key
// scoping.
func (g *Gateway) inStrictTx(ctx context.Context, c caller, fn func(tx *sql.Tx, client string) error) error {
	tx, err := g.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	client := "gateway-token:" + strconv.FormatInt(c.tokenID, 10)
	if c.oauthTokenID > 0 {
		var id sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT mcpkg_oauth_token_client($1)`, c.oauthTokenID).Scan(&id); err != nil {
			return err
		}
		if !id.Valid {
			return strictRefusal("token_revoked", "Your sign-in to this gateway has ended or was revoked, so the call was not sent. Sign in again.")
		}
		client = "oauth-client:" + id.String
	}
	if err := console.InWorkspaceTx(ctx, tx, c.workspaceID, func(tx *sql.Tx) error { return fn(tx, client) }); err != nil {
		return err
	}
	return tx.Commit()
}

// snapshot reads, inside the caller's workspace transaction, everything a
// strict call is authorized against. Refusals mean the call can't be
// admitted at all; a denial is left to the returned decision and fields.
func (g *Gateway) snapshot(ctx context.Context, tx *sql.Tx, c caller, cid int64, tool string) (dispatchSnapshot, policy.Decision, error) {
	s := dispatchSnapshot{Workspace: c.workspaceID, Principal: c.principalID, Gateway: c.gatewayID, Connection: cid,
		Token: c.tokenID, OAuthToken: c.oauthTokenID}
	var d policy.Decision
	var active bool
	var status, custodyMode string
	var p plan.Workspace
	var paidUntil sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(p.account_id, 0), p.status = 'active', w.policy_epoch,
			w.trial_ends_at, w.paid_seat_blocks, w.paid_until,
			cn.version, cn.endpoint_url, COALESCE(cn.credential_mode, 'shared'), cn.custody_mode, cn.status
		FROM principals p
		JOIN workspaces w ON w.id = p.workspace_id
		JOIN connections cn ON cn.workspace_id = p.workspace_id AND cn.id = $3
		WHERE p.workspace_id = $1 AND p.id = $2`, c.workspaceID, c.principalID, cid).
		Scan(&s.Actor, &active, &s.Epoch, &p.TrialEndsAt, &p.PaidBlocks, &paidUntil,
			&s.ConnectionVersion, &s.Endpoint, &s.CredentialMode, &custodyMode, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return s, d, strictRefusal("not_found", "This connection, or your membership of its workspace, is gone, so the call was not sent.")
	}
	if err != nil {
		return s, d, err
	}
	p.PaidUntil = paidUntil.Time
	switch {
	case !active:
		return s, d, strictRefusal(policy.ReasonInactive, "Your membership of this workspace isn't active, so the call was not sent.")
	case !p.GatewayAllowed(g.Now()):
		return s, d, strictRefusal("plan_required", "This workspace's free month is over, so its tools can't be used until it has a paid plan.")
	case status != "ready" || custodyMode != "managed":
		return s, d, strictRefusal("connection_unavailable", "This connection isn't ready for calls through mcpkg, so the call was not sent.")
	}
	switch {
	case s.Token > 0:
		var live bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_tokens WHERE workspace_id = $1 AND id = $2
				AND principal_id = $3 AND gateway_id = $4 AND revoked_at IS NULL AND expires_at > now())`,
			s.Workspace, s.Token, s.Principal, s.Gateway).Scan(&live); err != nil {
			return s, d, err
		}
		if !live {
			return s, d, strictRefusal("token_revoked", "This gateway token was revoked or has expired, so the call was not sent.")
		}
	case s.OAuthToken == 0:
		return s, d, errors.New("gateway: strict dispatch needs the caller's token")
	}
	if s.CredentialMode == "per_member" {
		s.Subject = "member:" + strconv.FormatInt(s.Principal, 10)
		err = tx.QueryRowContext(ctx, `SELECT version FROM member_credentials
			WHERE workspace_id = $1 AND connection_id = $2 AND principal_id = $3`, s.Workspace, cid, s.Principal).Scan(&s.CredentialVersion)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil // no credential of the member's own: admission denies member_connect_required
		}
	} else {
		s.Subject = "owner"
		err = tx.QueryRowContext(ctx, `SELECT version FROM connection_credentials WHERE workspace_id = $1 AND connection_id = $2`,
			s.Workspace, cid).Scan(&s.CredentialVersion)
		if errors.Is(err, sql.ErrNoRows) {
			return s, d, strictRefusal("connection_unavailable", "This connection has no credential, so the call was not sent.")
		}
	}
	if err != nil {
		return s, d, err
	}
	err = tx.QueryRowContext(ctx, `SELECT approved_digest FROM schema_registry WHERE workspace_id = $1 AND connection_id = $2
		AND subject = $3 AND approved_digest = observed_digest`, s.Workspace, cid, s.Subject).Scan(&s.SchemaDigest)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return s, d, err
	}
	if d, err = console.DecideCall(ctx, tx, c.workspaceID, c.principalID, c.gatewayID, cid, tool, g.Now()); err != nil {
		return s, d, err
	}
	s.Grant, s.RequireApproval = d.GrantID, d.Allowed && d.RequireApproval
	return s, d, nil
}

// argumentDigest keys the canonical form of a call's arguments: the same
// object always digests the same, whatever its key order or spacing.
func (g *Gateway) argumentDigest(args []byte) (string, error) {
	if len(g.ArgumentKey) != ArgumentKeySize {
		return "", errDigestKey
	}
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte("{}")
	}
	canonical, err := strictjson.Canonical(trimmed, 1<<20)
	if err != nil {
		return "", err
	}
	return "hmac-sha256-v1:" + g.keyedDigest("mcpkg-call-args-v1", canonical), nil
}

func (g *Gateway) keyedDigest(label string, data []byte) string {
	m := hmac.New(sha256.New, g.ArgumentKey)
	_, _ = m.Write([]byte(label))
	_, _ = m.Write([]byte{0})
	_, _ = m.Write(data)
	return hex.EncodeToString(m.Sum(nil))
}

// dedupe is an Idempotency-Key as stored: keyed digests only.
type dedupe struct{ key, binding, gateway, client string }

func (g *Gateway) idempotency(c caller, s dispatchSnapshot, client, tool, argDigest string) (dedupe, error) {
	var d dedupe
	raw := c.idempotencyKey
	if raw == "" {
		return d, nil
	}
	if len(raw) < 8 || len(raw) > 128 || strings.IndexFunc(raw, func(r rune) bool { return r < 0x21 || r > 0x7e }) >= 0 {
		return d, strictRefusal("invalid_idempotency_key", "An Idempotency-Key must be 8 to 128 visible ASCII characters, so the call was not sent.")
	}
	d.gateway = "workspace-gateway:" + strconv.FormatInt(s.Gateway, 10)
	if c.ownerGatewayID > 0 {
		d.gateway = "owner-gateway:" + strconv.FormatInt(c.ownerGatewayID, 10)
	}
	d.client = client
	d.key = g.keyedDigest("mcpkg-idempotency-v1", []byte(raw))
	binding, err := json.Marshal([]any{s.Connection, tool, argDigest})
	if err != nil {
		return d, err
	}
	d.binding = g.keyedDigest("mcpkg-call-binding-v1", binding)
	return d, nil
}

// replayCheck refuses a call whose Idempotency-Key was already used: the
// same call is answered with the first one's invocation and state (results
// are not kept, so it is never sent again); a different call is refused.
func replayCheck(ctx context.Context, tx *sql.Tx, s dispatchSnapshot, d dedupe) error {
	if d.key == "" {
		return nil
	}
	var id int64
	var binding, state string
	err := tx.QueryRowContext(ctx, `SELECT k.invocation_id, k.binding_digest, i.state FROM invocation_idempotency k
		JOIN invocations i ON i.workspace_id = k.workspace_id AND i.id = k.invocation_id
		WHERE k.workspace_id = $1 AND k.principal_id = $2 AND k.gateway_scope = $3 AND k.client_scope = $4 AND k.key_digest = $5`,
		s.Workspace, s.Principal, d.gateway, d.client, d.key).Scan(&id, &binding, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if binding != d.binding {
		return strictRefusal("idempotency_key_reused", "This Idempotency-Key was already used for a different call, so this one was not sent.")
	}
	return strictRefusal("replayed", fmt.Sprintf("Invocation %d already exists with state %s, so this repeat was not sent again (results are not kept).", id, state))
}

func rememberKey(ctx context.Context, tx *sql.Tx, s dispatchSnapshot, d dedupe, invID int64) error {
	if d.key == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO invocation_idempotency (workspace_id, principal_id, gateway_scope, client_scope,
		key_digest, binding_digest, invocation_id) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		s.Workspace, s.Principal, d.gateway, d.client, d.key, d.binding, invID)
	return err
}

// matchApproval finds an approved, unused, unexpired approval for exactly
// this call. With consume, it marks the approval used by that invocation.
func matchApproval(ctx context.Context, tx *sql.Tx, id string, s dispatchSnapshot, tool, argDigest string, consume int64) (bool, error) {
	if id == "" {
		return false, nil
	}
	q := `SELECT id FROM call_approvals WHERE id = $1 AND workspace_id = $2 AND principal_id = $3 AND gateway_id = $4
		AND connection_id = $5 AND tool_name = $6 AND argument_digest = $7 AND schema_digest = $8 AND policy_epoch = $9
		AND oauth_token_id = $10 AND gateway_token_id = $11 AND approved_at IS NOT NULL AND consumed_by IS NULL
		AND revoked_at IS NULL AND expires_at > now()`
	if consume > 0 {
		q += ` FOR UPDATE`
	}
	var found string
	err := tx.QueryRowContext(ctx, q, id, s.Workspace, s.Principal, s.Gateway, s.Connection, tool, argDigest, s.SchemaDigest,
		s.Epoch, s.OAuthToken, s.Token).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if consume > 0 {
		res, err := tx.ExecContext(ctx, `UPDATE call_approvals SET consumed_by = $3
			WHERE workspace_id = $1 AND id = $2 AND consumed_by IS NULL`, s.Workspace, found, consume)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, err
		}
		return n == 1, nil
	}
	return true, nil
}

// reserveStrict reserves one unit of the workspace's and the principal's
// daily budgets for an admitted call. When either is spent it undoes both
// and returns quota.ErrLimit with the limit that refused the call.
func reserveStrict(ctx context.Context, tx *sql.Tx, s dispatchSnapshot, invID int64, now time.Time) (int64, error) {
	var wsLimit, limit int64
	if err := tx.QueryRowContext(ctx, `SELECT w.logical_daily_limit,
			LEAST(w.logical_daily_limit, COALESCE(p.logical_daily_limit, w.logical_daily_limit),
				COALESCE(p.daily_call_limit, w.logical_daily_limit))
		FROM principals p JOIN workspaces w ON w.id = p.workspace_id
		WHERE p.workspace_id = $1 AND p.id = $2`, s.Workspace, s.Principal).Scan(&wsLimit, &limit); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `SAVEPOINT strict_budget`); err != nil {
		return 0, err
	}
	hit, err := wsLimit, reserveWorkspace(ctx, tx, s.Workspace, invID, now)
	if err == nil {
		hit, err = limit, quota.Reserve(ctx, tx, s.Workspace, s.Principal, invID, 1, limit, now)
	}
	if errors.Is(err, quota.ErrLimit) {
		if _, rerr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT strict_budget`); rerr != nil {
			return 0, rerr
		}
		return hit, quota.ErrLimit
	}
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `RELEASE SAVEPOINT strict_budget`)
	return 0, err
}

func reserveWorkspace(ctx context.Context, tx *sql.Tx, ws, invID int64, now time.Time) error {
	day := now.UTC().Format("2006-01-02")
	if _, err := tx.ExecContext(ctx, `INSERT INTO workspace_usage_buckets (workspace_id, day) VALUES ($1, $2)
		ON CONFLICT DO NOTHING`, ws, day); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE workspace_usage_buckets b SET reserved_units = b.reserved_units + 1
		FROM workspaces w WHERE b.workspace_id = $1 AND b.day = $2 AND w.id = b.workspace_id
		AND b.used_units + b.reserved_units < w.logical_daily_limit`, ws, day)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return quota.ErrLimit
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO workspace_usage_reservations (workspace_id, invocation_id, day)
		VALUES ($1, $2, $3)`, ws, invID, day)
	return err
}

func settleWorkspace(ctx context.Context, tx *sql.Tx, ws, invID int64, charge bool) error {
	var day, state string
	if err := tx.QueryRowContext(ctx, `SELECT day::text, state FROM workspace_usage_reservations
		WHERE workspace_id = $1 AND invocation_id = $2 FOR UPDATE`, ws, invID).Scan(&day, &state); err != nil {
		return err
	}
	target, units := "released", 0
	if charge {
		target, units = "settled", 1
	}
	if state == target {
		return nil
	}
	if state != "reserved" {
		return errors.New("gateway: workspace budget reservation conflict")
	}
	res, err := tx.ExecContext(ctx, `UPDATE workspace_usage_buckets SET reserved_units = reserved_units - 1,
		used_units = used_units + $3 WHERE workspace_id = $1 AND day = $2 AND reserved_units > 0`, ws, day, units)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("gateway: workspace budget is inconsistent")
	}
	_, err = tx.ExecContext(ctx, `UPDATE workspace_usage_reservations SET state = $3
		WHERE workspace_id = $1 AND invocation_id = $2`, ws, invID, target)
	return err
}

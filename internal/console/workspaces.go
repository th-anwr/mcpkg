package console

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/plan"
)

const (
	maxOwnedWorkspaces = 10
	inviteTTL          = 7 * 24 * time.Hour
)

var errNoSeats = errors.New("no free seats")

type planView struct {
	State             string    `json:"state"` // trial, active or lapsed
	SeatsUsed         int       `json:"seats_used"`
	SeatLimit         int       `json:"seat_limit"`
	TrialEndsAt       time.Time `json:"trial_ends_at"`
	MonthlyPriceCents int       `json:"monthly_price_cents"` // what this many members cost after the trial
}

func (a *API) planView(p plan.Workspace, members int) planView {
	now := a.Now()
	return planView{State: string(p.State(now)), SeatsUsed: members, SeatLimit: p.SeatLimit(now),
		TrialEndsAt: p.TrialEndsAt, MonthlyPriceCents: plan.MonthlyCents(members)}
}

// me: GET /api/v1/me. Account-level: lists only workspaces where the caller
// is an active member.
func (a *API) me(w http.ResponseWriter, r *http.Request, acct authn.Account) {
	rows, err := a.DB.QueryContext(r.Context(), `SELECT public_id, name, role, trial_ends_at, paid_seat_blocks, paid_until, members
		FROM mcpkg_my_workspaces($1)`, acct.ID)
	if err != nil {
		a.fail(w, err)
		return
	}
	defer rows.Close()
	type workspace struct {
		ID   string   `json:"id"`
		Name string   `json:"name"`
		Role string   `json:"role"`
		Plan planView `json:"plan"`
	}
	list := []workspace{}
	for rows.Next() {
		var ws workspace
		var p plan.Workspace
		var paidUntil sql.NullTime
		var members int
		if err := rows.Scan(&ws.ID, &ws.Name, &ws.Role, &p.TrialEndsAt, &p.PaidBlocks, &paidUntil, &members); err != nil {
			a.fail(w, err)
			return
		}
		p.PaidUntil = paidUntil.Time
		ws.Plan = a.planView(p, members)
		list = append(list, ws)
	}
	if err := rows.Err(); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"account":    map[string]string{"name": acct.Name, "email": acct.Email, "provider": acct.IDP},
		"workspaces": list,
	})
}

// provisionOwnerGateway: POST /api/v1/me/owner-gateway (M3, ADR-0014). One
// canonical owner gateway per account, idempotent under a race: the SECURITY
// DEFINER helper upserts on the unique owner key and attaches every workspace
// the account owns.
func (a *API) provisionOwnerGateway(w http.ResponseWriter, r *http.Request, acct authn.Account) {
	var pub string
	var created bool
	err := a.DB.QueryRowContext(r.Context(), `SELECT public_id, created FROM mcpkg_owner_gateway_provision($1)`, acct.ID).
		Scan(&pub, &created)
	if err != nil {
		a.respondErr(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{"public_id": pub})
}

// createWorkspace: POST /api/v1/workspaces {"name"}. The caller becomes its
// owner, the free month starts (ADR-0001), and the workspace gets its default
// gateway (ADR-0007).
func (a *API) createWorkspace(w http.ResponseWriter, r *http.Request, acct authn.Account) {
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 80 {
		writeErr(w, http.StatusBadRequest, "name must be 1 to 80 characters")
		return
	}
	ctx := r.Context()
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		a.fail(w, err)
		return
	}
	defer tx.Rollback()
	var owned int64
	if err := tx.QueryRowContext(ctx, `SELECT mcpkg_owned_workspace_count($1)`, acct.ID).Scan(&owned); err != nil {
		a.fail(w, err)
		return
	}
	if owned >= maxOwnedWorkspaces {
		writeErr(w, http.StatusConflict, "you already own the maximum number of workspaces")
		return
	}
	p := plan.NewTrial(a.Now())
	// ADR-0009: workspace and owner principal are created by a SECURITY
	// DEFINER helper, because both tables are row-level secured and no
	// workspace scope exists yet.
	var wsID int64
	var pub string
	if err := tx.QueryRowContext(ctx, `SELECT workspace_id, public_id FROM mcpkg_workspace_create($1, $2, $3)`,
		acct.ID, name, p.TrialEndsAt).Scan(&wsID, &pub); err != nil {
		a.fail(w, err)
		return
	}
	// The default gateway and its grant rows are workspace-scoped: switch to
	// the tenant role for the rest of the transaction.
	if err := InWorkspaceTx(ctx, tx, wsID, func(tx *sql.Tx) error {
		_, _, err := defaultGateway(ctx, tx, wsID, name)
		return err
	}); err != nil {
		a.fail(w, err)
		return
	}
	// Audit in the same transaction (ADR-0011).
	if err := auditAppend(ctx, tx, acct, Member{WorkspaceID: wsID}, "workspace.create",
		map[string]any{"public_id": pub}); err != nil {
		a.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": pub, "name": name, "role": "owner", "plan": a.planView(p, 1)})
}

// workspace: GET /api/v1/workspaces/{ws}. The default gateway and its URL;
// members, with what each may call through it and today's calls; and open
// invitations for owners and admins. Members see their own tools and calls,
// not other people's.
func (a *API) workspace(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	type member struct {
		ID         int64           `json:"id"`
		Kind       string          `json:"kind"` // member or service
		Role       string          `json:"role"`
		Name       string          `json:"name"`
		Email      string          `json:"email,omitempty"`
		You        bool            `json:"you"`
		DailyLimit *int64          `json:"daily_call_limit"`
		CallsToday int64           `json:"calls_today"`
		LastCallAt *time.Time      `json:"last_call_at,omitempty"`
		Tools      json.RawMessage `json:"tools,omitempty"` // [{"connection_id", "tool", "expires_at"}] on the default gateway
	}
	type invite struct {
		ID              int64           `json:"id"`
		Role            string          `json:"role"`
		Email           string          `json:"email,omitempty"`
		Tools           json.RawMessage `json:"tools"`
		DailyLimit      *int64          `json:"daily_limit"`
		AccessExpiresAt *time.Time      `json:"access_expires_at,omitempty"`
		ExpiresAt       time.Time       `json:"expires_at"`
	}
	type gateway struct {
		ID       int64  `json:"id"`
		PublicID string `json:"public_id"`
		URL      string `json:"url"`
	}
	var gw gateway
	members, invites := []member{}, []invite{}
	now := a.Now()
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		var err error
		if gw.ID, gw.PublicID, err = defaultGateway(ctx, tx, m.WorkspaceID, m.Name); err != nil {
			return err
		}
		gw.URL = a.gatewayURL(gw.PublicID)
		rows, err := tx.QueryContext(ctx, `SELECT p.id, p.kind, p.role, COALESCE(NULLIF(acc.display_name, ''), p.name), COALESCE(acc.email, ''), p.daily_call_limit,
				(SELECT count(*) FROM invocations i WHERE i.workspace_id = p.workspace_id AND i.principal_id = p.id AND i.created_at >= $2 AND i.state <> 'denied'),
				(SELECT max(i.created_at) FROM invocations i WHERE i.workspace_id = p.workspace_id AND i.principal_id = p.id),
				COALESCE((SELECT jsonb_agg(jsonb_build_object('connection_id', ag.connection_id, 'tool', ag.tool_name, 'expires_at', ag.expires_at)
						ORDER BY ag.connection_id, ag.tool_name)
					FROM access_grants ag WHERE ag.workspace_id = p.workspace_id AND ag.principal_id = p.id AND ag.effect = 'allow'
						AND ag.gateway_id = $3 AND ag.connection_id IS NOT NULL AND (ag.expires_at IS NULL OR ag.expires_at > $4)), '[]')
			FROM principals p LEFT JOIN accounts acc ON acc.id = p.account_id
			WHERE p.workspace_id = $1 AND p.status = 'active' ORDER BY p.id`, m.WorkspaceID, dayStart(now), gw.ID, now)
		if err != nil {
			return err
		}
		for rows.Next() {
			var x member
			var limit sql.NullInt64
			var last sql.NullTime
			var tools []byte
			if err := rows.Scan(&x.ID, &x.Kind, &x.Role, &x.Name, &x.Email, &limit, &x.CallsToday, &last, &tools); err != nil {
				rows.Close()
				return err
			}
			x.You = x.ID == m.PrincipalID
			if x.You || isManager(m) || m.Role == "auditor" {
				x.Tools = tools
				if limit.Valid {
					x.DailyLimit = &limit.Int64
				}
				if last.Valid {
					x.LastCallAt = &last.Time
				}
			} else {
				x.CallsToday = 0
			}
			members = append(members, x)
		}
		rows.Close()
		if err := rows.Err(); err != nil || !isManager(m) {
			return err
		}
		rows, err = tx.QueryContext(ctx, `SELECT id, role, COALESCE(email, ''), tools, daily_limit, access_expires_at, expires_at FROM invitations
			WHERE workspace_id = $1 AND accepted_at IS NULL AND declined_at IS NULL AND expires_at > $2 ORDER BY id`, m.WorkspaceID, now)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x invite
			var limit sql.NullInt64
			var ends sql.NullTime
			var tools []byte
			if err := rows.Scan(&x.ID, &x.Role, &x.Email, &tools, &limit, &ends, &x.ExpiresAt); err != nil {
				return err
			}
			x.Tools = tools
			if limit.Valid {
				x.DailyLimit = &limit.Int64
			}
			if ends.Valid {
				x.AccessExpiresAt = &ends.Time
			}
			invites = append(invites, x)
		}
		return rows.Err()
	})
	if err != nil {
		a.fail(w, err)
		return
	}
	seats := 0
	for _, x := range members {
		if x.Kind == "member" {
			seats++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": m.PublicID, "name": m.Name, "role": m.Role, "gateway": gw,
		"plan": a.planView(m.Plan, seats), "members": members, "invites": invites})
}

// createInvite: POST /api/v1/workspaces/{ws}/invites {"role"}. Returns a
// one-time link; only a hash of its token is stored. Open invitations count
// against the seat limit.
func (a *API) createInvite(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	if m.Role != "owner" && m.Role != "admin" {
		writeErr(w, http.StatusForbidden, "only owners and admins can invite")
		return
	}
	var in struct {
		Role string `json:"role"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Role == "" {
		in.Role = "member"
	}
	switch {
	case in.Role != "admin" && in.Role != "member" && in.Role != "auditor":
		writeErr(w, http.StatusBadRequest, "role must be admin, member or auditor")
		return
	case in.Role == "admin" && m.Role != "owner":
		writeErr(w, http.StatusForbidden, "only owners can invite admins")
		return
	}
	token, expires := randomToken(), a.Now().Add(inviteTTL)
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		var taken int
		if err := tx.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM principals WHERE workspace_id = $1 AND kind = 'member' AND status = 'active') +
			(SELECT count(*) FROM invitations WHERE workspace_id = $1 AND accepted_at IS NULL AND declined_at IS NULL AND expires_at > now())`,
			m.WorkspaceID).Scan(&taken); err != nil {
			return err
		}
		if !m.Plan.CanAddMember(a.Now(), taken) {
			return errNoSeats
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO invitations (workspace_id, token_hash, role, created_by, expires_at) VALUES ($1, $2, $3, $4, $5)`,
			m.WorkspaceID, hashToken(token), in.Role, m.PrincipalID, expires)
		return err
	})
	if errors.Is(err, errNoSeats) {
		writeErr(w, http.StatusConflict, "no free seats: every seat is taken by a member or an open invitation")
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	// The token travels in the fragment, which browsers never send to the
	// server, so it stays out of access logs and Referer headers.
	writeJSON(w, http.StatusCreated, map[string]any{"url": a.SiteURL + "/invite#" + token, "role": in.Role, "expires_at": expires})
}

// acceptInvite: POST /api/v1/invites/accept {"token"}, from an invitation
// link. Account-level: the caller isn't a member yet.
func (a *API) acceptInvite(w http.ResponseWriter, r *http.Request, acct authn.Account) {
	var in struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	a.accept(w, r, acct, `mcpkg_invitation_by_hash($1)`, hashToken(in.Token))
}

// errAlreadyMember ends the accept transaction without failing it: the caller
// was already a member, which is a normal outcome.
var errAlreadyMember = errors.New("already a member")

// accept takes up the invitation the resolver finds. The invitation and
// workspace rows are locked through SECURITY DEFINER helpers (ADR-0009), so
// two people can't take the last seat at once. An invitation for an email
// address can be accepted only by an account with that verified address; it
// brings the tools and limit it was shared with (ADR-0007).
func (a *API) accept(w http.ResponseWriter, r *http.Request, acct authn.Account, resolver string, args ...any) {
	ctx := r.Context()
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		a.fail(w, err)
		return
	}
	defer tx.Rollback()
	var (
		invID, wsID, createdBy int64
		role, pub, wsName      string
		expires                time.Time
		accepted, declined     sql.NullTime
		email                  sql.NullString
		toolsJSON              []byte
		dailyLimit             sql.NullInt64
		accessEnds             sql.NullTime
		p                      plan.Workspace
		paidUntil              sql.NullTime
	)
	err = tx.QueryRowContext(ctx, `SELECT id, workspace_id, role, created_by, expires_at, accepted_at, declined_at,
			email, tools, daily_limit, access_expires_at FROM `+resolver, args...).
		Scan(&invID, &wsID, &role, &createdBy, &expires, &accepted, &declined, &email, &toolsJSON, &dailyLimit, &accessEnds)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "invitation not found")
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	err = tx.QueryRowContext(ctx, `SELECT public_id, name, trial_ends_at, paid_seat_blocks, paid_until FROM mcpkg_workspace_for_update($1)`, wsID).
		Scan(&pub, &wsName, &p.TrialEndsAt, &p.PaidBlocks, &paidUntil)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "invitation not found")
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	p.PaidUntil = paidUntil.Time
	switch {
	case accepted.Valid || declined.Valid || !a.Now().Before(expires):
		writeErr(w, http.StatusGone, "this invitation has expired or was already used")
		return
	case email.Valid && acct.Email == "":
		writeErr(w, http.StatusForbidden, "this invitation is for an email address, and your sign-in didn't share a verified one; sign in with the address it was sent to")
		return
	case email.Valid && !strings.EqualFold(acct.Email, email.String):
		writeErr(w, http.StatusForbidden, "this invitation is for a different email address; sign in with the address it was sent to")
		return
	}
	var tools []shareTool
	if err := json.Unmarshal(toolsJSON, &tools); err != nil {
		a.fail(w, err)
		return
	}
	err = InWorkspaceTx(ctx, tx, wsID, func(tx *sql.Tx) error {
		var pid int64
		var current string
		err := tx.QueryRowContext(ctx, `SELECT id, role FROM principals WHERE workspace_id = $1 AND account_id = $2 AND status = 'active'`, wsID, acct.ID).Scan(&pid, &current)
		switch {
		case err == nil && !email.Valid:
			return errAlreadyMember
		case err == nil:
			role = current // a share for someone already here changes their tools only
		case errors.Is(err, sql.ErrNoRows):
			// This invitation's own seat was reserved when it was created, so
			// count members only.
			var members int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM principals WHERE workspace_id = $1 AND kind = 'member' AND status = 'active'`, wsID).Scan(&members); err != nil {
				return err
			}
			if !p.CanAddMember(a.Now(), members) {
				return errNoSeats
			}
			if err := tx.QueryRowContext(ctx, `INSERT INTO principals (workspace_id, kind, account_id, role) VALUES ($1, 'member', $2, $3)
				ON CONFLICT (workspace_id, account_id) DO UPDATE SET status = 'active', role = EXCLUDED.role, daily_call_limit = NULL RETURNING id`,
				wsID, acct.ID, role).Scan(&pid); err != nil {
				return err
			}
		default:
			return err
		}
		if email.Valid && role == "member" {
			gwID, _, err := defaultGateway(ctx, tx, wsID, wsName)
			if err != nil {
				return err
			}
			var ends *time.Time
			if accessEnds.Valid {
				ends = &accessEnds.Time
			}
			var limit *int
			if dailyLimit.Valid {
				n := int(dailyLimit.Int64)
				limit = &n
			}
			if err := applyShare(ctx, tx, wsID, pid, createdBy, gwID, tools, ends, limit); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE invitations SET accepted_by = $1, accepted_at = now() WHERE id = $2`, pid, invID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET policy_epoch = policy_epoch + 1 WHERE id = $1`, wsID); err != nil {
			return err
		}
		// Audit in the same transaction (ADR-0011).
		if err := auditAppend(ctx, tx, acct, Member{WorkspaceID: wsID}, "invite.accept",
			map[string]any{"invitation_id": invID, "role": role, "principal_id": pid}); err != nil {
			return err
		}
		return nil
	})
	if errors.Is(err, errAlreadyMember) {
		writeJSON(w, http.StatusOK, map[string]string{"workspace": pub, "note": "already a member"})
		return
	}
	if errors.Is(err, errNoSeats) {
		writeErr(w, http.StatusConflict, "this workspace has no free seats")
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"workspace": pub, "role": role})
}

package console

import (
	"database/sql"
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
	rows, err := a.DB.QueryContext(r.Context(), `SELECT w.public_id, w.name, p.role, w.trial_ends_at, w.paid_seat_blocks, w.paid_until,
		(SELECT count(*) FROM principals m WHERE m.workspace_id = w.id AND m.kind = 'member' AND m.status = 'active')
		FROM workspaces w JOIN principals p ON p.workspace_id = w.id
		WHERE p.account_id = $1 AND p.kind = 'member' AND p.status = 'active'
		ORDER BY w.created_at`, acct.ID)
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

// createWorkspace: POST /api/v1/workspaces {"name"}. The caller becomes its
// owner and the free month starts (ADR-0001).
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
	var owned int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM principals WHERE account_id = $1 AND role = 'owner' AND status = 'active'`, acct.ID).Scan(&owned); err != nil {
		a.fail(w, err)
		return
	}
	if owned >= maxOwnedWorkspaces {
		writeErr(w, http.StatusConflict, "you already own the maximum number of workspaces")
		return
	}
	p := plan.NewTrial(a.Now())
	pub := randomID("ws_")
	var wsID int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO workspaces (public_id, name, created_by, trial_ends_at) VALUES ($1, $2, $3, $4) RETURNING id`,
		pub, name, acct.ID, p.TrialEndsAt).Scan(&wsID); err != nil {
		a.fail(w, err)
		return
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO principals (workspace_id, kind, account_id, role) VALUES ($1, 'member', $2, 'owner')`, wsID, acct.ID); err != nil {
		a.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": pub, "name": name, "role": "owner", "plan": a.planView(p, 1)})
}

// workspace: GET /api/v1/workspaces/{ws}. Members, and open invitations for
// owners and admins.
func (a *API) workspace(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	type member struct {
		ID    int64  `json:"id"`
		Kind  string `json:"kind"` // member or service
		Role  string `json:"role"`
		Name  string `json:"name"`
		Email string `json:"email,omitempty"`
	}
	type invite struct {
		ID        int64     `json:"id"`
		Role      string    `json:"role"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	members, invites := []member{}, []invite{}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT p.id, p.kind, p.role, COALESCE(NULLIF(acc.display_name, ''), p.name), COALESCE(acc.email, '')
			FROM principals p LEFT JOIN accounts acc ON acc.id = p.account_id
			WHERE p.workspace_id = $1 AND p.status = 'active' ORDER BY p.id`, m.WorkspaceID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var x member
			if err := rows.Scan(&x.ID, &x.Kind, &x.Role, &x.Name, &x.Email); err != nil {
				rows.Close()
				return err
			}
			members = append(members, x)
		}
		rows.Close()
		if err := rows.Err(); err != nil || (m.Role != "owner" && m.Role != "admin") {
			return err
		}
		rows, err = tx.QueryContext(ctx, `SELECT id, role, expires_at FROM invitations
			WHERE workspace_id = $1 AND accepted_at IS NULL AND expires_at > now() ORDER BY id`, m.WorkspaceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x invite
			if err := rows.Scan(&x.ID, &x.Role, &x.ExpiresAt); err != nil {
				return err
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
	writeJSON(w, http.StatusOK, map[string]any{"id": m.PublicID, "name": m.Name, "role": m.Role,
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
			(SELECT count(*) FROM invitations WHERE workspace_id = $1 AND accepted_at IS NULL AND expires_at > now())`,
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

// acceptInvite: POST /api/v1/invites/accept {"token"}. Account-level: the
// caller isn't a member yet. The workspace row is locked so two people can't
// take the last seat at once.
func (a *API) acceptInvite(w http.ResponseWriter, r *http.Request, acct authn.Account) {
	var in struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		a.fail(w, err)
		return
	}
	defer tx.Rollback()
	var (
		invID, wsID int64
		role, pub   string
		expires     time.Time
		accepted    sql.NullTime
		p           plan.Workspace
		paidUntil   sql.NullTime
	)
	err = tx.QueryRowContext(ctx, `SELECT i.id, i.workspace_id, i.role, i.expires_at, i.accepted_at,
			w.public_id, w.trial_ends_at, w.paid_seat_blocks, w.paid_until
		FROM invitations i JOIN workspaces w ON w.id = i.workspace_id
		WHERE i.token_hash = $1 FOR UPDATE OF i, w`, hashToken(in.Token)).
		Scan(&invID, &wsID, &role, &expires, &accepted, &pub, &p.TrialEndsAt, &p.PaidBlocks, &paidUntil)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "invitation not found")
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	p.PaidUntil = paidUntil.Time
	if accepted.Valid || !a.Now().Before(expires) {
		writeErr(w, http.StatusGone, "this invitation has expired or was already used")
		return
	}
	var existing int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM principals WHERE workspace_id = $1 AND account_id = $2 AND status = 'active'`, wsID, acct.ID).Scan(&existing)
	if err == nil {
		writeJSON(w, http.StatusOK, map[string]string{"workspace": pub, "note": "already a member"})
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		a.fail(w, err)
		return
	}
	// This invitation's own seat was reserved when it was created, so count
	// members only.
	var members int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM principals WHERE workspace_id = $1 AND kind = 'member' AND status = 'active'`, wsID).Scan(&members); err != nil {
		a.fail(w, err)
		return
	}
	if !p.CanAddMember(a.Now(), members) {
		writeErr(w, http.StatusConflict, "this workspace has no free seats")
		return
	}
	var pid int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO principals (workspace_id, kind, account_id, role) VALUES ($1, 'member', $2, $3)
		ON CONFLICT (workspace_id, account_id) DO UPDATE SET status = 'active', role = EXCLUDED.role RETURNING id`,
		wsID, acct.ID, role).Scan(&pid); err != nil {
		a.fail(w, err)
		return
	}
	if _, err := tx.ExecContext(ctx, `UPDATE invitations SET accepted_by = $1, accepted_at = now() WHERE id = $2`, pid, invID); err != nil {
		a.fail(w, err)
		return
	}
	if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET policy_epoch = policy_epoch + 1 WHERE id = $1`, wsID); err != nil {
		a.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"workspace": pub, "role": role})
}

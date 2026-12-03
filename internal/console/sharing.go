package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"

	"github.com/mcpkg/mcpkg/internal/authn"
)

// Simple sharing (ADR-0007). Every workspace has one default gateway, whose
// URL is the one people copy. Owners and admins use everything in it. They
// share it with an email address and a list of tools; the person accepts
// within 24 hours, from the link or from their console; then it shows under
// "Shared with me", where they may leave at any time. Each person may have a
// daily call limit.

const (
	shareTTL      = 24 * time.Hour
	maxShareTools = 200
	maxDailyLimit = 1_000_000
	maxShareDays  = 365

	// ReasonDailyLimit is the decision recorded for a call over the
	// caller's daily call limit.
	ReasonDailyLimit = "daily_limit_reached"
)

var (
	// ErrNoConnection and ErrNotReady are what API.ListTools returns for a
	// connection that doesn't exist, or that has no credential yet.
	ErrNoConnection = errors.New("no such connection")
	ErrNotReady     = errors.New("connection not ready")
)

// ToolInfo is one upstream tool, for the share dialog's tool picker.
type ToolInfo struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	ReadOnly    bool   `json:"read_only"`
	Destructive bool   `json:"destructive"` // only when the server says so
}

// shareTool is one entry of a share: one tool on a connection, or every tool
// on it when Tool is "".
type shareTool struct {
	ConnectionID int64  `json:"connection_id"`
	Tool         string `json:"tool"`
}

func (a *API) sharingRoutes() {
	ws := "/api/v1/workspaces/{ws}"
	a.mux.HandleFunc("POST "+ws+"/shares", a.member(a.share))
	a.mux.HandleFunc("GET "+ws+"/connections/{connection}/tools", a.member(a.connectionTools))
	a.mux.HandleFunc("PATCH "+ws+"/members/{principal}", a.member(a.updateMember))
	a.mux.HandleFunc("DELETE "+ws+"/members/{principal}", a.member(a.removeMember))
	a.mux.HandleFunc("DELETE "+ws+"/invites/{invite}", a.member(a.cancelInvite))
	a.mux.HandleFunc("POST "+ws+"/leave", a.member(a.leave))
	a.mux.HandleFunc("GET /api/v1/invites", a.signedIn(a.myInvites))
	a.mux.HandleFunc("POST /api/v1/invites/{invite}/accept", a.signedIn(a.acceptMine))
	a.mux.HandleFunc("POST /api/v1/invites/{invite}/decline", a.signedIn(a.declineMine))
	a.mux.HandleFunc("GET /api/v1/shared", a.signedIn(a.sharedWithMe))
}

// defaultGateway returns the workspace's default gateway, creating it, with
// every workspace connection in it, when it is missing. Run it in a
// transaction on that workspace.
func defaultGateway(ctx context.Context, tx *sql.Tx, workspaceID int64, workspaceName string) (id int64, publicID string, err error) {
	const find = `SELECT id, public_id FROM gateways WHERE workspace_id = $1 AND is_default`
	err = tx.QueryRowContext(ctx, find, workspaceID).Scan(&id, &publicID)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, publicID, err
	}
	// Gateway names are unique in a workspace, so fall back when the
	// workspace's own name is taken.
	for _, name := range []string{clip(workspaceName, 60), "Main gateway", "Main gateway " + randomID("")[:6]} {
		pub := randomID("gw_")
		err = tx.QueryRowContext(ctx, `INSERT INTO gateways (workspace_id, public_id, kind, name, is_default) VALUES ($1, $2, 'shared', $3, true)
			ON CONFLICT DO NOTHING RETURNING id`, workspaceID, pub, name).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			// The name is taken, or another request has just made the gateway.
			if err = tx.QueryRowContext(ctx, find, workspaceID).Scan(&id, &publicID); !errors.Is(err, sql.ErrNoRows) {
				return id, publicID, err
			}
			continue
		}
		if err != nil {
			return 0, "", err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO gateway_connections (workspace_id, gateway_id, connection_id)
			SELECT workspace_id, $2, id FROM connections WHERE workspace_id = $1 AND scope = 'workspace' ON CONFLICT DO NOTHING`, workspaceID, id)
		return id, pub, err
	}
	return 0, "", errors.New("no free name for the default gateway")
}

func (a *API) gatewayURL(publicID string) string { return a.SiteURL + "/mcp/" + publicID }

// clip shortens s to at most n bytes without splitting a character.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.TrimSpace(s[:n])
}

func validEmail(s string) bool {
	at := strings.IndexByte(s, '@')
	if at < 1 || at != strings.LastIndexByte(s, '@') || len(s) > 254 || !strings.Contains(s[at+1:], ".") {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f || strings.ContainsRune(`,;<>()[]\"`, r) })
}

func dayStart(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }

type shareInput struct {
	Email         string      `json:"email"`
	PrincipalID   int64       `json:"principal_id"`
	Tools         []shareTool `json:"tools"`
	DailyLimit    *int        `json:"daily_limit"`
	ExpiresInDays *int        `json:"expires_in_days"` // nil keeps a member's current end; 0 means no end
}

// clean validates the input and drops tools already covered by "every tool
// on this connection". It returns a message for the user, or "".
func (in *shareInput) clean() string {
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	switch {
	case (in.Email == "") == (in.PrincipalID == 0):
		return "give an email address, or the member to change"
	case in.Email != "" && !validEmail(in.Email):
		return "that doesn't look like an email address"
	case len(in.Tools) == 0:
		return "pick at least one tool"
	case len(in.Tools) > maxShareTools:
		return "too many tools: pick a server's every tool instead"
	case in.DailyLimit != nil && (*in.DailyLimit < 1 || *in.DailyLimit > maxDailyLimit):
		return "the daily limit must be 1 to 1000000 calls, or none"
	case in.ExpiresInDays != nil && (*in.ExpiresInDays < 0 || *in.ExpiresInDays > maxShareDays):
		return "access can last 1 to 365 days, or 0 for no end"
	}
	every := map[int64]bool{}
	for i, t := range in.Tools {
		in.Tools[i].Tool = strings.TrimSpace(t.Tool)
		switch {
		case t.ConnectionID <= 0:
			return "every tool needs its server's connection_id"
		case len(in.Tools[i].Tool) > 128:
			return "tool name too long"
		case in.Tools[i].Tool == "":
			every[t.ConnectionID] = true
		}
	}
	seen := map[shareTool]bool{}
	kept := in.Tools[:0]
	for _, t := range in.Tools {
		if seen[t] || (t.Tool != "" && every[t.ConnectionID]) {
			continue
		}
		seen[t] = true
		kept = append(kept, t)
	}
	in.Tools = kept
	return ""
}

// share: POST /api/v1/workspaces/{ws}/shares {"email" or "principal_id",
// "tools": [{"connection_id", "tool"}], "daily_limit", "expires_in_days"}.
// For a current member it replaces, at once, what they may call through the
// default gateway; without expires_in_days their access ends when it did.
// Anyone else gets an invitation for that email address, open for 24 hours,
// which replaces any open one for the same address.
func (a *API) share(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	if !isManager(m) {
		writeErr(w, http.StatusForbidden, "only owners and admins share the gateway")
		return
	}
	var in shareInput
	if !readJSON(w, r, &in) {
		return
	}
	if msg := in.clean(); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	now := a.Now()
	var accessEnds *time.Time
	if in.ExpiresInDays != nil && *in.ExpiresInDays > 0 {
		t := now.Add(time.Duration(*in.ExpiresInDays) * 24 * time.Hour)
		accessEnds = &t
	}
	token, inviteEnds := randomToken(), now.Add(shareTTL)
	var out map[string]any
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		gwID, _, err := defaultGateway(ctx, tx, m.WorkspaceID, m.Name)
		if err != nil {
			return err
		}
		if err := checkShareTools(ctx, tx, m.WorkspaceID, gwID, in.Tools); err != nil {
			return err
		}
		var pid int64
		var role string
		if in.PrincipalID != 0 {
			err = tx.QueryRowContext(ctx, `SELECT id, role FROM principals WHERE workspace_id = $1 AND id = $2 AND kind = 'member' AND status = 'active'`,
				m.WorkspaceID, in.PrincipalID).Scan(&pid, &role)
			if errors.Is(err, sql.ErrNoRows) {
				return apiError{http.StatusNotFound, "no such member"}
			}
		} else {
			err = tx.QueryRowContext(ctx, `SELECT p.id, p.role FROM principals p JOIN accounts acc ON acc.id = p.account_id
				WHERE p.workspace_id = $1 AND p.kind = 'member' AND p.status = 'active' AND lower(acc.email) = $2 ORDER BY p.id LIMIT 1`,
				m.WorkspaceID, in.Email).Scan(&pid, &role)
			if errors.Is(err, sql.ErrNoRows) {
				err = nil
			}
		}
		if err != nil {
			return err
		}
		if pid != 0 {
			switch role {
			case "owner", "admin":
				return apiError{http.StatusConflict, "owners and admins already use every tool in the gateway"}
			case "auditor":
				return apiError{http.StatusConflict, "auditors can see the workspace but can't call tools"}
			}
			ends := accessEnds
			if in.ExpiresInDays == nil {
				var cur sql.NullTime
				err := tx.QueryRowContext(ctx, `SELECT expires_at FROM access_grants
					WHERE workspace_id = $1 AND principal_id = $2 AND effect = 'allow' AND gateway_id = $3 AND connection_id IS NULL ORDER BY id LIMIT 1`,
					m.WorkspaceID, pid, gwID).Scan(&cur)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if cur.Valid {
					ends = &cur.Time
				}
			}
			if err := applyShare(ctx, tx, m.WorkspaceID, pid, m.PrincipalID, gwID, in.Tools, ends, in.DailyLimit); err != nil {
				return err
			}
			out = map[string]any{"status": "updated", "principal_id": pid}
			return bumpEpoch(ctx, tx, m.WorkspaceID)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM invitations WHERE workspace_id = $1 AND email = $2 AND accepted_at IS NULL`, m.WorkspaceID, in.Email); err != nil {
			return err
		}
		// An open invitation holds a seat until it is accepted, declined or
		// expires, so accepting never fails for want of one.
		var taken int
		if err := tx.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM principals WHERE workspace_id = $1 AND kind = 'member' AND status = 'active') +
			(SELECT count(*) FROM invitations WHERE workspace_id = $1 AND accepted_at IS NULL AND declined_at IS NULL AND expires_at > now())`,
			m.WorkspaceID).Scan(&taken); err != nil {
			return err
		}
		if !m.Plan.CanAddMember(now, taken) {
			return errNoSeats
		}
		tools, err := json.Marshal(in.Tools)
		if err != nil {
			return err
		}
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO invitations (workspace_id, token_hash, role, created_by, expires_at, email, tools, daily_limit, access_expires_at)
			VALUES ($1, $2, 'member', $3, $4, $5, $6, $7, $8) RETURNING id`,
			m.WorkspaceID, hashToken(token), m.PrincipalID, inviteEnds, in.Email, string(tools), in.DailyLimit, accessEnds).Scan(&id); err != nil {
			return err
		}
		// The token travels in the fragment, which browsers never send to
		// the server, so it stays out of access logs and Referer headers.
		out = map[string]any{"status": "invited", "id": id, "email": in.Email, "url": a.SiteURL + "/invite#" + token, "expires_at": inviteEnds}
		return nil
	})
	if errors.Is(err, errNoSeats) {
		writeErr(w, http.StatusConflict, "no free seats: every seat is taken by a member or an open invitation")
		return
	}
	if err != nil {
		a.respondErr(w, err)
		return
	}
	code := http.StatusOK
	if out["status"] == "invited" {
		code = http.StatusCreated
	}
	writeJSON(w, code, out)
}

// checkShareTools makes sure every server in a share is in the default
// gateway.
func checkShareTools(ctx context.Context, tx *sql.Tx, workspaceID, gatewayID int64, tools []shareTool) error {
	ids := make([]int64, 0, len(tools))
	for _, t := range tools {
		ids = append(ids, t.ConnectionID)
	}
	var missing int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM unnest($3::bigint[]) AS c(id) WHERE NOT EXISTS (
			SELECT 1 FROM gateway_connections gc WHERE gc.workspace_id = $1 AND gc.gateway_id = $2 AND gc.connection_id = c.id)`,
		workspaceID, gatewayID, pq.Array(ids)).Scan(&missing); err != nil {
		return err
	}
	if missing > 0 {
		return apiError{http.StatusBadRequest, "every tool must come from a server in the workspace's gateway"}
	}
	return nil
}

// applyShare replaces a member's allow rules on the default gateway with
// the shared tools, and sets their daily call limit. Deny rules, and rules
// on other gateways, stay. A server taken out of the gateway since the share
// was made is skipped.
func applyShare(ctx context.Context, tx *sql.Tx, workspaceID, principalID, createdBy, gatewayID int64, tools []shareTool, ends *time.Time, dailyLimit *int) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM access_grants WHERE workspace_id = $1 AND principal_id = $2 AND effect = 'allow' AND gateway_id = $3`,
		workspaceID, principalID, gatewayID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO access_grants (workspace_id, effect, principal_id, gateway_id, expires_at, created_by)
		VALUES ($1, 'allow', $2, $3, $4, $5)`, workspaceID, principalID, gatewayID, ends, createdBy); err != nil {
		return err
	}
	for _, t := range tools {
		if _, err := tx.ExecContext(ctx, `INSERT INTO access_grants (workspace_id, effect, principal_id, gateway_id, connection_id, tool_name, expires_at, created_by)
			SELECT $1, 'allow', $2, $3, gc.connection_id, $5, $6, $7 FROM gateway_connections gc
			WHERE gc.workspace_id = $1 AND gc.gateway_id = $3 AND gc.connection_id = $4`,
			workspaceID, principalID, gatewayID, t.ConnectionID, t.Tool, ends, createdBy); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE principals SET daily_call_limit = $3 WHERE workspace_id = $1 AND id = $2`, workspaceID, principalID, dailyLimit)
	return err
}

// acceptMine: POST /api/v1/invites/{invite}/accept. Accepts an invitation
// sent to the caller's verified email address, from the console.
func (a *API) acceptMine(w http.ResponseWriter, r *http.Request, acct authn.Account) {
	id, ok := pathID(r, "invite")
	if !ok || acct.Email == "" {
		writeErr(w, http.StatusNotFound, "invitation not found")
		return
	}
	a.accept(w, r, acct, `i.id = $1 AND i.email = $2`, id, strings.ToLower(acct.Email))
}

// declineMine: POST /api/v1/invites/{invite}/decline. The seat it held is
// free again.
func (a *API) declineMine(w http.ResponseWriter, r *http.Request, acct authn.Account) {
	id, ok := pathID(r, "invite")
	if !ok || acct.Email == "" {
		writeErr(w, http.StatusNotFound, "invitation not found")
		return
	}
	res, err := a.DB.ExecContext(r.Context(), `UPDATE invitations SET declined_at = now()
		WHERE id = $1 AND email = $2 AND accepted_at IS NULL AND declined_at IS NULL AND expires_at > $3`, id, strings.ToLower(acct.Email), a.Now())
	if err != nil {
		a.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusNotFound, "invitation not found, or no longer open")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// myInvites: GET /api/v1/invites. Open invitations for the caller's verified
// email address. Account-level, so it reads with the app's own role and
// explicit filters.
func (a *API) myInvites(w http.ResponseWriter, r *http.Request, acct authn.Account) {
	type invite struct {
		ID              int64           `json:"id"`
		Workspace       string          `json:"workspace"`
		From            string          `json:"from"`
		FromEmail       string          `json:"from_email,omitempty"`
		Tools           json.RawMessage `json:"tools"` // [{"connection", "tool"}], "" meaning every tool
		DailyLimit      *int64          `json:"daily_limit"`
		AccessExpiresAt *time.Time      `json:"access_expires_at"`
		ExpiresAt       time.Time       `json:"expires_at"`
	}
	out := []invite{}
	if acct.Email == "" {
		writeJSON(w, http.StatusOK, map[string]any{"invites": out, "note": "your sign-in has no verified email address, so invitations can't find you"})
		return
	}
	rows, err := a.DB.QueryContext(r.Context(), `SELECT i.id, w.name, COALESCE(NULLIF(acc.display_name, ''), 'Someone'), COALESCE(acc.email, ''),
			COALESCE((SELECT jsonb_agg(jsonb_build_object('connection', c.name, 'tool', t->>'tool') ORDER BY c.name, t->>'tool')
				FROM jsonb_array_elements(i.tools) t JOIN connections c ON c.workspace_id = i.workspace_id AND c.id = (t->>'connection_id')::bigint), '[]'),
			i.daily_limit, i.access_expires_at, i.expires_at
		FROM invitations i JOIN workspaces w ON w.id = i.workspace_id
		JOIN principals p ON p.workspace_id = i.workspace_id AND p.id = i.created_by
		LEFT JOIN accounts acc ON acc.id = p.account_id
		WHERE i.email = $1 AND i.accepted_at IS NULL AND i.declined_at IS NULL AND i.expires_at > $2 ORDER BY i.id`,
		strings.ToLower(acct.Email), a.Now())
	if err != nil {
		a.fail(w, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var x invite
		var tools []byte
		var limit sql.NullInt64
		var ends sql.NullTime
		if err := rows.Scan(&x.ID, &x.Workspace, &x.From, &x.FromEmail, &tools, &limit, &ends, &x.ExpiresAt); err != nil {
			a.fail(w, err)
			return
		}
		x.Tools = tools
		if limit.Valid {
			x.DailyLimit = &limit.Int64
		}
		if ends.Valid {
			x.AccessExpiresAt = &ends.Time
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"invites": out})
}

// sharedWithMe: GET /api/v1/shared. Workspaces the caller belongs to but
// doesn't own: the gateway URL to connect with, what they may call, and
// today's calls against their limit.
func (a *API) sharedWithMe(w http.ResponseWriter, r *http.Request, acct authn.Account) {
	type shared struct {
		WorkspaceID string          `json:"workspace_id"`
		Workspace   string          `json:"workspace"`
		Role        string          `json:"role"`
		Owner       string          `json:"owner"`
		GatewayURL  string          `json:"gateway_url,omitempty"`
		EveryTool   bool            `json:"every_tool"` // admins use everything in the gateway
		Tools       json.RawMessage `json:"tools"`      // [{"connection", "tool", "expires_at"}], "" meaning every tool
		DailyLimit  *int64          `json:"daily_limit"`
		CallsToday  int64           `json:"calls_today"`
	}
	now := a.Now()
	out := []shared{}
	rows, err := a.DB.QueryContext(r.Context(), `SELECT w.public_id, w.name, p.role, COALESCE(g.public_id, ''), p.daily_call_limit,
			COALESCE((SELECT COALESCE(NULLIF(oa.display_name, ''), oa.email) FROM principals op JOIN accounts oa ON oa.id = op.account_id
				WHERE op.workspace_id = w.id AND op.role = 'owner' AND op.status = 'active' ORDER BY op.id LIMIT 1), ''),
			(SELECT count(*) FROM invocations i WHERE i.workspace_id = w.id AND i.principal_id = p.id AND i.created_at >= $2 AND i.state <> 'denied'),
			COALESCE((SELECT jsonb_agg(jsonb_build_object('connection', c.name, 'tool', ag.tool_name, 'expires_at', ag.expires_at) ORDER BY c.name, ag.tool_name)
				FROM access_grants ag JOIN connections c ON c.workspace_id = ag.workspace_id AND c.id = ag.connection_id
				WHERE ag.workspace_id = w.id AND ag.principal_id = p.id AND ag.effect = 'allow' AND (ag.expires_at IS NULL OR ag.expires_at > $3)), '[]')
		FROM principals p JOIN workspaces w ON w.id = p.workspace_id
		LEFT JOIN gateways g ON g.workspace_id = w.id AND g.is_default
		WHERE p.account_id = $1 AND p.kind = 'member' AND p.status = 'active' AND p.role <> 'owner'
		ORDER BY w.name, w.id`, acct.ID, dayStart(now), now)
	if err != nil {
		a.fail(w, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var x shared
		var gw string
		var limit sql.NullInt64
		var tools []byte
		if err := rows.Scan(&x.WorkspaceID, &x.Workspace, &x.Role, &gw, &limit, &x.Owner, &x.CallsToday, &tools); err != nil {
			a.fail(w, err)
			return
		}
		if gw != "" {
			x.GatewayURL = a.gatewayURL(gw)
		}
		x.EveryTool, x.Tools = x.Role == "admin", tools
		if limit.Valid {
			x.DailyLimit = &limit.Int64
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"shared": out})
}

// leave: POST /api/v1/workspaces/{ws}/leave. Anyone but the owner may leave;
// their access, gateway tokens and connected apps end at once.
func (a *API) leave(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	if m.Role == "owner" {
		writeErr(w, http.StatusConflict, "the owner can't leave their own workspace")
		return
	}
	ctx := r.Context()
	if err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		return removePrincipal(ctx, tx, m.WorkspaceID, m.PrincipalID)
	}); err != nil {
		a.respondErr(w, err)
		return
	}
	a.revokeApps(ctx, m.WorkspaceID, m.PrincipalID)
	w.WriteHeader(http.StatusNoContent)
}

// removeMember: DELETE /api/v1/workspaces/{ws}/members/{principal}. Owners
// remove anyone but themselves; admins remove members and auditors.
func (a *API) removeMember(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	if !isManager(m) {
		writeErr(w, http.StatusForbidden, "only owners and admins remove people")
		return
	}
	pid, ok := pathID(r, "principal")
	switch {
	case !ok:
		writeErr(w, http.StatusNotFound, "no such member")
		return
	case pid == m.PrincipalID:
		writeErr(w, http.StatusBadRequest, "to remove yourself, leave the workspace")
		return
	}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		var role string
		err := tx.QueryRowContext(ctx, `SELECT role FROM principals WHERE workspace_id = $1 AND id = $2 AND status = 'active' FOR UPDATE`,
			m.WorkspaceID, pid).Scan(&role)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return apiError{http.StatusNotFound, "no such member"}
		case err != nil:
			return err
		case role == "owner":
			return apiError{http.StatusForbidden, "the owner can't be removed"}
		case role == "admin" && m.Role != "owner":
			return apiError{http.StatusForbidden, "only the owner removes admins"}
		}
		return removePrincipal(ctx, tx, m.WorkspaceID, pid)
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	a.revokeApps(ctx, m.WorkspaceID, pid)
	w.WriteHeader(http.StatusNoContent)
}

// removePrincipal ends a membership. Allow rules, group places and gateway
// tokens go; deny rules stay in case the person comes back.
func removePrincipal(ctx context.Context, tx *sql.Tx, workspaceID, principalID int64) error {
	for _, q := range []string{
		`UPDATE principals SET status = 'removed', daily_call_limit = NULL WHERE workspace_id = $1 AND id = $2`,
		`DELETE FROM access_grants WHERE workspace_id = $1 AND principal_id = $2 AND effect = 'allow'`,
		`DELETE FROM group_members WHERE workspace_id = $1 AND principal_id = $2`,
		`UPDATE gateway_tokens SET revoked_at = now() WHERE workspace_id = $1 AND principal_id = $2 AND revoked_at IS NULL`,
	} {
		if _, err := tx.ExecContext(ctx, q, workspaceID, principalID); err != nil {
			return err
		}
	}
	return bumpEpoch(ctx, tx, workspaceID)
}

// revokeApps ends the OAuth access of a removed member's apps. The gateway
// already refuses them, since the member is no longer active; this tidies
// up. oauth_tokens is written with the app's own role and an explicit
// workspace filter.
func (a *API) revokeApps(ctx context.Context, workspaceID, principalID int64) {
	_, err := a.DB.ExecContext(ctx, `UPDATE oauth_tokens SET revoked_at = now() WHERE workspace_id = $1 AND principal_id = $2 AND revoked_at IS NULL`,
		workspaceID, principalID)
	if err != nil && a.Log != nil {
		a.Log.Error("console: revoke apps", "err", err)
	}
}

// updateMember: PATCH /api/v1/workspaces/{ws}/members/{principal}
// {"daily_call_limit": n}. A missing or null limit means no limit.
func (a *API) updateMember(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	if !isManager(m) {
		writeErr(w, http.StatusForbidden, "only owners and admins set limits")
		return
	}
	pid, ok := pathID(r, "principal")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such member")
		return
	}
	var in struct {
		DailyCallLimit *int `json:"daily_call_limit"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.DailyCallLimit != nil && (*in.DailyCallLimit < 1 || *in.DailyCallLimit > maxDailyLimit) {
		writeErr(w, http.StatusBadRequest, "the daily limit must be 1 to 1000000 calls, or null for none")
		return
	}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE principals SET daily_call_limit = $3 WHERE workspace_id = $1 AND id = $2 AND status = 'active'`,
			m.WorkspaceID, pid, in.DailyCallLimit)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return apiError{http.StatusNotFound, "no such member"}
		}
		return nil
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": pid, "daily_call_limit": in.DailyCallLimit})
}

// cancelInvite: DELETE /api/v1/workspaces/{ws}/invites/{invite}. Frees the
// seat it held.
func (a *API) cancelInvite(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	if !isManager(m) {
		writeErr(w, http.StatusForbidden, "only owners and admins cancel invitations")
		return
	}
	id, ok := pathID(r, "invite")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such invitation")
		return
	}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM invitations WHERE workspace_id = $1 AND id = $2 AND accepted_at IS NULL`, m.WorkspaceID, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return apiError{http.StatusNotFound, "no such open invitation"}
		}
		return nil
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// connectionTools: GET /api/v1/workspaces/{ws}/connections/{connection}/tools.
// The server's tools, for the share dialog's picker. Owners and admins only.
func (a *API) connectionTools(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	if !isManager(m) {
		writeErr(w, http.StatusForbidden, "only owners and admins list a server's tools")
		return
	}
	cid, ok := pathID(r, "connection")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such connection")
		return
	}
	if a.ListTools == nil {
		writeErr(w, http.StatusServiceUnavailable, "listing tools isn't available on this server")
		return
	}
	tools, err := a.ListTools(r.Context(), m.WorkspaceID, cid)
	switch {
	case errors.Is(err, ErrNoConnection):
		writeErr(w, http.StatusNotFound, "no such connection")
	case errors.Is(err, ErrNotReady):
		writeErr(w, http.StatusConflict, "this server isn't ready yet: add its credential first")
	case err != nil:
		if a.Log != nil {
			a.Log.Warn("console: list tools", "connection", cid, "err", err)
		}
		writeErr(w, http.StatusBadGateway, "mcpkg couldn't list this server's tools; check its credential and try again")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"tools": tools})
	}
}

// DailyLimitReached returns the member's daily call limit when today's (UTC)
// calls, other than denied ones, have reached it, and otherwise 0. With
// lock, it holds the member's row until the transaction ends, so parallel
// calls can't overshoot the limit. Run it inside InWorkspace.
func DailyLimitReached(ctx context.Context, tx *sql.Tx, workspaceID, principalID int64, now time.Time, lock bool) (int64, error) {
	q := `SELECT daily_call_limit FROM principals WHERE workspace_id = $1 AND id = $2`
	var limit sql.NullInt64
	if err := tx.QueryRowContext(ctx, q, workspaceID, principalID).Scan(&limit); err != nil || !limit.Valid {
		return 0, err
	}
	if lock {
		if err := tx.QueryRowContext(ctx, q+` FOR NO KEY UPDATE`, workspaceID, principalID).Scan(&limit); err != nil || !limit.Valid {
			return 0, err
		}
	}
	var used int64
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM invocations WHERE workspace_id = $1 AND principal_id = $2 AND created_at >= $3 AND state <> 'denied'`,
		workspaceID, principalID, dayStart(now)).Scan(&used); err != nil {
		return 0, err
	}
	if used >= limit.Int64 {
		return limit.Int64, nil
	}
	return 0, nil
}

package console

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/policy"
)

// Groups, connections, gateways, grants and the access preview. Rules
// (ADR-0002): only owners and admins manage groups, shared gateways and
// grants; any member except an auditor may add personal connections and
// personal gateways; a shared gateway holds workspace connections only.

func (a *API) accessRoutes() {
	ws := "/api/v1/workspaces/{ws}"
	a.mux.HandleFunc("GET "+ws+"/access", a.member(a.access))
	a.mux.HandleFunc("POST "+ws+"/groups", a.member(a.createGroup))
	a.mux.HandleFunc("PUT "+ws+"/groups/{group}/members/{principal}", a.member(a.groupMember(true)))
	a.mux.HandleFunc("DELETE "+ws+"/groups/{group}/members/{principal}", a.member(a.groupMember(false)))
	a.mux.HandleFunc("POST "+ws+"/connections", a.member(a.createConnection))
	a.mux.HandleFunc("POST "+ws+"/gateways", a.member(a.createGateway))
	a.mux.HandleFunc("PATCH "+ws+"/gateways/{gateway}", a.member(a.updateGateway))
	a.mux.HandleFunc("PUT "+ws+"/gateways/{gateway}/connections/{connection}", a.member(a.selectConnection(true)))
	a.mux.HandleFunc("DELETE "+ws+"/gateways/{gateway}/connections/{connection}", a.member(a.selectConnection(false)))
	a.mux.HandleFunc("POST "+ws+"/grants", a.member(a.createGrant))
	a.mux.HandleFunc("DELETE "+ws+"/grants/{grant}", a.member(a.deleteGrant))
	a.mux.HandleFunc("POST "+ws+"/access-preview", a.member(a.accessPreview))
}

// apiError is a client error with a status code.
type apiError struct {
	code int
	msg  string
}

func (e apiError) Error() string { return e.msg }

func (a *API) respondErr(w http.ResponseWriter, err error) {
	var ae apiError
	var pe *pq.Error
	switch {
	case errors.As(err, &ae):
		writeErr(w, ae.code, ae.msg)
	case errors.As(err, &pe) && pe.Code == "23505":
		writeErr(w, http.StatusConflict, "that name is already used in this workspace")
	case errors.As(err, &pe) && (pe.Code == "23503" || pe.Code == "23514"):
		writeErr(w, http.StatusBadRequest, "that refers to something not in this workspace, or breaks a rule")
	default:
		a.fail(w, err)
	}
}

func isManager(m Member) bool { return m.Role == "owner" || m.Role == "admin" }

func pathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id > 0
}

func cleanName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	return s, s != "" && len(s) <= 60
}

// bumpEpoch invalidates anything cached about who may do what (R22).
func bumpEpoch(ctx context.Context, tx *sql.Tx, workspaceID int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE workspaces SET policy_epoch = policy_epoch + 1 WHERE id = $1`, workspaceID)
	return err
}

func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// validEndpoint accepts only https URLs with a public-looking host name. The
// broker re-checks every resolved address at call time; this is the cheap
// first filter.
func validEndpoint(s string) string {
	u, err := url.Parse(s)
	switch {
	case strings.ContainsAny(s, "{}"):
		// Catalogue URLs such as https://{tenant}.example.com/mcp name a
		// value the person fills in.
		return "replace the {placeholders} in the endpoint with your own values"
	case err != nil || len(s) > 2048 || u.Host == "" || u.User != nil:
		return "the endpoint must be a valid URL"
	case u.Scheme != "https":
		return "the endpoint must use https"
	}
	host := strings.ToLower(u.Hostname())
	if net.ParseIP(host) != nil || host == "localhost" || !strings.Contains(host, ".") ||
		strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return "use the server's public host name, not an IP address or a local name"
	}
	return ""
}

// access: GET /api/v1/workspaces/{ws}/access. Owners, admins and auditors see
// everything; members see workspace connections, shared gateways and their
// own personal ones, but not the grants.
func (a *API) access(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	type group struct {
		ID      int64   `json:"id"`
		Name    string  `json:"name"`
		Members []int64 `json:"members"`
	}
	type connection struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		EndpointURL string `json:"endpoint_url"`
		Scope       string `json:"scope"`
		CustodyMode string `json:"custody_mode"`
		Status      string `json:"status"`
		OwnerID     int64  `json:"owner_id"`
		Credential  string `json:"credential"` // its kind: bearer, header, none, oauth or ""
	}
	type gateway struct {
		ID          int64   `json:"id"`
		PublicID    string  `json:"public_id"`
		Name        string  `json:"name"`
		Kind        string  `json:"kind"`
		ToolMode    string  `json:"tool_mode"`
		OwnerID     int64   `json:"owner_id,omitempty"`
		Connections []int64 `json:"connections"`
	}
	type grant struct {
		ID              int64      `json:"id"`
		Effect          string     `json:"effect"`
		PrincipalID     int64      `json:"principal_id,omitempty"`
		GroupID         int64      `json:"group_id,omitempty"`
		GatewayID       int64      `json:"gateway_id,omitempty"`
		ConnectionID    int64      `json:"connection_id,omitempty"`
		Tool            string     `json:"tool,omitempty"`
		RequireApproval bool       `json:"require_approval"`
		ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	}
	out := struct {
		Groups      []group      `json:"groups"`
		Connections []connection `json:"connections"`
		Gateways    []gateway    `json:"gateways"`
		Grants      []grant      `json:"grants"` // null for members, [] or more for everyone else
	}{Groups: []group{}, Connections: []connection{}, Gateways: []gateway{}}
	seeAll := m.Role != "member"
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT g.id, g.name, COALESCE(array_agg(gm.principal_id) FILTER (WHERE gm.principal_id IS NOT NULL), '{}')
			FROM member_groups g LEFT JOIN group_members gm ON gm.group_id = g.id
			WHERE g.workspace_id = $1 GROUP BY g.id ORDER BY g.id`, m.WorkspaceID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var x group
			if err := rows.Scan(&x.ID, &x.Name, pq.Array(&x.Members)); err != nil {
				rows.Close()
				return err
			}
			out.Groups = append(out.Groups, x)
		}
		rows.Close()

		rows, err = tx.QueryContext(ctx, `SELECT id, name, endpoint_url, scope, custody_mode, status, owner_id,
				COALESCE((SELECT kind FROM connection_credentials cc WHERE cc.connection_id = connections.id), '')
			FROM connections
			WHERE workspace_id = $1 AND ($2 OR scope = 'workspace' OR owner_id = $3) ORDER BY id`, m.WorkspaceID, seeAll, m.PrincipalID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var x connection
			if err := rows.Scan(&x.ID, &x.Name, &x.EndpointURL, &x.Scope, &x.CustodyMode, &x.Status, &x.OwnerID, &x.Credential); err != nil {
				rows.Close()
				return err
			}
			out.Connections = append(out.Connections, x)
		}
		rows.Close()

		rows, err = tx.QueryContext(ctx, `SELECT g.id, g.public_id, g.name, g.kind, g.tool_mode, COALESCE(g.owner_id, 0),
				COALESCE(array_agg(gc.connection_id) FILTER (WHERE gc.connection_id IS NOT NULL), '{}')
			FROM gateways g LEFT JOIN gateway_connections gc ON gc.gateway_id = g.id
			WHERE g.workspace_id = $1 AND ($2 OR g.kind = 'shared' OR g.owner_id = $3) GROUP BY g.id ORDER BY g.id`,
			m.WorkspaceID, seeAll, m.PrincipalID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var x gateway
			if err := rows.Scan(&x.ID, &x.PublicID, &x.Name, &x.Kind, &x.ToolMode, &x.OwnerID, pq.Array(&x.Connections)); err != nil {
				rows.Close()
				return err
			}
			out.Gateways = append(out.Gateways, x)
		}
		rows.Close()
		if !seeAll {
			return nil
		}

		out.Grants = []grant{}
		rows, err = tx.QueryContext(ctx, `SELECT id, effect, COALESCE(principal_id, 0), COALESCE(group_id, 0), COALESCE(gateway_id, 0),
			COALESCE(connection_id, 0), tool_name, require_approval, expires_at FROM access_grants WHERE workspace_id = $1 ORDER BY id`, m.WorkspaceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x grant
			var exp sql.NullTime
			if err := rows.Scan(&x.ID, &x.Effect, &x.PrincipalID, &x.GroupID, &x.GatewayID, &x.ConnectionID, &x.Tool, &x.RequireApproval, &exp); err != nil {
				return err
			}
			if exp.Valid {
				x.ExpiresAt = &exp.Time
			}
			out.Grants = append(out.Grants, x)
		}
		return rows.Err()
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) createGroup(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	if !isManager(m) {
		writeErr(w, http.StatusForbidden, "only owners and admins manage groups")
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	name, ok := cleanName(in.Name)
	if !ok {
		writeErr(w, http.StatusBadRequest, "name must be 1 to 60 characters")
		return
	}
	var id int64
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `INSERT INTO member_groups (workspace_id, name) VALUES ($1, $2) RETURNING id`, m.WorkspaceID, name).Scan(&id)
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "name": name})
}

// groupMember adds or removes one member of a group.
func (a *API) groupMember(add bool) memberHandler {
	return func(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
		if !isManager(m) {
			writeErr(w, http.StatusForbidden, "only owners and admins manage groups")
			return
		}
		gid, ok1 := pathID(r, "group")
		pid, ok2 := pathID(r, "principal")
		if !ok1 || !ok2 {
			writeErr(w, http.StatusNotFound, "no such group or member")
			return
		}
		ctx := r.Context()
		err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
			var res sql.Result
			var err error
			if add {
				res, err = tx.ExecContext(ctx, `INSERT INTO group_members (workspace_id, group_id, principal_id)
					SELECT $1, g.id, p.id FROM member_groups g, principals p
					WHERE g.workspace_id = $1 AND g.id = $2 AND p.workspace_id = $1 AND p.id = $3 AND p.status = 'active'
					ON CONFLICT DO NOTHING`, m.WorkspaceID, gid, pid)
			} else {
				res, err = tx.ExecContext(ctx, `DELETE FROM group_members WHERE workspace_id = $1 AND group_id = $2 AND principal_id = $3`, m.WorkspaceID, gid, pid)
			}
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				if !add {
					return apiError{http.StatusNotFound, "that member isn't in this group"}
				}
				var already bool // adding twice is fine; a missing group or member isn't
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM group_members WHERE workspace_id = $1 AND group_id = $2 AND principal_id = $3)`,
					m.WorkspaceID, gid, pid).Scan(&already); err != nil {
					return err
				}
				if !already {
					return apiError{http.StatusNotFound, "no such group or member"}
				}
				return nil
			}
			return bumpEpoch(ctx, tx, m.WorkspaceID)
		})
		if err != nil {
			a.respondErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// createConnection registers a remote MCP server. Credentials are added
// later, through custody (ADR-0002 step c); none are accepted here. A
// workspace connection is put in the default gateway.
func (a *API) createConnection(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	if m.Role == "auditor" {
		writeErr(w, http.StatusForbidden, "auditors can't add connections")
		return
	}
	var in struct {
		Name        string `json:"name"`
		EndpointURL string `json:"endpoint_url"`
		Scope       string `json:"scope"`
		CustodyMode string `json:"custody_mode"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Scope == "" {
		in.Scope = "personal"
	}
	if in.CustodyMode == "" {
		in.CustodyMode = "managed"
	}
	name, ok := cleanName(in.Name)
	switch {
	case !ok:
		writeErr(w, http.StatusBadRequest, "name must be 1 to 60 characters")
		return
	case in.Scope != "personal" && in.Scope != "workspace":
		writeErr(w, http.StatusBadRequest, "scope must be personal or workspace")
		return
	case in.Scope == "workspace" && !isManager(m):
		writeErr(w, http.StatusForbidden, "only owners and admins add workspace connections")
		return
	case in.CustodyMode == "owner_unlocked":
		writeErr(w, http.StatusConflict, "owner_unlocked is unavailable until secure device release is enabled")
		return
	case in.CustodyMode != "managed" && in.CustodyMode != "owner_unlocked":
		writeErr(w, http.StatusBadRequest, "custody_mode must be managed or owner_unlocked")
		return
	}
	if msg := validEndpoint(in.EndpointURL); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	var id int64
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `INSERT INTO connections (workspace_id, owner_id, scope, name, endpoint_url, custody_mode)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, m.WorkspaceID, m.PrincipalID, in.Scope, name, in.EndpointURL, in.CustodyMode).Scan(&id); err != nil {
			return err
		}
		if in.Scope != "workspace" {
			return nil
		}
		// A workspace connection joins the default gateway (ADR-0007).
		gw, _, err := defaultGateway(ctx, tx, m.WorkspaceID, m.Name)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO gateway_connections (workspace_id, gateway_id, connection_id) VALUES ($1, $2, $3)
			ON CONFLICT DO NOTHING`, m.WorkspaceID, gw, id); err != nil {
			return err
		}
		return bumpEpoch(ctx, tx, m.WorkspaceID)
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "name": name, "scope": in.Scope, "custody_mode": in.CustodyMode, "status": "pending"})
}

func (a *API) createGateway(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	var in struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Kind == "" {
		in.Kind = "personal"
	}
	name, ok := cleanName(in.Name)
	switch {
	case !ok:
		writeErr(w, http.StatusBadRequest, "name must be 1 to 60 characters")
		return
	case in.Kind != "shared" && in.Kind != "personal":
		writeErr(w, http.StatusBadRequest, "kind must be shared or personal")
		return
	case m.Role == "auditor" || (in.Kind == "shared" && !isManager(m)):
		writeErr(w, http.StatusForbidden, "only owners and admins create shared gateways; auditors create none")
		return
	}
	var owner any
	if in.Kind == "personal" {
		owner = m.PrincipalID
	}
	pub := randomID("gw_")
	var id int64
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `INSERT INTO gateways (workspace_id, public_id, kind, owner_id, name) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			m.WorkspaceID, pub, in.Kind, owner, name).Scan(&id)
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "public_id": pub, "name": name, "kind": in.Kind})
}

// selectConnection puts a connection into a gateway or takes it out.
// Selection grants nobody anything.
func (a *API) selectConnection(add bool) memberHandler {
	return func(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
		gid, ok1 := pathID(r, "gateway")
		cid, ok2 := pathID(r, "connection")
		if !ok1 || !ok2 {
			writeErr(w, http.StatusNotFound, "no such gateway or connection")
			return
		}
		ctx := r.Context()
		err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
			var kind string
			var gOwner sql.NullInt64
			err := tx.QueryRowContext(ctx, `SELECT kind, owner_id FROM gateways WHERE workspace_id = $1 AND id = $2`, m.WorkspaceID, gid).Scan(&kind, &gOwner)
			if errors.Is(err, sql.ErrNoRows) {
				return apiError{http.StatusNotFound, "no such gateway"}
			}
			if err != nil {
				return err
			}
			if (kind == "shared" && !isManager(m)) || (kind == "personal" && gOwner.Int64 != m.PrincipalID) {
				return apiError{http.StatusForbidden, "you can't change this gateway"}
			}
			if !add {
				res, err := tx.ExecContext(ctx, `DELETE FROM gateway_connections WHERE workspace_id = $1 AND gateway_id = $2 AND connection_id = $3`, m.WorkspaceID, gid, cid)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n == 0 {
					return apiError{http.StatusNotFound, "that connection isn't in this gateway"}
				}
				return bumpEpoch(ctx, tx, m.WorkspaceID)
			}
			var scope string
			var cOwner int64
			err = tx.QueryRowContext(ctx, `SELECT scope, owner_id FROM connections WHERE workspace_id = $1 AND id = $2`, m.WorkspaceID, cid).Scan(&scope, &cOwner)
			if errors.Is(err, sql.ErrNoRows) {
				return apiError{http.StatusNotFound, "no such connection"}
			}
			if err != nil {
				return err
			}
			switch {
			case kind == "shared" && scope != "workspace":
				return apiError{http.StatusBadRequest, "a shared gateway can include only workspace connections"}
			case scope == "personal" && cOwner != m.PrincipalID:
				return apiError{http.StatusForbidden, "that personal connection belongs to someone else"}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO gateway_connections (workspace_id, gateway_id, connection_id) VALUES ($1, $2, $3)
				ON CONFLICT DO NOTHING`, m.WorkspaceID, gid, cid); err != nil {
				return err
			}
			return bumpEpoch(ctx, tx, m.WorkspaceID)
		})
		if err != nil {
			a.respondErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (a *API) createGrant(w http.ResponseWriter, r *http.Request, acct authn.Account, m Member) {
	if !isManager(m) {
		writeErr(w, http.StatusForbidden, "only owners and admins manage access")
		return
	}
	var in struct {
		Effect          string     `json:"effect"`
		PrincipalID     int64      `json:"principal_id"`
		GroupID         int64      `json:"group_id"`
		GatewayID       int64      `json:"gateway_id"`
		ConnectionID    int64      `json:"connection_id"`
		Tool            string     `json:"tool"`
		RequireApproval bool       `json:"require_approval"`
		ExpiresAt       *time.Time `json:"expires_at"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Effect == "" {
		in.Effect = "allow"
	}
	in.Tool = strings.TrimSpace(in.Tool)
	switch {
	case in.Effect != "allow" && in.Effect != "deny":
		writeErr(w, http.StatusBadRequest, "effect must be allow or deny")
		return
	case (in.PrincipalID == 0) == (in.GroupID == 0):
		writeErr(w, http.StatusBadRequest, "give exactly one of principal_id and group_id")
		return
	case in.GatewayID == 0 && in.ConnectionID == 0:
		writeErr(w, http.StatusBadRequest, "give a gateway_id, a connection_id, or both")
		return
	case in.Tool != "" && in.ConnectionID == 0:
		writeErr(w, http.StatusBadRequest, "a tool grant needs a connection_id")
		return
	case len(in.Tool) > 128:
		writeErr(w, http.StatusBadRequest, "tool name too long")
		return
	case in.ExpiresAt != nil && !in.ExpiresAt.After(a.Now()):
		writeErr(w, http.StatusBadRequest, "expires_at must be in the future")
		return
	}
	var id int64
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `INSERT INTO access_grants (workspace_id, effect, principal_id, group_id, gateway_id, connection_id,
				tool_name, require_approval, expires_at, created_by) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
			m.WorkspaceID, in.Effect, nullID(in.PrincipalID), nullID(in.GroupID), nullID(in.GatewayID), nullID(in.ConnectionID),
			in.Tool, in.RequireApproval, in.ExpiresAt, m.PrincipalID).Scan(&id); err != nil {
			return err
		}
		if err := bumpEpoch(ctx, tx, m.WorkspaceID); err != nil {
			return err
		}
		// Audit in the same transaction (ADR-0011).
		return auditAppend(ctx, tx, acct, m, "grant.create", map[string]any{
			"grant_id": id, "effect": in.Effect, "principal_id": in.PrincipalID, "group_id": in.GroupID,
			"gateway_id": in.GatewayID, "connection_id": in.ConnectionID, "tool": in.Tool})
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (a *API) deleteGrant(w http.ResponseWriter, r *http.Request, acct authn.Account, m Member) {
	if !isManager(m) {
		writeErr(w, http.StatusForbidden, "only owners and admins manage access")
		return
	}
	id, ok := pathID(r, "grant")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such grant")
		return
	}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM access_grants WHERE workspace_id = $1 AND id = $2`, m.WorkspaceID, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return apiError{http.StatusNotFound, "no such grant"}
		}
		if err := bumpEpoch(ctx, tx, m.WorkspaceID); err != nil {
			return err
		}
		// Audit in the same transaction (ADR-0011).
		return auditAppend(ctx, tx, acct, m, "grant.delete", map[string]any{"grant_id": id})
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// accessPreview: POST /api/v1/workspaces/{ws}/access-preview. Says whether
// a member could call a tool through a gateway, and why. Nothing is called.
func (a *API) accessPreview(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	var in struct {
		PrincipalID  int64  `json:"principal_id"`
		GatewayID    int64  `json:"gateway_id"`
		ConnectionID int64  `json:"connection_id"`
		Tool         string `json:"tool"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.PrincipalID == 0 {
		in.PrincipalID = m.PrincipalID
	}
	switch {
	case in.PrincipalID != m.PrincipalID && m.Role == "member":
		writeErr(w, http.StatusForbidden, "members can preview only their own access")
		return
	case strings.TrimSpace(in.Tool) == "":
		writeErr(w, http.StatusBadRequest, "tool is required")
		return
	}
	d := policy.Decision{Reason: "plan_required"}
	if m.Plan.GatewayAllowed(a.Now()) {
		ctx := r.Context()
		err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
			var err error
			if d, err = DecideCall(ctx, tx, m.WorkspaceID, in.PrincipalID, in.GatewayID, in.ConnectionID, in.Tool, a.Now()); err != nil || !d.Allowed || d.RequireApproval {
				return err
			}
			// The same daily limit check as real calls, without holding a lock.
			limit, err := DailyLimitReached(ctx, tx, m.WorkspaceID, in.PrincipalID, a.Now(), false)
			if limit > 0 {
				d = policy.Decision{Reason: ReasonDailyLimit}
			}
			return err
		})
		if err != nil {
			a.respondErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"allowed": d.Allowed, "require_approval": d.RequireApproval, "reason": d.Reason,
		"grant_id": d.GrantID, "preview": "nothing was called"})
}

// DecideCall loads what policy.Decide needs for one call and decides it. It
// must run inside InWorkspace. The gateway broker and the access preview both
// call it, so the preview and real calls always agree.
func DecideCall(ctx context.Context, tx *sql.Tx, workspaceID, principalID, gatewayID, connectionID int64, tool string, now time.Time) (policy.Decision, error) {
	req, grants, err := LoadCallInputs(ctx, tx, workspaceID, principalID, gatewayID, connectionID)
	if err != nil {
		return policy.Decision{}, err
	}
	req.Tool, req.Now = tool, now
	return policy.Decide(req, grants), nil
}

// LoadCallInputs loads the principal, gateway, connection and relevant grants
// for calls through one gateway to one connection. Tool discovery loads them
// once and decides every tool in memory. Run it inside InWorkspace.
func LoadCallInputs(ctx context.Context, tx *sql.Tx, workspaceID, principalID, gatewayID, connectionID int64) (policy.Request, []policy.Grant, error) {
	var req policy.Request
	var status string
	err := tx.QueryRowContext(ctx, `SELECT role, status FROM principals WHERE workspace_id = $1 AND id = $2`, workspaceID, principalID).
		Scan(&req.Principal.Role, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return policy.Request{}, nil, apiError{http.StatusNotFound, "no such member"}
	}
	if err != nil {
		return policy.Request{}, nil, err
	}
	req.Principal.ID, req.Principal.Active = principalID, status == "active"
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(array_agg(group_id), '{}') FROM group_members WHERE workspace_id = $1 AND principal_id = $2`,
		workspaceID, principalID).Scan(pq.Array(&req.Principal.Groups)); err != nil {
		return policy.Request{}, nil, err
	}

	var kind string
	var gOwner sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT kind, owner_id FROM gateways WHERE workspace_id = $1 AND id = $2`, workspaceID, gatewayID).Scan(&kind, &gOwner)
	if errors.Is(err, sql.ErrNoRows) {
		return policy.Request{}, nil, apiError{http.StatusNotFound, "no such gateway"}
	}
	if err != nil {
		return policy.Request{}, nil, err
	}
	var selected []int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(array_agg(connection_id), '{}') FROM gateway_connections WHERE workspace_id = $1 AND gateway_id = $2`,
		workspaceID, gatewayID).Scan(pq.Array(&selected)); err != nil {
		return policy.Request{}, nil, err
	}
	req.Gateway = policy.Gateway{ID: gatewayID, Personal: kind == "personal", OwnerID: gOwner.Int64, Connections: map[int64]bool{}}
	for _, c := range selected {
		req.Gateway.Connections[c] = true
	}

	var scope string
	err = tx.QueryRowContext(ctx, `SELECT owner_id, scope FROM connections WHERE workspace_id = $1 AND id = $2`, workspaceID, connectionID).
		Scan(&req.Connection.OwnerID, &scope)
	if errors.Is(err, sql.ErrNoRows) {
		return policy.Request{}, nil, apiError{http.StatusNotFound, "no such connection"}
	}
	if err != nil {
		return policy.Request{}, nil, err
	}
	req.Connection.ID, req.Connection.Personal = connectionID, scope == "personal"

	rows, err := tx.QueryContext(ctx, `SELECT id, effect, COALESCE(principal_id, 0), COALESCE(group_id, 0), COALESCE(gateway_id, 0),
		COALESCE(connection_id, 0), tool_name, require_approval, expires_at
		FROM access_grants WHERE workspace_id = $1 AND (gateway_id = $2 OR connection_id = $3)`, workspaceID, gatewayID, connectionID)
	if err != nil {
		return policy.Request{}, nil, err
	}
	defer rows.Close()
	var grants []policy.Grant
	for rows.Next() {
		var g policy.Grant
		var effect string
		var exp sql.NullTime
		if err := rows.Scan(&g.ID, &effect, &g.PrincipalID, &g.GroupID, &g.GatewayID, &g.ConnectionID, &g.Tool, &g.RequireApproval, &exp); err != nil {
			return policy.Request{}, nil, err
		}
		g.Deny = effect == "deny"
		if exp.Valid {
			t := exp.Time
			g.ExpiresAt = &t
		}
		grants = append(grants, g)
	}
	if err := rows.Err(); err != nil {
		return policy.Request{}, nil, err
	}
	return req, grants, nil
}

// updateGateway: PATCH /api/v1/workspaces/{ws}/gateways/{gateway}
// {"tool_mode": "direct"|"discovery"} (ADR-0006).
func (a *API) updateGateway(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	gid, ok := pathID(r, "gateway")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such gateway")
		return
	}
	var in struct {
		ToolMode string `json:"tool_mode"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.ToolMode != "direct" && in.ToolMode != "discovery" {
		writeErr(w, http.StatusBadRequest, "tool_mode must be direct or discovery")
		return
	}
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		var kind string
		var owner sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT kind, owner_id FROM gateways WHERE workspace_id = $1 AND id = $2`, m.WorkspaceID, gid).Scan(&kind, &owner)
		if errors.Is(err, sql.ErrNoRows) {
			return apiError{http.StatusNotFound, "no such gateway"}
		}
		if err != nil {
			return err
		}
		if (kind == "shared" && !isManager(m)) || (kind == "personal" && owner.Int64 != m.PrincipalID) {
			return apiError{http.StatusForbidden, "you can't change this gateway"}
		}
		_, err = tx.ExecContext(ctx, `UPDATE gateways SET tool_mode = $1 WHERE workspace_id = $2 AND id = $3`, in.ToolMode, m.WorkspaceID, gid)
		return err
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": gid, "tool_mode": in.ToolMode})
}

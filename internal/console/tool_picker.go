package console

import (
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mcpkg/mcpkg/internal/authn"
)

// maxPickedTools bounds how many tools one batch of rules may name.
const maxPickedTools = 200

// toolPickerRoutes serves the access rule dialog's tool picker. The dialog
// lists a connection's tools (GET .../connections/{connection}/tools), the
// admin ticks the ones a member or group may call, or may not, and this adds
// a rule for each.
func (a *API) toolPickerRoutes() {
	ws := "/api/v1/workspaces/{ws}"
	a.mux.HandleFunc("POST "+ws+"/grants/batch", a.member(a.createGrants))
}

// createGrants adds one access rule per ticked tool, all for the same member
// or group and connection, in one transaction: every rule is added, or none
// is. Like createGrant, it audits each rule and bumps the policy epoch.
func (a *API) createGrants(w http.ResponseWriter, r *http.Request, acct authn.Account, m Member) {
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
		Tools           []string   `json:"tools"`
		RequireApproval bool       `json:"require_approval"`
		ExpiresAt       *time.Time `json:"expires_at"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Effect == "" {
		in.Effect = "allow"
	}
	tools, problem := pickedTools(in.Tools)
	switch {
	case in.Effect != "allow" && in.Effect != "deny":
		problem = "effect must be allow or deny"
	case (in.PrincipalID == 0) == (in.GroupID == 0):
		problem = "give exactly one of principal_id and group_id"
	case in.ConnectionID == 0:
		problem = "tool rules need a connection_id"
	case in.ExpiresAt != nil && !in.ExpiresAt.After(a.Now()):
		problem = "expires_at must be in the future"
	}
	if problem != "" {
		writeErr(w, http.StatusBadRequest, problem)
		return
	}
	ids := make([]int64, 0, len(tools))
	ctx := r.Context()
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		ids = ids[:0]
		for _, tool := range tools {
			var id int64
			if err := tx.QueryRowContext(ctx, `INSERT INTO access_grants (workspace_id, effect, principal_id, group_id, gateway_id, connection_id,
					tool_name, require_approval, expires_at, created_by) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
				m.WorkspaceID, in.Effect, nullID(in.PrincipalID), nullID(in.GroupID), nullID(in.GatewayID), nullID(in.ConnectionID),
				tool, in.RequireApproval, in.ExpiresAt, m.PrincipalID).Scan(&id); err != nil {
				return err
			}
			// Audit in the same transaction (ADR-0011): one event per rule,
			// as createGrant writes.
			if err := auditAppend(ctx, tx, acct, m, "grant.create", map[string]any{
				"grant_id": id, "effect": in.Effect, "principal_id": in.PrincipalID, "group_id": in.GroupID,
				"gateway_id": in.GatewayID, "connection_id": in.ConnectionID, "tool": tool}); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return bumpEpoch(ctx, tx, m.WorkspaceID)
	})
	if err != nil {
		a.respondErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ids": ids})
}

// pickedTools trims and de-duplicates the ticked tool names, keeping their
// order, and says what is wrong with them, if anything. An empty name would
// mean every tool, which the picker's All tools box asks for instead.
func pickedTools(names []string) ([]string, string) {
	if len(names) == 0 {
		return nil, "pick at least one tool"
	}
	if len(names) > maxPickedTools {
		return nil, fmt.Sprintf("pick at most %d tools at once", maxPickedTools)
	}
	out := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		switch {
		case name == "":
			return nil, "tool names can't be empty; use All tools for every tool"
		case len(name) > 128:
			return nil, "tool name too long"
		case !seen[name]:
			seen[name] = true
			out = append(out, name)
		}
	}
	return out, ""
}

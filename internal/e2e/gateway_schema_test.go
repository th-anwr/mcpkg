package e2e

import (
	"context"
	"testing"
)

// The gateway schema must make cross-workspace references impossible, and
// reject malformed gateways and grants, whatever the application does.
func TestGatewaySchemaKeepsWorkspacesApart(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	id := func(q string, args ...any) int64 {
		t.Helper()
		var v int64
		if err := conn.QueryRowContext(ctx, q, args...).Scan(&v); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return v
	}
	rejects := func(what, q string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, q, args...); err == nil {
			t.Errorf("accepted %s", what)
		}
	}

	acct := id(`INSERT INTO accounts (idp, subject) VALUES ('test', 'u1') RETURNING id`)
	workspace := func(pub string) (ws, owner int64) {
		ws = id(`INSERT INTO workspaces (public_id, name, created_by, trial_ends_at) VALUES ($1, $1, $2, now() + interval '30 days') RETURNING id`, pub, acct)
		owner = id(`INSERT INTO principals (workspace_id, kind, account_id, role) VALUES ($1, 'member', $2, 'owner') RETURNING id`, ws, acct)
		return ws, owner
	}
	wa, pa := workspace("ws-a")
	wb, pb := workspace("ws-b")
	gwA := id(`INSERT INTO gateways (workspace_id, public_id, kind, name) VALUES ($1, 'gw-a', 'shared', 'eng') RETURNING id`, wa)
	newConn := func(ws, owner int64) int64 {
		return id(`INSERT INTO connections (workspace_id, owner_id, scope, name, endpoint_url, custody_mode)
			VALUES ($1, $2, 'workspace', 'github', 'https://api.example.com/mcp', 'managed') RETURNING id`, ws, owner)
	}
	connA, connB := newConn(wa, pa), newConn(wb, pb)

	rejects("another workspace's connection in a gateway (as A)",
		`INSERT INTO gateway_connections (workspace_id, gateway_id, connection_id) VALUES ($1, $2, $3)`, wa, gwA, connB)
	rejects("another workspace's connection in a gateway (as B)",
		`INSERT INTO gateway_connections (workspace_id, gateway_id, connection_id) VALUES ($1, $2, $3)`, wb, gwA, connB)
	rejects("a grant naming another workspace's principal",
		`INSERT INTO access_grants (workspace_id, effect, principal_id, gateway_id, created_by) VALUES ($1, 'allow', $2, $3, $4)`, wa, pb, gwA, pa)
	rejects("a grant without a subject",
		`INSERT INTO access_grants (workspace_id, effect, gateway_id, created_by) VALUES ($1, 'allow', $2, $3)`, wa, gwA, pa)
	rejects("a tool grant without a connection",
		`INSERT INTO access_grants (workspace_id, effect, principal_id, gateway_id, tool_name, created_by) VALUES ($1, 'allow', $2, $3, 'search', $2)`, wa, pa, gwA)
	rejects("a personal gateway without an owner",
		`INSERT INTO gateways (workspace_id, public_id, kind, name) VALUES ($1, 'gw-p', 'personal', 'mine')`, wa)
	rejects("a plain-http endpoint",
		`INSERT INTO connections (workspace_id, owner_id, scope, name, endpoint_url, custody_mode) VALUES ($1, $2, 'workspace', 'insecure', 'http://example.com/mcp', 'managed')`, wa, pa)
	rejects("a member principal without an account",
		`INSERT INTO principals (workspace_id, kind, role) VALUES ($1, 'member', 'member')`, wa)

	if _, err := conn.ExecContext(ctx, `INSERT INTO gateway_connections (workspace_id, gateway_id, connection_id) VALUES ($1, $2, $3)`, wa, gwA, connA); err != nil {
		t.Errorf("same-workspace selection rejected: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO access_grants (workspace_id, effect, principal_id, gateway_id, created_by) VALUES ($1, 'allow', $2, $3, $2)`, wa, pa, gwA); err != nil {
		t.Errorf("same-workspace grant rejected: %v", err)
	}
}

package e2e

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"
)

// H3 gate, owned by the reviewer. It failed on main until H3 was fixed. It
// runs in the go job, which the deploy gate requires. If it fails, fix the
// code, not the gate.

// TestM1_AuditRowsAreRowSecured checks audit and outbox access on an
// mcpkg_app pool, as in production (H3, ADR-0011). A workspace scope reads
// only its own workspace's audit rows, and with no scope the runtime role
// reads none. No role that mcpkg_app can assume reads the outbox, which has
// no workspace_id, but a separate service role can. No role that mcpkg_app
// can assume writes audit_events directly: mcpkg_audit_append is the only
// write path, and it still works in and out of a scope, as does the outbox
// insert that the gateway makes in a scope.
func TestM1_AuditRowsAreRowSecured(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()

	// Two workspaces' events and a platform event, each with an outbox row.
	// The test's superuser writes them, and no policy restricts it.
	for _, ws := range []string{"101", "202", ""} {
		var id string
		if err := conn.QueryRowContext(ctx, `SELECT mcpkg_audit_append(jsonb_build_object('workspace_id', $1::text, 'action', 'h3.gate'))`, ws).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO outbox (event_id, topic) VALUES ($1, 'h3.gate')`, id); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := conn.ExecContext(ctx, `ALTER ROLE `+runtimeRole+` LOGIN PASSWORD 'acceptance'`); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(runtimeRole, "acceptance")
	rt, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	denied := func(err error) bool {
		return err != nil && strings.Contains(err.Error(), "permission denied")
	}
	// inScope runs fn as mcpkg_tenant in a workspace scope, as
	// console.InWorkspaceTx does, then rolls back.
	inScope := func(ws string, fn func(*sql.Tx) error) error {
		t.Helper()
		tx, err := rt.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `SET LOCAL ROLE mcpkg_tenant`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `SELECT set_config('mcpkg.workspace_id', $1, true)`, ws); err != nil {
			t.Fatal(err)
		}
		return fn(tx)
	}

	// With no workspace scope, the runtime role reads no audit rows.
	var unscoped int
	if err := rt.QueryRowContext(ctx, `SELECT count(*) FROM audit_events`).Scan(&unscoped); err != nil && !denied(err) {
		t.Fatal(err)
	}
	if unscoped != 0 {
		t.Errorf("NOT BUILT (M1, H3): with no workspace scope, %s reads %d audit rows, want none", runtimeRole, unscoped)
	}

	// A workspace scope reads its own audit rows only.
	var total, own int
	if err := inScope("101", func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE workspace_id = 101) FROM audit_events`).Scan(&total, &own)
	}); err != nil {
		t.Fatalf("in workspace 101's scope, reading audit_events: %v", err)
	}
	if total != 1 || own != 1 {
		t.Errorf("NOT BUILT (M1, H3): in workspace 101's scope, mcpkg_tenant reads %d audit rows, %d of them workspace 101's; want only its 1, with other workspaces' rows and platform events hidden", total, own)
	}

	// The outbox has no workspace_id, so a workspace scope must not read it.
	var queued int
	if err := inScope("101", func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT count(*) FROM outbox`).Scan(&queued)
	}); err != nil && !denied(err) {
		t.Fatalf("in workspace 101's scope, reading outbox: %v", err)
	}
	if queued != 0 {
		t.Errorf("NOT BUILT (M1, H3): in workspace 101's scope, mcpkg_tenant reads %d outbox rows, every workspace's; only a service role may read the outbox", queued)
	}

	// No role that mcpkg_app can assume, itself included, reads the outbox or
	// writes audit_events directly.
	rows, err := conn.QueryContext(ctx, `SELECT r.rolname,
		has_table_privilege(r.oid, 'outbox', 'SELECT'),
		has_table_privilege(r.oid, 'audit_events', 'INSERT'),
		has_table_privilege(r.oid, 'audit_events', 'UPDATE'),
		has_table_privilege(r.oid, 'audit_events', 'DELETE')
		FROM pg_roles r WHERE pg_has_role($1::name, r.oid, 'MEMBER') ORDER BY 1`, runtimeRole)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	assumable := map[string]bool{}
	for rows.Next() {
		var role string
		var readOutbox, insert, update, del bool
		if err := rows.Scan(&role, &readOutbox, &insert, &update, &del); err != nil {
			t.Fatal(err)
		}
		assumable[role] = true
		if readOutbox {
			t.Errorf("NOT BUILT (M1, H3): %s can read outbox, and %s can assume it; only a service role may read the outbox", role, runtimeRole)
		}
		if insert || update || del {
			t.Errorf("NOT BUILT (M1, H3): %s can write audit_events directly (insert=%v update=%v delete=%v), and %s can assume it; mcpkg_audit_append must be the only write path", role, insert, update, del, runtimeRole)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if !assumable[runtimeRole] || !assumable["mcpkg_tenant"] {
		t.Fatalf("the roles %s can assume are %v; want %s and mcpkg_tenant among them", runtimeRole, assumable, runtimeRole)
	}

	// A service role, apart from the table owner and superusers, can read the
	// outbox, and mcpkg_app can't assume it.
	var services int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM pg_roles r
		WHERE NOT r.rolsuper AND r.rolname NOT LIKE 'pg\_%'
		AND r.oid <> (SELECT relowner FROM pg_class WHERE oid = 'outbox'::regclass)
		AND NOT pg_has_role($1::name, r.oid, 'MEMBER')
		AND has_table_privilege(r.oid, 'outbox', 'SELECT')`, runtimeRole).Scan(&services); err != nil {
		t.Fatal(err)
	}
	if services == 0 {
		t.Errorf("NOT BUILT (M1, H3): no service role can read outbox; a relay role that %s can't assume must be able to", runtimeRole)
	}

	// A direct insert into audit_events is refused.
	tx, err := rt.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_events (event_id, action) VALUES ('evt_h3_forged', 'h3.forged')`); err == nil {
		t.Errorf("NOT BUILT (M1, H3): %s inserted an audit row directly; mcpkg_audit_append must be the only write path", runtimeRole)
	}
	_ = tx.Rollback()

	// The real write paths still work: the helper with and without a scope,
	// and the outbox insert in a scope, as the gateway's admission makes it.
	var id string
	if err := rt.QueryRowContext(ctx, `SELECT mcpkg_audit_append('{"action": "h3.unscoped"}'::jsonb)`).Scan(&id); err != nil {
		t.Errorf("with no workspace scope, %s can't append through mcpkg_audit_append: %v", runtimeRole, err)
	}
	if err := inScope("101", func(tx *sql.Tx) error {
		var ev string
		if err := tx.QueryRowContext(ctx, `SELECT mcpkg_audit_append(jsonb_build_object('workspace_id', '101', 'action', 'h3.scoped'))`).Scan(&ev); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO outbox (event_id, topic) VALUES ($1, 'h3.scoped')`, ev)
		return err
	}); err != nil {
		t.Errorf("in workspace 101's scope, appending an audit row and its outbox row fails, but the gateway's admission does both (ADR-0011): %v", err)
	}
}

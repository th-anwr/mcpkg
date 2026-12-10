package e2e

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
)

// M4 gate (fix list), owned by the reviewer. It failed on main until audit and
// outbox rows had a retention job. It runs in the go job, which the deploy
// gate requires. If it fails, fix the code, not the gate.

// TestM1_AuditAndOutboxRowsExpire checks the retention helper that the
// scheduler calls on its mcpkg_app pool (ADR-0011: customer audit 90 days).
// mcpkg_audit_prune(keep_days, batch) deletes at most batch audit events older
// than keep_days, oldest first, together with their outbox rows, and returns
// how many events it deleted. It never deletes an event younger than 90 days,
// whatever keep_days says, so the runtime role can't erase recent history.
func TestM1_AuditAndOutboxRowsExpire(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()

	// Events 400, 200, 100, 60 and 0 days old, written by the test's
	// superuser. All but the 200-day one have an outbox row.
	for _, days := range []int{400, 200, 100, 60, 0} {
		id := fmt.Sprintf("evt_m4_%d", days)
		if _, err := conn.ExecContext(ctx, `INSERT INTO audit_events (event_id, at, action) VALUES ($1, now() - make_interval(days => $2::int), 'm4.gate')`, id, days); err != nil {
			t.Fatal(err)
		}
		if days == 200 {
			continue
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO outbox (event_id, topic) VALUES ($1, 'm4.gate')`, id); err != nil {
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

	// ages lists the ages, in days, of the rows a query returns, oldest first.
	ages := func(q string) string {
		t.Helper()
		rows, err := conn.QueryContext(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			got = append(got, strings.TrimPrefix(id, "evt_m4_"))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(got, " ")
	}
	check := func(keep, batch int, wantN int64, wantEvents, wantOutbox string) {
		t.Helper()
		var n int64
		err := rt.QueryRowContext(ctx, `SELECT mcpkg_audit_prune($1, $2)`, keep, batch).Scan(&n)
		if err != nil && strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("NOT BUILT (M1, fix list M4): audit and outbox rows are never deleted. Add a retention helper mcpkg_audit_prune(keep_days, batch) that the scheduler calls as %s (ADR-0011: customer audit 90 days): %v", runtimeRole, err)
		}
		if err != nil {
			t.Fatalf("as %s, mcpkg_audit_prune(%d, %d): %v", runtimeRole, keep, batch, err)
		}
		events := ages(`SELECT event_id FROM audit_events WHERE action = 'm4.gate' ORDER BY at`)
		outbox := ages(`SELECT event_id FROM outbox WHERE topic = 'm4.gate' ORDER BY id`)
		if n != wantN || events != wantEvents || outbox != wantOutbox {
			t.Errorf("mcpkg_audit_prune(%d, %d) deleted %d events and left events aged %q, outbox rows for %q; want %d deleted, events %q, outbox rows %q", keep, batch, n, events, outbox, wantN, wantEvents, wantOutbox)
		}
	}

	// A longer retention is honoured: only the 400-day event goes, with its
	// outbox row.
	check(365, 10, 1, "200 100 60 0", "100 60 0")
	// Less than 90 days still keeps 90 days, and batch caps each call, oldest
	// first.
	check(1, 1, 1, "100 60 0", "100 60 0")
	check(0, 10, 1, "60 0", "60 0")
	check(0, 10, 0, "60 0", "60 0")
}

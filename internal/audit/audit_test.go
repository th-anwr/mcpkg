package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
)

type fakeExec struct {
	query string
	args  []any
	row   []any
}

func (f *fakeExec) ExecContext(_ context.Context, q string, args ...any) (sql.Result, error) {
	f.query, f.args = q, args
	return nil, nil
}

func (f *fakeExec) QueryRowContext(_ context.Context, q string, args ...any) *sql.Row {
	f.query, f.args = q, args
	return &sql.Row{}
}

// TestAppendShape: Append goes through the SECURITY DEFINER helper with a
// JSON object that carries exactly the allowlisted fields, and a missing
// event id is filled in.
func TestAppendShape(t *testing.T) {
	q := &fakeExec{row: []any{"evt_1"}}
	// QueryRowContext returns a Row we can't scan in the fake; call Append and
	// check only the query and args were built.
	_, _ = Append(context.Background(), q, Event{
		ActorKind: "account", ActorID: 7, AccountID: 7, WorkspaceID: 3,
		Action: "grant.create", Payload: map[string]any{"grant_id": 9},
	})
	if q.query != `SELECT mcpkg_audit_append($1::jsonb)` {
		t.Fatalf("query = %q", q.query)
	}
	if len(q.args) != 1 {
		t.Fatalf("args = %v", q.args)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(q.args[0].(string)), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["action"] != "grant.create" || doc["actor_kind"] != "account" || doc["actor_id"] != float64(7) {
		t.Errorf("event fields wrong: %v", doc)
	}
	if doc["event_id"] == "" || doc["event_id"] == "evt_1" {
		t.Errorf("event id must be generated server-side or by the caller: %v", doc["event_id"])
	}
	for _, key := range []string{"actor_kind", "actor_id", "account_id", "workspace_id", "gateway_id",
		"owner_account_id", "action", "decision", "stage", "outcome", "error_class", "payload",
		"policy_version", "schema_version", "request_id", "trace_id", "event_id"} {
		if _, ok := doc[key]; !ok {
			t.Errorf("missing allowlisted field %q in %v", key, doc)
		}
	}
}

func TestOutboxShape(t *testing.T) {
	q := &fakeExec{}
	if err := Outbox(context.Background(), q, "evt_1", "t", map[string]any{"a": 1}, ""); err != nil {
		t.Fatal(err)
	}
	if q.query == "" || q.args == nil || len(q.args) != 4 {
		t.Fatalf("outbox insert shape: %q %v", q.query, q.args)
	}
}

func TestEventID(t *testing.T) {
	if EventID() == EventID() {
		t.Fatal("event ids must be unique")
	}
}

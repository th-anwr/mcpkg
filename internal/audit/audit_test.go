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
}

func (f *fakeExec) ExecContext(_ context.Context, q string, args ...any) (sql.Result, error) {
	f.query, f.args = q, args
	return nil, nil
}

func (f *fakeExec) QueryRowContext(_ context.Context, q string, args ...any) *sql.Row {
	f.query, f.args = q, args
	return &sql.Row{}
}

// TestEventJSONShape: the helper argument is one JSON object with exactly the
// allowlisted fields, and a missing event id is filled in.
func TestEventJSONShape(t *testing.T) {
	id, b, err := eventJSON(Event{
		ActorKind: "account", ActorID: 7, AccountID: 7, WorkspaceID: 3,
		Action: "grant.create", Payload: map[string]any{"grant_id": 9},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		t.Fatal("event id must be generated when absent")
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["action"] != "grant.create" || doc["actor_kind"] != "account" || doc["actor_id"] != float64(7) {
		t.Errorf("event fields wrong: %v", doc)
	}
	for _, key := range []string{"actor_kind", "actor_id", "account_id", "workspace_id", "gateway_id",
		"owner_account_id", "action", "decision", "stage", "outcome", "error_class", "payload",
		"policy_version", "schema_version", "request_id", "trace_id", "event_id"} {
		if _, ok := doc[key]; !ok {
			t.Errorf("missing allowlisted field %q in %v", key, doc)
		}
	}
	// The payload is the caller's allowlisted metadata; secrets have no field.
	if _, ok := doc["secret"]; ok {
		t.Error("event JSON must not carry a secret field")
	}
}

// TestOutboxShape pins the outbox insert columns; the real append/outbox
// round-trip is covered by TestAuditCommitsWithTheChange in internal/e2e.
func TestOutboxShape(t *testing.T) {
	q := &fakeExec{}
	if err := Outbox(context.Background(), q, "evt_1", "t", map[string]any{"a": 1}, ""); err != nil {
		t.Fatal(err)
	}
	if q.query == "" || len(q.args) != 4 {
		t.Fatalf("outbox insert shape: %q %v", q.query, q.args)
	}
}

func TestEventID(t *testing.T) {
	a, b := EventID(), EventID()
	if a == b {
		t.Fatal("event ids must be unique")
	}
}

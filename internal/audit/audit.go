// Package audit writes durable, append-only audit events and outbox rows
// (ADR-0011). Callers append inside the same transaction as the change they
// describe; the rows go through the SECURITY DEFINER helper mcpkg_audit_append
// and a direct INSERT on outbox, so the runtime role needs no direct grant on
// audit_events. Payloads are allowlisted metadata — never tokens, DEKs,
// scripts, tool arguments or results.
package audit

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// Executor is *sql.Tx or *sql.DB: Append works inside an open transaction.
type Executor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Event is one audit row. Only these fields reach the database.
type Event struct {
	EventID        string
	ActorKind      string // account | principal | service | system
	ActorID        int64  // acting principal or account (0 for system)
	AccountID      int64  // the acting human's account (0 for system)
	WorkspaceID    int64  // 0 = platform event
	GatewayID      int64
	OwnerAccountID int64
	Action         string // e.g. grant.create, member.remove, gateway.call.admit
	Decision       string
	Stage          string // admitted | dispatched | succeeded | failed | ...
	Outcome        string
	ErrorClass     string
	Payload        map[string]any
	PolicyVersion  int64
	SchemaVersion  int64
	RequestID      string
	TraceID        string
}

// EventID returns a fresh random event id.
func EventID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "evt_" + hex.EncodeToString(b)
}

// Append writes one event through mcpkg_audit_append and returns its id.
// It must run inside the transaction that performs the audited change.
func Append(ctx context.Context, q Executor, e Event) (string, error) {
	_, b, err := eventJSON(e)
	if err != nil {
		return "", err
	}
	var id string
	if err := q.QueryRowContext(ctx, `SELECT mcpkg_audit_append($1::jsonb)`, string(b)).Scan(&id); err != nil {
		return "", err
	}
	return id, nil
}

// eventJSON builds the allowlisted helper argument and the event id to use.
func eventJSON(e Event) (string, []byte, error) {
	if e.EventID == "" {
		e.EventID = EventID()
	}
	if e.ActorKind == "" {
		e.ActorKind = "system"
	}
	if e.SchemaVersion == 0 {
		e.SchemaVersion = 1
	}
	payload := e.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	b, err := json.Marshal(map[string]any{
		"event_id":         e.EventID,
		"actor_kind":       e.ActorKind,
		"actor_id":         e.ActorID,
		"account_id":       e.AccountID,
		"workspace_id":     nullInt(e.WorkspaceID),
		"gateway_id":       nullInt(e.GatewayID),
		"owner_account_id": nullInt(e.OwnerAccountID),
		"action":           e.Action,
		"decision":         e.Decision,
		"stage":            e.Stage,
		"outcome":          e.Outcome,
		"error_class":      e.ErrorClass,
		"payload":          payload,
		"policy_version":   e.PolicyVersion,
		"schema_version":   e.SchemaVersion,
		"request_id":       e.RequestID,
		"trace_id":         e.TraceID,
	})
	if err == nil && len(b) > 64<<10 {
		return "", nil, errors.New("audit: event exceeds metadata limit")
	}
	return e.EventID, b, err
}

// Outbox queues one delivery record referencing an appended event. DedupeKey
// may be empty. Same transaction as Append.
func Outbox(ctx context.Context, q Executor, eventID, topic string, payload map[string]any, dedupeKey string) error {
	if payload == nil {
		payload = map[string]any{}
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if len(b) > 16<<10 {
		return errors.New("audit: outbox metadata exceeds limit")
	}
	var dedupe any
	if dedupeKey != "" {
		dedupe = dedupeKey
	}
	_, err = q.ExecContext(ctx, `INSERT INTO outbox (event_id, topic, payload, dedupe_key) VALUES ($1, $2, $3::jsonb, $4)`,
		eventID, topic, string(b), dedupe)
	return err
}

// MinRetentionDays is the shortest audit retention: mcpkg_audit_prune never
// deletes an event younger than this (ADR-0011: customer audit 90 days).
const MinRetentionDays = 90

// pruneBatch is how many events one mcpkg_audit_prune call deletes, each call
// in its own short transaction.
const pruneBatch = 5000

// pruneBatches caps one Prune pass; the next housekeeping pass goes on.
const pruneBatches = 100

// Prune deletes audit events older than keepDays, with their outbox rows,
// through mcpkg_audit_prune, and returns how many events it deleted. It takes
// a pool, not a transaction, so each batch commits on its own.
func Prune(ctx context.Context, db *sql.DB, keepDays int) (int64, error) {
	var total int64
	for i := 0; i < pruneBatches; i++ {
		var n int64
		if err := db.QueryRowContext(ctx, `SELECT mcpkg_audit_prune($1, $2)`, keepDays, pruneBatch).Scan(&n); err != nil {
			return total, err
		}
		total += n
		if n < pruneBatch {
			break
		}
	}
	return total, nil
}

func nullInt(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

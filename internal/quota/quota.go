// Package quota reserves logical calls; units are not model tokens or money.
package quota

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrLimit = errors.New("quota: limit reached")

// Reserve runs after inserting invocations and before admission commits.
// limit MUST come from current server-side policy, never request parameters.
// Any error requires rolling back the caller's entire transaction.
func Reserve(ctx context.Context, tx *sql.Tx, ws, principal, invocation, units, limit int64, now time.Time) error {
	if units <= 0 || limit < 0 {
		return errors.New("quota: invalid reservation")
	}
	day := now.UTC().Format("2006-01-02")
	_, err := tx.ExecContext(ctx, `INSERT INTO usage_buckets(workspace_id,principal_id,period_start,limit_units)
		VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, ws, principal, day, limit)
	if err != nil {
		return err
	}
	// Serialize the budget before checking reservation idempotency.
	var budget int64
	err = tx.QueryRowContext(ctx, `SELECT limit_units FROM usage_buckets
		WHERE workspace_id=$1 AND principal_id=$2 AND period_start=$3 FOR UPDATE`, ws, principal, day).Scan(&budget)
	if err != nil {
		return err
	}
	var oldUnits, oldPrincipal int64
	var oldDay, state string
	err = tx.QueryRowContext(ctx, `SELECT units,principal_id,period_start::text,state FROM usage_reservations
		WHERE workspace_id=$1 AND invocation_id=$2`, ws, invocation).Scan(&oldUnits, &oldPrincipal, &oldDay, &state)
	if err == nil {
		if oldUnits != units || oldPrincipal != principal || oldDay != day || state != "reserved" {
			return errors.New("quota: reservation conflict")
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// Postgres types an UPDATE's WHERE clause before its SET list, so the
	// casts below fix $4 and $5 as bigint; untyped, "$4<=$5" makes them text.
	res, err := tx.ExecContext(ctx, `UPDATE usage_buckets SET reserved_units=reserved_units+$4,limit_units=$5
		WHERE workspace_id=$1 AND principal_id=$2 AND period_start=$3
		AND $4::bigint<=$5::bigint AND used_units<=$5-$4 AND reserved_units<=$5-$4-used_units`, ws, principal, day, units, limit)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrLimit
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO usage_reservations(workspace_id,invocation_id,principal_id,period_start,units,state)
		VALUES($1,$2,$3,$4,$5,'reserved')`, ws, invocation, principal, day, units)
	return err
}

// Finish charges a dispatched logical call, including an unknown outcome.
// Release only when it is proven that dispatch never occurred. No TTL refund.
func Finish(ctx context.Context, tx *sql.Tx, ws, invocation int64, charge bool) error {
	var principal, units int64
	var day, state string
	err := tx.QueryRowContext(ctx, `SELECT principal_id,period_start::text,units,state FROM usage_reservations
		WHERE workspace_id=$1 AND invocation_id=$2`, ws, invocation).Scan(&principal, &day, &units, &state)
	if err != nil {
		return err
	}
	// Same bucket -> reservation lock order as Reserve.
	var dummy int64
	err = tx.QueryRowContext(ctx, `SELECT limit_units FROM usage_buckets WHERE workspace_id=$1 AND principal_id=$2
		AND period_start=$3 FOR UPDATE`, ws, principal, day).Scan(&dummy)
	if err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `SELECT state FROM usage_reservations WHERE workspace_id=$1 AND invocation_id=$2 FOR UPDATE`, ws, invocation).Scan(&state)
	if err != nil {
		return err
	}
	target, charged := "released", int64(0)
	if charge {
		target, charged = "settled", units
	}
	if state == target {
		return nil
	}
	if state != "reserved" {
		return errors.New("quota: conflicting terminal outcome")
	}
	res, err := tx.ExecContext(ctx, `UPDATE usage_buckets SET reserved_units=reserved_units-$4,used_units=used_units+$5
		WHERE workspace_id=$1 AND principal_id=$2 AND period_start=$3 AND reserved_units >= $4`, ws, principal, day, units, charged)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("quota: inconsistent budget")
	}
	_, err = tx.ExecContext(ctx, `UPDATE usage_reservations SET state=$3 WHERE workspace_id=$1 AND invocation_id=$2`, ws, invocation, target)
	return err
}

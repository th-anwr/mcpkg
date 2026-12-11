package queue

import (
	"context"
	"database/sql"
	"errors"
)

var ErrLeaseLost = errors.New("queue: lease lost")

func affectedLease(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrLeaseLost
	}
	return nil
}

// Commit fences BOTH stored effects and job completion. write must do only
// bounded SQL through tx, never HTTP, hooks, container work or q.DB writes.
func (q *Queue) Commit(ctx context.Context, j Job, write func(*sql.Tx) error) error {
	tx, err := q.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM jobs WHERE id=$1 AND lease_epoch=$2 AND locked_by=$3
		AND state='running' AND locked_until>clock_timestamp() FOR UPDATE`, j.ID, j.LeaseEpoch, j.LeaseOwner).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrLeaseLost
	}
	if err != nil {
		return err
	}
	if err = write(tx); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE jobs SET state='done',locked_by=NULL,locked_until=NULL,updated_at=now()
		WHERE id=$1 AND lease_epoch=$2 AND locked_by=$3 AND state='running' AND locked_until>clock_timestamp()`, j.ID, j.LeaseEpoch, j.LeaseOwner)
	if err = affectedLease(res, err); err != nil {
		return err
	}
	return tx.Commit()
}

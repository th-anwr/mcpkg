package queue

import (
	"context"
	"errors"
	"time"
)

// Heartbeat is optional for long scan jobs. A lease that has expired cannot
// be resurrected. Cancellation on ErrLeaseLost belongs to the worker loop.
func (q *Queue) Heartbeat(ctx context.Context, j Job, extension time.Duration) error {
	if extension < time.Second || extension > 10*time.Minute {
		return errors.New("queue: invalid lease extension")
	}
	res, err := q.DB.ExecContext(ctx, `UPDATE jobs SET locked_until=now()+make_interval(secs=>$4)
 WHERE id=$1 AND lease_epoch=$2 AND locked_by=$3 AND state='running' AND locked_until>now()`, j.ID, j.LeaseEpoch, j.LeaseOwner, extension.Seconds())
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("queue: lease lost")
	}
	return nil
}

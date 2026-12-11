// Package outbox implements at-least-once audit export with fenced leases.
package outbox

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type Relay struct {
	DB         *sql.DB      // Dedicated login that can SET ROLE mcpkg_outbox_relay.
	HTTP       *http.Client // Egress guarded. Endpoint is operator configured.
	Endpoint   string
	SigningKey []byte // At least 32 random bytes, from a secret manager.
	Worker     string
}

// Once claims one record; the scheduler calls it again until it returns false.
// The receiver must durably deduplicate X-Mcpkg-Event-ID before returning 2xx.
func (r *Relay) Once(ctx context.Context) (bool, error) {
	u, err := url.Parse(r.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || len(r.SigningKey) < 32 || r.Worker == "" || r.HTTP == nil {
		return false, errors.New("outbox: invalid relay configuration")
	}
	var id, epoch int64
	var eventID string
	var payload []byte
	err = r.DB.QueryRowContext(ctx, `WITH claimed AS (
		UPDATE outbox SET locked_by=$1, locked_until=now()+interval '2 minutes',
			lease_epoch=lease_epoch+1, attempts=attempts+1
		WHERE id=(SELECT id FROM outbox WHERE delivered_at IS NULL AND attempts<20
			AND next_attempt_at<=now() AND (locked_until IS NULL OR locked_until<now())
			ORDER BY next_attempt_at,id FOR UPDATE SKIP LOCKED LIMIT 1)
		RETURNING id,event_id,lease_epoch
	) SELECT c.id,c.lease_epoch,c.event_id,jsonb_build_object(
		'event_id',a.event_id,'at',a.at,'workspace_id',a.workspace_id,
		'actor_kind',a.actor_kind,'actor_id',a.actor_id,'account_id',a.account_id,
		'action',a.action,'decision',a.decision,'stage',a.stage,'outcome',a.outcome,
		'error_class',a.error_class,'payload',a.payload,'request_id',a.request_id,
		'trace_id',a.trace_id,'schema_version',a.schema_version)::text
	FROM claimed c JOIN audit_events a ON a.event_id=c.event_id`, r.Worker).
		Scan(&id, &epoch, &eventID, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if len(payload) > 256<<10 {
		_, err = r.DB.ExecContext(ctx, `UPDATE outbox SET attempts=20,locked_by=NULL,locked_until=NULL
			WHERE id=$1 AND lease_epoch=$2 AND locked_by=$3`, id, epoch, r.Worker)
		if err != nil {
			return true, err
		}
		return true, errors.New("outbox: oversized event requires operator review")
	}

	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, r.SigningKey)
	_, _ = mac.Write([]byte(stamp + "."))
	_, _ = mac.Write(payload)
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, r.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return true, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Mcpkg-Event-ID", eventID)
	req.Header.Set("X-Mcpkg-Timestamp", stamp)
	req.Header.Set("X-Mcpkg-Signature", hex.EncodeToString(mac.Sum(nil)))
	hc := *r.HTTP
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, sendErr := hc.Do(req)
	delivered := false
	if resp != nil {
		delivered = sendErr == nil && resp.StatusCode >= 200 && resp.StatusCode < 300
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
	finishCtx, finishCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer finishCancel()
	res, err := r.DB.ExecContext(finishCtx, `UPDATE outbox SET
		delivered_at=CASE WHEN $4 THEN now() ELSE NULL END,
		next_attempt_at=now()+make_interval(secs=>LEAST(3600,5*power(2,LEAST(attempts,10)))::double precision),
		locked_by=NULL,locked_until=NULL
		WHERE id=$1 AND lease_epoch=$2 AND locked_by=$3 AND delivered_at IS NULL`, id, epoch, r.Worker, delivered)
	if err != nil {
		return true, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return true, err
	}
	if n != 1 {
		return true, errors.New("outbox: lease lost")
	}
	if !delivered {
		return true, fmt.Errorf("outbox: delivery pending for %s", eventID)
	}
	return true, nil
}

// Package auditreceiver is the archive side of the audit outbox relay: it
// verifies the relay's signature and stores each event once, immutably.
package auditreceiver

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"
)

// Receiver accepts signed audit events into a separate archive database.
type Receiver struct {
	DB  *sql.DB
	Key []byte
	Now func() time.Time
}

func (h Receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	if h.DB == nil || len(h.Key) < 32 || h.Now == nil {
		w.WriteHeader(503)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	if err != nil {
		w.WriteHeader(413)
		return
	}
	stamp := r.Header.Get("X-Mcpkg-Timestamp")
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	delta := h.Now().Sub(time.Unix(seconds, 0))
	if err != nil || delta < -5*time.Minute || delta > 5*time.Minute {
		w.WriteHeader(401)
		return
	}
	got, err := hex.DecodeString(r.Header.Get("X-Mcpkg-Signature"))
	if err != nil {
		w.WriteHeader(401)
		return
	}
	mac := hmac.New(sha256.New, h.Key)
	_, _ = mac.Write([]byte(stamp + "."))
	_, _ = mac.Write(raw)
	if !hmac.Equal(got, mac.Sum(nil)) {
		w.WriteHeader(401)
		return
	}
	var event struct {
		ID string `json:"event_id"`
	}
	if json.Unmarshal(raw, &event) != nil || event.ID == "" || len(event.ID) > 128 || event.ID != r.Header.Get("X-Mcpkg-Event-ID") {
		w.WriteHeader(400)
		return
	}
	sum := sha256.Sum256(raw)
	tx, err := h.DB.BeginTx(r.Context(), nil)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(r.Context(), `INSERT INTO archived_audit_events(event_id,body_sha256,body) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, event.ID, sum[:], string(raw)); err != nil {
		w.WriteHeader(503)
		return
	}
	var old []byte
	if err = tx.QueryRowContext(r.Context(), `SELECT body_sha256 FROM archived_audit_events WHERE event_id=$1`, event.ID).Scan(&old); err != nil {
		w.WriteHeader(503)
		return
	}
	if !hmac.Equal(old, sum[:]) {
		w.WriteHeader(409)
		return
	}
	if err = tx.Commit(); err != nil {
		w.WriteHeader(503)
		return
	}
	w.WriteHeader(204)
}

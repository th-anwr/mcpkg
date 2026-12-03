package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/mcpkg/mcpkg/internal/queue"
)

// N42: a job whose lease expires on its last attempt is dead, not taken
// again. One that hangs every worker that takes it otherwise ends up holding
// every slot.
func TestReapExpiredGivesUpAfterLastAttempt(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	q := queue.New(conn)
	var last, more int64
	_ = conn.QueryRow(`INSERT INTO tools (slug, name) VALUES ('last','last') RETURNING id`).Scan(&last)
	_ = conn.QueryRow(`INSERT INTO tools (slug, name) VALUES ('more','more') RETURNING id`).Scan(&more)
	if n, err := q.EnqueueMany(ctx, "smoke", []int64{last, more}, time.Time{}); err != nil || n != 2 {
		t.Fatalf("enqueue: n=%d err=%v", n, err)
	}
	if jobs, err := q.Claim(ctx, "smoke", 10, "w1", time.Minute); err != nil || len(jobs) != 2 {
		t.Fatalf("claim: %d %v", len(jobs), err)
	}
	if _, err := conn.Exec(`UPDATE jobs SET max_attempts = attempts WHERE tool_id = $1`, last); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`UPDATE jobs SET locked_until = now() - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	if n, err := q.ReapExpired(ctx); err != nil || n != 2 {
		t.Fatalf("reap = %d, %v", n, err)
	}
	state := func(tool int64) string {
		var s string
		if err := conn.QueryRow(`SELECT state FROM jobs WHERE tool_id=$1`, tool).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if a, b := state(last), state(more); a != "dead" || b != "queued" {
		t.Errorf("after the reap: last attempt %s, attempts left %s; want dead, queued", a, b)
	}
}

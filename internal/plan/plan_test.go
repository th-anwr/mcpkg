package plan

import (
	"testing"
	"time"
)

func TestPrice(t *testing.T) {
	for members, cents := range map[int]int{0: 500, 1: 500, 10: 500, 11: 1000, 20: 1000, 21: 1500, 95: 5000} {
		if got := MonthlyCents(members); got != cents {
			t.Errorf("MonthlyCents(%d) = %d, want %d", members, got, cents)
		}
	}
}

func TestTrialThenLapse(t *testing.T) {
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	w := NewTrial(start)
	day := func(n int) time.Time { return start.AddDate(0, 0, n) }

	if w.State(start) != Trial || w.State(day(29)) != Trial {
		t.Fatal("first 30 days should be the free trial")
	}
	if !w.CanAddMember(day(1), 9) || w.CanAddMember(day(1), 10) {
		t.Error("the trial covers 10 members")
	}
	if w.State(day(30)) != Lapsed || w.GatewayAllowed(day(30)) || w.CanAddMember(day(30), 0) {
		t.Error("after 30 days without payment the workspace is lapsed")
	}
}

func TestPaidBlocks(t *testing.T) {
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	w := NewTrial(start)
	w.PaidBlocks, w.PaidUntil = 2, start.AddDate(0, 2, 0)

	at := start.AddDate(0, 1, 5) // trial over, paid period running
	if w.State(at) != Active || !w.GatewayAllowed(at) || w.SeatLimit(at) != 20 {
		t.Errorf("state %s, seats %d; want active with 20 seats", w.State(at), w.SeatLimit(at))
	}
	if !w.CanAddMember(at, 19) || w.CanAddMember(at, 20) {
		t.Error("two blocks cover 20 members")
	}
	if after := w.PaidUntil; w.State(after) != Lapsed {
		t.Error("the plan lapses when the paid period ends")
	}
}

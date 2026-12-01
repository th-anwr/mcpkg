// Package plan holds the gateway's pricing rules (ADR-0001). Payments are not
// wired yet: this answers whether a workspace may use the gateway, how many
// members it may have, and what it would pay.
package plan

import "time"

const (
	TrialDays     = 30  // the first month is free
	SeatsPerBlock = 10  // members covered by one block
	BlockCents    = 500 // US$5 per block per month
)

// State of a workspace's plan.
type State string

const (
	Trial  State = "trial"
	Active State = "active"
	Lapsed State = "lapsed" // trial over and nothing paid: gateway calls are refused
)

// Workspace is the plan state of one workspace.
type Workspace struct {
	TrialEndsAt time.Time
	PaidBlocks  int       // blocks of SeatsPerBlock members paid for
	PaidUntil   time.Time // end of the paid period; zero when never paid
}

// NewTrial starts the free month for a workspace created at now.
func NewTrial(now time.Time) Workspace {
	return Workspace{TrialEndsAt: now.AddDate(0, 0, TrialDays)}
}

// State reports the plan state at now.
func (w Workspace) State(now time.Time) State {
	switch {
	case w.PaidBlocks > 0 && now.Before(w.PaidUntil):
		return Active
	case now.Before(w.TrialEndsAt):
		return Trial
	}
	return Lapsed
}

// GatewayAllowed reports whether gateway calls may run. A lapsed workspace's
// calls fail with a clear plan_required error; they are never routed around
// the gateway.
func (w Workspace) GatewayAllowed(now time.Time) bool { return w.State(now) != Lapsed }

// SeatLimit is how many active members the workspace may have at now.
func (w Workspace) SeatLimit(now time.Time) int {
	switch w.State(now) {
	case Active:
		return w.PaidBlocks * SeatsPerBlock
	case Trial:
		return SeatsPerBlock
	}
	return 0
}

// CanAddMember reports whether one more member fits next to members.
func (w Workspace) CanAddMember(now time.Time, members int) bool {
	return members < w.SeatLimit(now)
}

// BlocksFor is how many blocks a workspace with this many members needs.
func BlocksFor(members int) int {
	if members < 1 {
		members = 1
	}
	return (members + SeatsPerBlock - 1) / SeatsPerBlock
}

// MonthlyCents is the monthly price, in US cents, for this many members.
func MonthlyCents(members int) int { return BlocksFor(members) * BlockCents }

package web

import "testing"

// TestSkippedReadsCantRun: a server the sandbox can't start (smoke_status
// 'skipped') is labelled "Can't run" in result lists and on its page, the
// same words as the home page's count, and a queued one still reads Pending.
func TestSkippedReadsCantRun(t *testing.T) {
	for status, want := range map[string]string{"skipped": "Can't run", "pending": "Pending"} {
		if got := smokeLabel(status); got != want {
			t.Errorf("smokeLabel(%q) = %q, want %q", status, got, want)
		}
	}
}

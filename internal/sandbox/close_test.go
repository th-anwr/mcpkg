package sandbox

import (
	"io"
	"testing"
	"time"
)

// N42: Close returns even when the server neither exits nor goes when
// stopped, instead of holding the worker's slot.
func TestCloseGivesUpOnStuckServer(t *testing.T) {
	defer func(e, s time.Duration) { exitGrace, stopGrace = e, s }(exitGrace, stopGrace)
	exitGrace, stopGrace = 10*time.Millisecond, 10*time.Millisecond
	_, stdin := io.Pipe()
	stdout, _ := io.Pipe()
	stopped, never := make(chan struct{}), make(chan struct{})
	p := NewProcess(stdin, stdout, "stuck", nil, func() { close(stopped) }, func() error { <-never; return nil })
	done := make(chan struct{})
	go func() {
		p.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close blocked on a server that never exits")
	}
	select {
	case <-stopped:
	default:
		t.Error("Close gave up without stopping the server")
	}
}

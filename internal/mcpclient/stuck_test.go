package mcpclient

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

// N42: a server that never reads its stdin must not hold the handshake past
// its deadline. io.Pipe has no buffer, so the very first write blocks, like a
// full pipe to a real server.
func TestHandshakeStdioServerStopsReading(t *testing.T) {
	_, cw := io.Pipe() // nobody reads what the client writes
	sr, sw := io.Pipe()
	defer sw.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := HandshakeStdio(ctx, cw, sr)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want the deadline, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handshake still blocked on a write long after its deadline")
	}
}

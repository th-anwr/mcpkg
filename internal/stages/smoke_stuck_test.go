package stages

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mcpkg/mcpkg/internal/model"
	"github.com/mcpkg/mcpkg/internal/sandbox"
)

// stuckRunner's install ignores its context and returns only once the job's
// containers are removed, like a docker CLI stuck on a server's pipes.
type stuckRunner struct {
	fakeRunner
	once    sync.Once
	removed chan struct{}
}

func (r *stuckRunner) Cleanup(sandbox.Job) { r.once.Do(func() { close(r.removed) }) }

func (r *stuckRunner) Install(context.Context, sandbox.Job) (string, string, error) {
	<-r.removed
	return "", "", errors.New("container removed")
}

// N42: a check stuck past its deadline is cut off: its containers are
// removed, the slot comes back, and the job fails instead of recording a
// result the server did not cause.
func TestSmokeCutsOffStuckCheck(t *testing.T) {
	r := &stuckRunner{removed: make(chan struct{})}
	s := &Smoke{D: quietDeps(), Runner: r, HangGrace: 50 * time.Millisecond}
	tool := &model.Tool{ID: 42, Slug: "demo", Version: "1.0.0", Packages: []model.Package{{
		RegistryType: "pypi", Identifier: "demo-server", Version: "1.0.0", Transport: model.Transport{Type: "stdio"}}}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.one(ctx, tool).Err }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "hung") {
			t.Fatalf("want an error for the stuck check, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the check stayed stuck long after its deadline")
	}
}

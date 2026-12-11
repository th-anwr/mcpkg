// Package ownerlease keeps owner-released DEKs only in broker process memory.
// This package is not a device authentication or encrypted-release protocol.
package ownerlease

import (
	"context"
	"errors"
	"sync"
	"time"
)

var ErrLocked = errors.New("ownerlease: credential locked")

type Scope struct {
	WorkspaceID, ConnectionID, OwnerAccountID, CredentialVersion int64
	Subject                                                      string
	PolicyEpoch                                                  int64
}
type entry struct {
	scope   Scope
	dek     [32]byte
	expires time.Time
	cancel  context.CancelFunc
	ctx     context.Context
}
type Manager struct {
	mu      sync.Mutex
	entries map[string]*entry
}

func New() *Manager { return &Manager{entries: map[string]*entry{}} }

// Activate is broker-internal. Before calling, the release endpoint MUST
// verify device signature, fresh step-up, a one-use server nonce, current
// ownership/epoch, target broker identity and envelope binding. Never expose
// this method as an API accepting arbitrary scope plus plaintext DEK.
func (m *Manager) Activate(id string, s Scope, dek []byte, expires time.Time) error {
	now := time.Now()
	if id == "" || len(dek) != 32 || s.WorkspaceID <= 0 || s.ConnectionID <= 0 || s.OwnerAccountID <= 0 || s.CredentialVersion <= 0 || s.PolicyEpoch <= 0 || s.Subject == "" || !expires.After(now) || expires.Sub(now) > time.Hour {
		return errors.New("ownerlease: invalid release")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prune(now)
	if _, exists := m.entries[id]; exists {
		return errors.New("ownerlease: release already activated")
	}
	if len(m.entries) >= 10000 {
		return errors.New("ownerlease: capacity reached")
	}
	ctx, cancel := context.WithDeadline(context.Background(), expires)
	e := &entry{scope: s, expires: expires, ctx: ctx, cancel: cancel}
	copy(e.dek[:], dek)
	m.entries[id] = e
	return nil
}

// Use invokes broker code after the final authorization/dispatch gate.
// Callers must not retain dek. Every call compares the complete current scope.
func (m *Manager) Use(ctx context.Context, id string, current Scope, fn func(context.Context, []byte) error) error {
	m.mu.Lock()
	m.prune(time.Now())
	e, ok := m.entries[id]
	if !ok || e.scope != current {
		m.mu.Unlock()
		return ErrLocked
	}
	key := make([]byte, 32)
	copy(key, e.dek[:])
	leaseCtx := e.ctx
	expiry := e.expires
	m.mu.Unlock()
	defer clear(key) // Best effort; Go/runtime copies cannot be guaranteed erased.
	callCtx, cancel := context.WithDeadline(ctx, expiry)
	defer cancel()
	stop := context.AfterFunc(leaseCtx, cancel)
	defer stop()
	if leaseCtx.Err() != nil {
		return ErrLocked
	}
	return fn(callCtx, key)
}
func (m *Manager) Revoke(id string) { m.mu.Lock(); defer m.mu.Unlock(); m.remove(id) }
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.entries {
		m.remove(id)
	}
}
func (m *Manager) remove(id string) {
	if e, ok := m.entries[id]; ok {
		e.cancel()
		clear(e.dek[:])
		delete(m.entries, id)
	}
}
func (m *Manager) prune(now time.Time) {
	for id, e := range m.entries {
		if !now.Before(e.expires) {
			m.remove(id)
		}
	}
}

// Run expires and best-effort wipes idle leases even when no calls arrive.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	defer m.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			m.mu.Lock()
			m.prune(now)
			m.mu.Unlock()
		}
	}
}

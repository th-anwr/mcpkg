package ownerlease

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLeaseRejectsDifferentSubjectAndRevision(t *testing.T) {
	m := New()
	defer m.Close()
	s := Scope{WorkspaceID: 1, ConnectionID: 2, OwnerAccountID: 3, CredentialVersion: 4, Subject: "owner", PolicyEpoch: 1}
	if err := m.Activate("release", s, make([]byte, 32), time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, changed := range []Scope{
		{WorkspaceID: 9, ConnectionID: 2, OwnerAccountID: 3, CredentialVersion: 4, Subject: "owner", PolicyEpoch: 1},
		{WorkspaceID: 1, ConnectionID: 2, OwnerAccountID: 3, CredentialVersion: 5, Subject: "owner", PolicyEpoch: 1},
		{WorkspaceID: 1, ConnectionID: 2, OwnerAccountID: 3, CredentialVersion: 4, Subject: "member:4", PolicyEpoch: 1},
	} {
		err := m.Use(context.Background(), "release", changed, func(context.Context, []byte) error { t.Fatal("cross-scope key access"); return nil })
		if !errors.Is(err, ErrLocked) {
			t.Fatalf("got %v", err)
		}
	}
}

func TestRevokeCancelsActiveUse(t *testing.T) {
	m := New()
	defer m.Close()
	s := Scope{WorkspaceID: 1, ConnectionID: 2, OwnerAccountID: 3, CredentialVersion: 1, Subject: "owner", PolicyEpoch: 1}
	if err := m.Activate("release", s, make([]byte, 32), time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- m.Use(context.Background(), "release", s, func(ctx context.Context, key []byte) error { close(started); <-ctx.Done(); return ctx.Err() })
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("use did not start")
	}
	m.Revoke("release")
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("revocation did not cancel")
	}
	if err := m.Use(context.Background(), "release", s, func(context.Context, []byte) error { return nil }); !errors.Is(err, ErrLocked) {
		t.Fatal(err)
	}
}

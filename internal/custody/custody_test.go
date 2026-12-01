package custody

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"testing"
)

func newKey(t *testing.T) (*ServerKey, string) {
	t.Helper()
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	enc := base64.StdEncoding.EncodeToString(raw)
	k, err := NewServerKey(enc)
	if err != nil {
		t.Fatal(err)
	}
	return k, enc
}

func TestSealOpen(t *testing.T) {
	k, _ := newKey(t)
	b := Binding{WorkspaceID: 1, ConnectionID: 2, Version: 3, Kind: "bearer", HeaderName: "Authorization"}
	s, err := k.Seal([]byte("upstream-secret"), b)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(s.Ciphertext, []byte("upstream-secret")) {
		t.Fatal("ciphertext contains the plaintext")
	}
	if p, err := k.Open(s, b); err != nil || string(p) != "upstream-secret" {
		t.Fatalf("open: %q %v", p, err)
	}
	for name, other := range map[string]Binding{
		"another workspace":  {WorkspaceID: 9, ConnectionID: 2, Version: 3, Kind: "bearer", HeaderName: "Authorization"},
		"another connection": {WorkspaceID: 1, ConnectionID: 9, Version: 3, Kind: "bearer", HeaderName: "Authorization"},
		"an old version":     {WorkspaceID: 1, ConnectionID: 2, Version: 2, Kind: "bearer", HeaderName: "Authorization"},
		"another header":     {WorkspaceID: 1, ConnectionID: 2, Version: 3, Kind: "header", HeaderName: "X-Api-Key"},
	} {
		if _, err := k.Open(s, other); err == nil {
			t.Errorf("opened under %s", name)
		}
	}
	tampered := s
	tampered.Ciphertext = append([]byte{}, s.Ciphertext...)
	tampered.Ciphertext[0] ^= 1
	if _, err := k.Open(tampered, b); err == nil {
		t.Error("opened a tampered ciphertext")
	}
	k2, _ := newKey(t)
	if _, err := k2.Open(s, b); err == nil {
		t.Error("opened with another key")
	}
}

func TestNewServerKey(t *testing.T) {
	if _, err := NewServerKey(""); !errors.Is(err, ErrNoKey) {
		t.Errorf("empty key: %v, want ErrNoKey", err)
	}
	if _, err := NewServerKey(base64.StdEncoding.EncodeToString([]byte("too short"))); err == nil {
		t.Error("accepted a short key")
	}
	k, enc := newKey(t)
	same, err := NewServerKey(" " + enc + " ")
	if err != nil || same.KeyID() != k.KeyID() || len(k.KeyID()) < 10 {
		t.Errorf("key id not stable: %q vs %q (%v)", k.KeyID(), same.KeyID(), err)
	}
}

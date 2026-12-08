package custody

import (
	"context"
	"encoding/base64"
	"testing"
)

func softwareKeys(t *testing.T) *SoftwareKeys {
	t.Helper()
	k, err := NewSoftwareKeys(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestEnvelopeV2RoundTrip(t *testing.T) {
	keys := softwareKeys(t)
	ctx := context.Background()
	b := BindingV2{WorkspaceID: 3, ConnectionID: 9, Version: 2, Kind: "bearer", HeaderName: "Authorization",
		Subject: "owner", CustodyMode: "managed", KeyVersion: 1, Revision: 4}
	plain := []byte("canary-secret-value")
	env, err := SealV2(ctx, keys, plain, b)
	if err != nil {
		t.Fatal(err)
	}
	if env.WrapVersion != 1 || env.WrapKeyRef != "software-v1" || len(env.WrappedDEK) == 0 {
		t.Fatalf("envelope metadata wrong: %+v", env)
	}
	got, err := OpenV2(ctx, keys, env, b)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(plain) {
		t.Fatalf("round trip = %q", got)
	}
}

func TestEnvelopeV2WrongBindingFails(t *testing.T) {
	keys := softwareKeys(t)
	ctx := context.Background()
	b := BindingV2{WorkspaceID: 3, ConnectionID: 9, Version: 2, Kind: "bearer", HeaderName: "Authorization",
		Subject: "owner", CustodyMode: "managed", KeyVersion: 1, Revision: 4}
	env, err := SealV2(ctx, keys, []byte("secret"), b)
	if err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]BindingV2{
		"workspace": {WorkspaceID: 4, ConnectionID: 9, Version: 2, Kind: "bearer", HeaderName: "Authorization", Subject: "owner", CustodyMode: "managed", KeyVersion: 1, Revision: 4},
		"subject":   {WorkspaceID: 3, ConnectionID: 9, Version: 2, Kind: "bearer", HeaderName: "Authorization", Subject: "bob", CustodyMode: "managed", KeyVersion: 1, Revision: 4},
		"revision":  {WorkspaceID: 3, ConnectionID: 9, Version: 2, Kind: "bearer", HeaderName: "Authorization", Subject: "owner", CustodyMode: "managed", KeyVersion: 1, Revision: 5},
		"header":    {WorkspaceID: 3, ConnectionID: 9, Version: 2, Kind: "header", HeaderName: "X-Key", Subject: "owner", CustodyMode: "managed", KeyVersion: 1, Revision: 4},
	} {
		if _, err := OpenV2(ctx, keys, env, bad); err == nil {
			t.Errorf("open with wrong %s binding succeeded", name)
		}
	}
}

func TestEnvelopeV2NoFallback(t *testing.T) {
	keys := softwareKeys(t)
	ctx := context.Background()
	b := BindingV2{WorkspaceID: 3, ConnectionID: 9, Version: 2, Kind: "bearer", HeaderName: "Authorization",
		Subject: "owner", CustodyMode: "managed", KeyVersion: 1, Revision: 1}
	env, err := SealV2(ctx, keys, []byte("secret"), b)
	if err != nil {
		t.Fatal(err)
	}
	// A tampered wrapped DEK must fail even though a v1 ServerKey exists.
	env.WrappedDEK[0] ^= 0xFF
	if _, err := OpenV2(ctx, keys, env, b); err == nil {
		t.Error("tampered wrapped DEK opened")
	}
	// A missing key service is an error, never a fallback.
	if _, err := OpenV2(ctx, nil, env, b); err == nil {
		t.Error("open without a key service succeeded")
	}
}

func TestSoftwareKeysWrapContext(t *testing.T) {
	keys := softwareKeys(t)
	ctx := context.Background()
	dek := make([]byte, 32)
	w1, ref, err := keys.Wrap(ctx, dek, []byte("ctx-a"))
	if err != nil || ref == "" {
		t.Fatal(err)
	}
	if _, err := keys.Unwrap(ctx, w1, ref, []byte("ctx-b")); err == nil {
		t.Error("unwrap with the wrong context succeeded")
	}
	if _, err := keys.Unwrap(ctx, w1, "other-service", []byte("ctx-a")); err == nil {
		t.Error("unwrap with the wrong service ref succeeded")
	}
}

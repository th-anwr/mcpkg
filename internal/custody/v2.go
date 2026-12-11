package custody

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Envelope v2 (ADR-0010): one random 256-bit DEK per credential subject and
// key version. The credential is AES-256-GCM sealed under the DEK with an
// explicit JSON AAD; the DEK is wrapped through a KeyService and stored
// beside the envelope. Legacy v1 rows keep opening through ServerKey exactly;
// an envelope whose version is unknown or whose unwrap fails never falls back
// to the old server key.

// EnvelopeV2 is a credential as stored in the v2 format.
type EnvelopeV2 struct {
	Nonce       []byte
	Ciphertext  []byte
	WrappedDEK  []byte
	WrapKeyRef  string
	WrapVersion int
	KeyVersion  int
	Revision    int
}

// BindingV2 ties a sealed credential to exactly one subject and revision.
type BindingV2 struct {
	WorkspaceID  int64
	ConnectionID int64
	Version      int64
	Kind         string // bearer or header
	HeaderName   string
	Subject      string // e.g. "owner", or the member principal id in shared mode (M4)
	CustodyMode  string // owner_unlocked | managed
	KeyVersion   int
	Revision     int
}

func (b BindingV2) aad() []byte {
	a, _ := json.Marshal(map[string]any{
		"envelope_version": 2,
		"workspace_id":     b.WorkspaceID,
		"connection_id":    b.ConnectionID,
		"version":          b.Version,
		"kind":             b.Kind,
		"header_name":      strings.ToLower(b.HeaderName),
		"subject":          b.Subject,
		"custody_mode":     b.CustodyMode,
		"key_version":      b.KeyVersion,
		"revision":         b.Revision,
	})
	return a
}

// KeyService wraps and unwraps data encryption keys. The managed KMS adapter
// implements this against the owner-provisioned key; SoftwareKeys is the
// labelled dev-only implementation, rejected in production configuration.
type KeyService interface {
	Wrap(ctx context.Context, dek []byte, context []byte) (wrapped []byte, ref string, err error)
	Unwrap(ctx context.Context, wrapped []byte, ref string, context []byte) (dek []byte, err error)
}

// SoftwareKeys wraps DEKs with a software master key. DEV ONLY: it protects
// envelopes at rest against a database copy but not against a compromise of
// the web process. config.Validate refuses it for https production sites.
type SoftwareKeys struct {
	aead cipher.AEAD
	ref  string
}

// NewSoftwareKeys parses a base64 32-byte master key (the same format as
// CUSTODY_KEY) into the dev key service.
func NewSoftwareKeys(encoded string) (*SoftwareKeys, error) {
	key, err := decode32(encoded)
	if err != nil {
		return nil, fmt.Errorf("custody: BROKER_KEY_MASTER: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &SoftwareKeys{aead: aead, ref: "software-v1"}, nil
}

func decode32(encoded string) ([]byte, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return nil, errors.New("no key configured")
	}
	var key []byte
	var err error
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if key, err = enc.DecodeString(encoded); err == nil {
			break
		}
	}
	if err != nil || len(key) != 32 {
		return nil, errors.New("key must be 32 bytes, base64-encoded")
	}
	return key, nil
}

func (k *SoftwareKeys) Wrap(_ context.Context, dek []byte, context []byte) ([]byte, string, error) {
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, "", err
	}
	return k.aead.Seal(nonce, nonce, dek, context), k.ref, nil
}

func (k *SoftwareKeys) Unwrap(_ context.Context, wrapped []byte, ref string, context []byte) ([]byte, error) {
	if ref != "" && ref != k.ref {
		return nil, fmt.Errorf("custody: wrapped with key service %s, have %s", ref, k.ref)
	}
	if len(wrapped) < k.aead.NonceSize() {
		return nil, errors.New("custody: wrapped DEK too short")
	}
	dek, err := k.aead.Open(nil, wrapped[:k.aead.NonceSize()], wrapped[k.aead.NonceSize():], context)
	if err != nil {
		return nil, errors.New("custody: wrapped DEK does not open")
	}
	return dek, nil
}

// SealV2 encrypts plaintext under a fresh per-subject DEK and wraps the DEK.
func SealV2(ctx context.Context, keys KeyService, plaintext []byte, b BindingV2) (EnvelopeV2, error) {
	if keys == nil {
		return EnvelopeV2{}, errors.New("custody: no key service configured")
	}
	if b.WorkspaceID <= 0 || b.ConnectionID <= 0 || b.Version <= 0 || b.KeyVersion <= 0 || b.Revision <= 0 || b.Subject == "" {
		return EnvelopeV2{}, errors.New("custody: incomplete credential binding")
	}
	dek := make([]byte, 32)
	defer clear(dek) // best effort: the DEK is not needed after sealing
	if _, err := rand.Read(dek); err != nil {
		return EnvelopeV2{}, err
	}
	block, err := aes.NewCipher(dek)
	if err != nil {
		return EnvelopeV2{}, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return EnvelopeV2{}, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return EnvelopeV2{}, err
	}
	wrapped, ref, err := keys.Wrap(ctx, dek, b.aad())
	if err != nil {
		return EnvelopeV2{}, err
	}
	return EnvelopeV2{
		Nonce: nonce, Ciphertext: aead.Seal(nil, nonce, plaintext, b.aad()),
		WrappedDEK: wrapped, WrapKeyRef: ref, WrapVersion: 1, KeyVersion: b.KeyVersion, Revision: b.Revision,
	}, nil
}

// OpenV2 decrypts an envelope for exactly this binding. A missing key service
// or a failed unwrap is an error — it never falls back to another key.
func OpenV2(ctx context.Context, keys KeyService, e EnvelopeV2, b BindingV2) ([]byte, error) {
	if keys == nil {
		return nil, errors.New("custody: no key service configured for envelope v2")
	}
	if e.WrapVersion != 1 || e.Revision != b.Revision || e.KeyVersion != b.KeyVersion {
		return nil, errors.New("custody: envelope metadata does not match the binding")
	}
	dek, err := keys.Unwrap(ctx, e.WrappedDEK, e.WrapKeyRef, b.aad())
	if err != nil {
		return nil, err
	}
	defer clear(dek) // best effort: every key service returns a fresh slice
	if len(dek) != 32 {
		return nil, errors.New("custody: DEK must be 32 bytes")
	}
	block, err := aes.NewCipher(dek)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(e.Nonce) != aead.NonceSize() {
		return nil, errors.New("custody: bad nonce")
	}
	p, err := aead.Open(nil, e.Nonce, e.Ciphertext, b.aad())
	if err != nil {
		return nil, errors.New("custody: credential does not open for this binding")
	}
	return p, nil
}

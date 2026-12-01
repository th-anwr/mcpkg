// Package custody seals and opens connection credentials (ADR-0004).
//
// ServerKey is the first provider: AES-256-GCM with a key from the
// environment (CUSTODY_KEY). It protects credentials at rest in the
// database and in backups. It does not protect them from whoever runs the
// server. The enclave and KMS provider (ADR-0002 step d) must replace it
// before mcpkg makes that stronger claim.
package custody

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Sealed is a credential as stored.
type Sealed struct {
	KeyID      string
	Nonce      []byte
	Ciphertext []byte
}

// Binding ties a sealed credential to exactly one place. Changing any field,
// or replaying an old version, makes Open fail (V04).
type Binding struct {
	WorkspaceID  int64
	ConnectionID int64
	Version      int64
	Kind         string // bearer or header
	HeaderName   string
}

func (b Binding) aad() []byte {
	return []byte(fmt.Sprintf("mcpkg-credential/v1|ws=%d|conn=%d|ver=%d|kind=%s|header=%s",
		b.WorkspaceID, b.ConnectionID, b.Version, b.Kind, strings.ToLower(b.HeaderName)))
}

// ServerKey seals with a 32-byte key held by the server.
type ServerKey struct {
	id   string
	aead cipher.AEAD
}

// ErrNoKey means CUSTODY_KEY is not configured.
var ErrNoKey = errors.New("custody: no key configured")

// NewServerKey parses a base64 (standard or URL) 32-byte key. An empty
// string returns ErrNoKey.
func NewServerKey(encoded string) (*ServerKey, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return nil, ErrNoKey
	}
	var key []byte
	var err error
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if key, err = enc.DecodeString(encoded); err == nil {
			break
		}
	}
	if err != nil || len(key) != 32 {
		return nil, errors.New("custody: CUSTODY_KEY must be 32 bytes, base64-encoded")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(append([]byte("mcpkg-custody-key-id/"), key...))
	return &ServerKey{id: "server-" + hex.EncodeToString(sum[:6]), aead: aead}, nil
}

// KeyID names the key without revealing it.
func (k *ServerKey) KeyID() string { return k.id }

// Seal encrypts plaintext for one binding.
func (k *ServerKey) Seal(plaintext []byte, b Binding) (Sealed, error) {
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return Sealed{}, err
	}
	return Sealed{KeyID: k.id, Nonce: nonce, Ciphertext: k.aead.Seal(nil, nonce, plaintext, b.aad())}, nil
}

// Open decrypts a credential sealed for exactly this binding.
func (k *ServerKey) Open(s Sealed, b Binding) ([]byte, error) {
	if s.KeyID != k.id {
		return nil, fmt.Errorf("custody: sealed with key %s, have %s", s.KeyID, k.id)
	}
	if len(s.Nonce) != k.aead.NonceSize() {
		return nil, errors.New("custody: bad nonce")
	}
	p, err := k.aead.Open(nil, s.Nonce, s.Ciphertext, b.aad())
	if err != nil {
		return nil, errors.New("custody: credential does not open for this connection")
	}
	return p, nil
}

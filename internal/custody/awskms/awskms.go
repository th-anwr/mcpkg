// Package awskms is the managed key service for envelope-v2 credentials
// (ADR-0010). It wraps and unwraps each credential's data encryption key with
// one AWS KMS key that the owner provisions. It is off until KMS_KEY_ID is
// set, and mcpkg never creates the key.
package awskms

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/kms"
)

// API is the part of the KMS client that Keys uses.
type API interface {
	Encrypt(ctx context.Context, in *kms.EncryptInput, optFns ...func(*kms.Options)) (*kms.EncryptOutput, error)
	Decrypt(ctx context.Context, in *kms.DecryptInput, optFns ...func(*kms.Options)) (*kms.DecryptOutput, error)
}

// refPrefix marks a DEK that KMS wrapped. The rest of the reference is the
// key's ARN, as KMS reported it.
const refPrefix = "kms:"

// Keys wraps DEKs with one KMS key. It implements custody.KeyService.
type Keys struct {
	api   API
	keyID string
}

// New loads the AWS credentials from the default chain for keyID, the KMS
// key's ARN or alias. A key ARN names the key's region, which KMS requires;
// with an alias, AWS_REGION must name it.
func New(ctx context.Context, keyID string) (*Keys, error) {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return nil, errors.New("awskms: KMS_KEY_ID is empty")
	}
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("awskms: load the AWS configuration: %w", err)
	}
	if r := arnRegion(keyID); r != "" {
		cfg.Region = r
	}
	if cfg.Region == "" {
		return nil, errors.New("awskms: no AWS region: use the key's ARN, or set AWS_REGION")
	}
	return NewWithAPI(kms.NewFromConfig(cfg), keyID), nil
}

// arnRegion returns the region of a KMS key or alias ARN
// (arn:PARTITION:kms:REGION:ACCOUNT:...), or "" for anything else.
func arnRegion(keyID string) string {
	parts := strings.SplitN(keyID, ":", 6)
	if len(parts) == 6 && parts[0] == "arn" && parts[2] == "kms" {
		return parts[3]
	}
	return ""
}

// NewWithAPI returns Keys that call api, for tests.
func NewWithAPI(api API, keyID string) *Keys {
	return &Keys{api: api, keyID: strings.TrimSpace(keyID)}
}

// encryptionContext binds a wrapped DEK to its credential binding: KMS
// refuses to unwrap it under any other binding. CloudTrail records the
// context, so it holds a hash of the binding, not the binding itself.
func encryptionContext(binding []byte) map[string]string {
	sum := sha256.Sum256(binding)
	return map[string]string{"mcpkg-binding": hex.EncodeToString(sum[:])}
}

// Wrap encrypts dek under the KMS key, bound to binding.
func (k *Keys) Wrap(ctx context.Context, dek []byte, binding []byte) ([]byte, string, error) {
	out, err := k.api.Encrypt(ctx, &kms.EncryptInput{KeyId: aws.String(k.keyID), Plaintext: dek, EncryptionContext: encryptionContext(binding)})
	if err != nil {
		return nil, "", fmt.Errorf("awskms: wrap: %w", err)
	}
	if len(out.CiphertextBlob) == 0 {
		return nil, "", errors.New("awskms: wrap returned no ciphertext")
	}
	arn := aws.ToString(out.KeyId)
	if arn == "" {
		arn = k.keyID
	}
	return out.CiphertextBlob, refPrefix + arn, nil
}

// Unwrap decrypts a DEK that Wrap produced for the same binding. It refuses a
// reference that isn't a KMS one before calling KMS, and KMS refuses a
// ciphertext under any key but the configured one.
func (k *Keys) Unwrap(ctx context.Context, wrapped []byte, ref string, binding []byte) ([]byte, error) {
	if !strings.HasPrefix(ref, refPrefix) {
		return nil, fmt.Errorf("awskms: the DEK was wrapped by key service %q, not KMS", ref)
	}
	out, err := k.api.Decrypt(ctx, &kms.DecryptInput{KeyId: aws.String(k.keyID), CiphertextBlob: wrapped, EncryptionContext: encryptionContext(binding)})
	if err != nil {
		return nil, fmt.Errorf("awskms: unwrap: %w", err)
	}
	if len(out.Plaintext) != 32 {
		return nil, errors.New("awskms: the unwrapped DEK is not 32 bytes")
	}
	return out.Plaintext, nil
}

// Check wraps and unwraps a random DEK, so that a missing key or permission
// stops startup instead of failing the first credential save.
func (k *Keys) Check(ctx context.Context) error {
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		return err
	}
	binding := []byte("mcpkg-startup-check")
	wrapped, ref, err := k.Wrap(ctx, dek, binding)
	if err != nil {
		return err
	}
	got, err := k.Unwrap(ctx, wrapped, ref, binding)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(got, dek) != 1 {
		return errors.New("awskms: the startup check unwrapped a different DEK")
	}
	return nil
}

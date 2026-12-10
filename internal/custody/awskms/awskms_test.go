package awskms

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"

	"github.com/mcpkg/mcpkg/internal/custody"
)

var _ custody.KeyService = (*Keys)(nil)

// fakeKMS stands in for one symmetric KMS key. It checks the key on every
// call and binds each ciphertext to its encryption context, as KMS does.
type fakeKMS struct {
	keyID    string
	arn      string
	aead     cipher.AEAD
	decrypts int
	contexts []map[string]string
}

func newFakeKMS(t *testing.T, keyID string) *fakeKMS {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeKMS{keyID: keyID, arn: "arn:aws:kms:us-east-1:111122223333:key/fake", aead: aead}
}

// aad serializes an encryption context in a fixed order.
func aad(ec map[string]string) []byte {
	keys := make([]string, 0, len(ec))
	for k := range ec {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b bytes.Buffer
	for _, k := range keys {
		b.WriteString(k + "=" + ec[k] + ";")
	}
	return b.Bytes()
}

func (f *fakeKMS) Encrypt(_ context.Context, in *kms.EncryptInput, _ ...func(*kms.Options)) (*kms.EncryptOutput, error) {
	if aws.ToString(in.KeyId) != f.keyID {
		return nil, errors.New("fake kms: NotFoundException")
	}
	f.contexts = append(f.contexts, in.EncryptionContext)
	nonce := make([]byte, f.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return &kms.EncryptOutput{CiphertextBlob: f.aead.Seal(nonce, nonce, in.Plaintext, aad(in.EncryptionContext)), KeyId: aws.String(f.arn)}, nil
}

func (f *fakeKMS) Decrypt(_ context.Context, in *kms.DecryptInput, _ ...func(*kms.Options)) (*kms.DecryptOutput, error) {
	f.decrypts++
	if aws.ToString(in.KeyId) != f.keyID {
		return nil, errors.New("fake kms: IncorrectKeyException")
	}
	n := f.aead.NonceSize()
	if len(in.CiphertextBlob) < n {
		return nil, errors.New("fake kms: InvalidCiphertextException")
	}
	p, err := f.aead.Open(nil, in.CiphertextBlob[:n], in.CiphertextBlob[n:], aad(in.EncryptionContext))
	if err != nil {
		return nil, errors.New("fake kms: InvalidCiphertextException")
	}
	return &kms.DecryptOutput{Plaintext: p, KeyId: aws.String(f.arn)}, nil
}

func TestWrapBindsTheDEKToItsBinding(t *testing.T) {
	ctx := context.Background()
	f := newFakeKMS(t, "alias/mcpkg-test")
	k := NewWithAPI(f, "alias/mcpkg-test")
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		t.Fatal(err)
	}
	wrapped, ref, err := k.Wrap(ctx, dek, []byte("binding-a"))
	if err != nil {
		t.Fatal(err)
	}
	if ref != "kms:"+f.arn {
		t.Errorf("ref = %q, want kms: and the key's ARN", ref)
	}
	sum := sha256.Sum256([]byte("binding-a"))
	if len(f.contexts) != 1 || len(f.contexts[0]) != 1 || f.contexts[0]["mcpkg-binding"] != hex.EncodeToString(sum[:]) {
		t.Errorf("encryption context = %v, want only mcpkg-binding, the binding's SHA-256", f.contexts)
	}
	got, err := k.Unwrap(ctx, wrapped, ref, []byte("binding-a"))
	if err != nil || !bytes.Equal(got, dek) {
		t.Fatalf("unwrap under the same binding: %v", err)
	}
	if _, err := k.Unwrap(ctx, wrapped, ref, []byte("binding-b")); err == nil {
		t.Error("a DEK unwrapped under another binding")
	}
	before := f.decrypts
	if _, err := k.Unwrap(ctx, wrapped, "software-v1", []byte("binding-a")); err == nil || f.decrypts != before {
		t.Errorf("a non-KMS reference: error %v after %d KMS calls; want a refusal before any KMS call", err, f.decrypts-before)
	}
	if _, err := NewWithAPI(f, "alias/another-key").Unwrap(ctx, wrapped, ref, []byte("binding-a")); err == nil {
		t.Error("a DEK unwrapped with another configured key")
	}
}

func TestEnvelopeV2RoundTripThroughKMS(t *testing.T) {
	ctx := context.Background()
	k := NewWithAPI(newFakeKMS(t, "alias/mcpkg-test"), "alias/mcpkg-test")
	b := custody.BindingV2{WorkspaceID: 1, ConnectionID: 2, Version: 3, Kind: "bearer", HeaderName: "Authorization",
		Subject: "owner", CustodyMode: "managed", KeyVersion: 1, Revision: 1}
	env, err := custody.SealV2(ctx, k, []byte("kms-canary"), b)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(env.WrapKeyRef, "kms:") {
		t.Errorf("WrapKeyRef = %q, want a kms: reference", env.WrapKeyRef)
	}
	got, err := custody.OpenV2(ctx, k, env, b)
	if err != nil || string(got) != "kms-canary" {
		t.Fatalf("open: %q, %v", got, err)
	}
	b.Version = 4
	if _, err := custody.OpenV2(ctx, k, env, b); err == nil {
		t.Error("an envelope opened under another credential version")
	}
}

func TestCheckFindsABrokenKey(t *testing.T) {
	ctx := context.Background()
	f := newFakeKMS(t, "alias/mcpkg-test")
	if err := NewWithAPI(f, "alias/mcpkg-test").Check(ctx); err != nil {
		t.Fatalf("check with a working key: %v", err)
	}
	if err := NewWithAPI(f, "alias/missing").Check(ctx); err == nil {
		t.Error("check passed with a key that KMS refuses")
	}
}

func TestARNRegion(t *testing.T) {
	for _, c := range []struct{ keyID, want string }{
		{"arn:aws:kms:eu-west-1:111122223333:key/1234abcd", "eu-west-1"},
		{"arn:aws:kms:us-east-2:111122223333:alias/mcpkg", "us-east-2"},
		{"alias/mcpkg", ""},
		{"1234abcd", ""},
		{"arn:aws:s3:::bucket", ""},
	} {
		if got := arnRegion(c.keyID); got != c.want {
			t.Errorf("arnRegion(%q) = %q, want %q", c.keyID, got, c.want)
		}
	}
}

func TestNewRefusesAnEmptyKeyID(t *testing.T) {
	if _, err := New(context.Background(), "  "); err == nil {
		t.Error("New accepted an empty KMS_KEY_ID")
	}
}

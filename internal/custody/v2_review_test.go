package custody

import (
	"context"
	"testing"
)

type shortDEK struct{}

func (shortDEK) Wrap(context.Context, []byte, []byte) ([]byte, string, error) {
	return []byte{1}, "test", nil
}
func (shortDEK) Unwrap(context.Context, []byte, string, []byte) ([]byte, error) {
	return make([]byte, 16), nil
}

func TestV2RejectsMissingServiceAndShortDEK(t *testing.T) {
	b := BindingV2{WorkspaceID: 1, ConnectionID: 2, Version: 1, KeyVersion: 1, Revision: 1, Subject: "owner", CustodyMode: "managed"}
	if _, err := SealV2(context.Background(), nil, []byte("secret"), b); err == nil {
		t.Fatal("missing key service accepted")
	}
	e := EnvelopeV2{WrapVersion: 1, KeyVersion: 1, Revision: 1}
	if _, err := OpenV2(context.Background(), shortDEK{}, e, b); err == nil {
		t.Fatal("AES-128 DEK accepted for v2")
	}
}

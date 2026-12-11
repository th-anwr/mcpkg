package config

import (
	"bytes"
	"encoding/base64"
	"testing"
)

// Gate for strict call dispatch: off by default, and on only with its own
// 32-byte digest key.
func TestGatewayDispatchNeedsItsOwnDigestKey(t *testing.T) {
	for _, mode := range []string{"", "legacy"} {
		if err := (Config{GatewayDispatch: mode}).Validate(); err != nil {
			t.Errorf("GATEWAY_DISPATCH=%q: %v; want it accepted", mode, err)
		}
	}
	if (Config{GatewayDispatch: "fast"}).Validate() == nil {
		t.Error("GATEWAY_DISPATCH=fast was accepted")
	}
	if (Config{GatewayDispatch: "strict"}).Validate() == nil {
		t.Error("strict dispatch without GATEWAY_DIGEST_KEY was accepted")
	}
	short := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 16))
	if (Config{GatewayDispatch: "strict", GatewayDigestKey: short}).Validate() == nil {
		t.Error("strict dispatch with a 16-byte digest key was accepted")
	}
	c := Config{GatewayDispatch: "strict", GatewayDigestKey: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))}
	if err := c.Validate(); err != nil {
		t.Fatalf("strict dispatch with a 32-byte key: %v", err)
	}
	if k, err := c.DigestKey(); err != nil || len(k) != 32 {
		t.Errorf("DigestKey: %d bytes, %v; want 32", len(k), err)
	}
}

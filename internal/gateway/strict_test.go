package gateway

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Gates for strict call dispatch (GATEWAY_DISPATCH=strict): what the
// argument digest, the schema digest and the argument check promise.

func TestStrictArgumentDigestIsCanonicalAndKeyed(t *testing.T) {
	g := &Gateway{ArgumentKey: bytes.Repeat([]byte{7}, ArgumentKeySize)}
	a, err := g.argumentDigest([]byte(`{"b":1,"a":[1,2,{"y":true,"x":null}]}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := g.argumentDigest([]byte(" {\n \"a\" : [1, 2, {\"x\": null, \"y\": true}], \"b\": 1 }\n"))
	if err != nil {
		t.Fatal(err)
	}
	if a != b || !strings.HasPrefix(a, "hmac-sha256-v1:") {
		t.Errorf("one object in two key orders and spacings digests to %q and %q; want one hmac-sha256-v1 digest", a, b)
	}
	other := &Gateway{ArgumentKey: bytes.Repeat([]byte{8}, ArgumentKeySize)}
	if c, err := other.argumentDigest([]byte(`{"b":1,"a":[1,2,{"y":true,"x":null}]}`)); err != nil || c == a {
		t.Errorf("another key gives %q (%v); want a different digest", c, err)
	}
	none, err := g.argumentDigest(nil)
	if err != nil {
		t.Fatal(err)
	}
	if empty, _ := g.argumentDigest([]byte(`{}`)); none != empty {
		t.Errorf("no arguments digest to %q, {} to %q; want them equal", none, empty)
	}
	for _, bad := range []string{`{"a":1,"a":2}`, `[1]`, `"x"`, `{"a":1} {}`, `{`} {
		if d, err := g.argumentDigest([]byte(bad)); err == nil {
			t.Errorf("arguments %s digest to %q; want them refused", bad, d)
		}
	}
	if _, err := (&Gateway{}).argumentDigest([]byte(`{}`)); !errors.Is(err, errDigestKey) {
		t.Errorf("without GATEWAY_DIGEST_KEY: %v; want errDigestKey", err)
	}
}

func TestStrictArgumentsMustMatchTheApprovedSchema(t *testing.T) {
	schema := []byte(`{"type":"object","properties":{"text":{"type":"string"},"n":{"type":"integer","minimum":1}},
		"required":["text"],"additionalProperties":false}`)
	for _, ok := range []string{`{"text":"hi"}`, `{"text":"hi","n":3}`} {
		if err := checkArguments(schema, []byte(ok)); err != nil {
			t.Errorf("arguments %s: %v; want them accepted", ok, err)
		}
	}
	for _, bad := range []string{`{}`, `{"text":5}`, `{"text":"hi","n":0}`, `{"text":"hi","extra":1}`, `[]`} {
		if err := checkArguments(schema, []byte(bad)); err == nil {
			t.Errorf("arguments %s were accepted; want them refused", bad)
		}
	}
	if err := checkArguments([]byte(`{"$ref":"https://schemas.example/input.json"}`), []byte(`{}`)); err == nil {
		t.Error("a schema with a remote $ref was used; want remote references refused, never fetched")
	}
	if err := checkArguments(nil, []byte(`{"anything":1}`)); err != nil {
		t.Errorf("a tool without an input schema refused an object: %v", err)
	}
}

func TestStrictSchemaDigestFollowsTheTools(t *testing.T) {
	tool := func(name, desc string) *mcp.Tool {
		return &mcp.Tool{Name: name, Description: desc, InputSchema: map[string]any{"type": "object"}}
	}
	_, ab, err := schemaDefinition([]*mcp.Tool{tool("a", "one"), tool("b", "two")})
	if err != nil {
		t.Fatal(err)
	}
	_, ba, err := schemaDefinition([]*mcp.Tool{tool("b", "two"), tool("a", "one")})
	if err != nil {
		t.Fatal(err)
	}
	if ab != ba || !strings.HasPrefix(ab, "go-json-tools-v2:") {
		t.Errorf("one tool set in two orders digests to %q and %q; want one go-json-tools-v2 digest", ab, ba)
	}
	if _, changed, _ := schemaDefinition([]*mcp.Tool{tool("a", "one"), tool("b", "changed")}); changed == ab {
		t.Error("a changed description kept the digest; want any change to need a new approval")
	}
	if _, _, err := schemaDefinition([]*mcp.Tool{tool("a", "one"), tool("a", "again")}); err == nil {
		t.Error("a tool list with a repeated name was accepted")
	}
	if _, _, err := schemaDefinition([]*mcp.Tool{tool("", "nameless")}); err == nil {
		t.Error("a tool without a name was accepted")
	}
	if s, ok := credentialSubject(caller{principalID: 9}, connection{credentialMode: "shared"}); s != "owner" || !ok {
		t.Errorf("shared credential subject: %q %v; want owner", s, ok)
	}
	if s, ok := credentialSubject(caller{principalID: 9}, connection{credentialMode: "per_member"}); s != "member:9" || !ok {
		t.Errorf("member credential subject: %q %v; want member:9", s, ok)
	}
	if s, ok := credentialSubject(caller{}, connection{credentialMode: "per_member"}); ok {
		t.Errorf("a per-member listing without a member has subject %q; want none", s)
	}
}

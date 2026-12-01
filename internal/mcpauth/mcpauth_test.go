package mcpauth

import (
	"crypto/sha256"
	"encoding/base64"
	"testing"
)

func TestValidRedirect(t *testing.T) {
	for u, want := range map[string]bool{
		"https://claude.ai/api/mcp/auth_callback": true,
		"http://localhost:33418/callback":         true,
		"http://127.0.0.1:9000/cb":                true,
		"cursor://anysphere.cursor-mcp/oauth":     true,
		"http://example.com/cb":                   false,
		"javascript:alert(1)":                     false,
		"data:text/html,hi":                       false,
		"file:///etc/passwd":                      false,
		"https://evil.example/cb#frag":            false,
		"https://user:pass@evil.example/cb":       false,
		"":                                        false,
	} {
		if got := validRedirect(u); got != want {
			t.Errorf("validRedirect(%q) = %v, want %v", u, got, want)
		}
	}
}

func TestPKCE(t *testing.T) {
	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if !pkceOK(verifier, challenge) {
		t.Error("the RFC 7636 example verifier should match its challenge")
	}
	if pkceOK(verifier+"x", challenge) || pkceOK("short", challenge) || pkceOK(verifier, challenge+"x") {
		t.Error("a wrong or malformed verifier matched")
	}
}

func TestCSPSource(t *testing.T) {
	for in, want := range map[string]string{
		"https://claude.ai/api/mcp/auth_callback": "https://claude.ai",
		"http://127.0.0.1:33418/callback":         "http://127.0.0.1:33418",
		"http://[::1]:9000/cb":                    "http://[::1]:9000",
		"cursor://anysphere.cursor-mcp/oauth":     "cursor:",
		"https://bad;host/cb":                     "",
		"::not a url":                             "",
	} {
		if got := cspSource(in); got != want {
			t.Errorf("cspSource(%q) = %q, want %q", in, got, want)
		}
	}
}

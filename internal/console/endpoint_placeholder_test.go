package console

import (
	"strings"
	"testing"
)

// TestEndpointPlaceholders: catalogue URLs such as
// https://{tenant}.example.com/mcp name a value the person fills in, so an
// endpoint that still has a {placeholder} is refused with a message that
// says so.
func TestEndpointPlaceholders(t *testing.T) {
	for _, s := range []string{
		"https://{tenant}.example.com/mcp",
		"https://mcp.example.com/{workspace}/mcp",
		"https://mcp.example.com/mcp?key={key}",
	} {
		if msg := validEndpoint(s); !strings.Contains(msg, "placeholders") {
			t.Errorf("validEndpoint(%q) = %q; want the placeholder message", s, msg)
		}
	}
	if msg := validEndpoint("https://mcp.example.com/mcp"); msg != "" {
		t.Errorf("a plain endpoint was refused: %q", msg)
	}
}

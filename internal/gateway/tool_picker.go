package gateway

import (
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/console"
)

// What the console's tool picker shows when an admin opens a tool's details
// is bounded: up to maxPickerDescription bytes of description, and an input
// schema of up to maxPickerSchema bytes, left out when larger.
const (
	maxPickerDescription = 4000
	maxPickerSchema      = 32 << 10
)

// pickerDefinition adds to info what the tool picker's details show: the
// tool's description in full, when the listing cut it, and its input schema.
func pickerDefinition(info *console.ToolInfo, t *mcp.Tool) {
	if info.Description != t.Description {
		info.FullDescription = shorten(t.Description, maxPickerDescription)
	}
	if t.InputSchema == nil {
		return
	}
	raw, err := json.Marshal(t.InputSchema)
	if err != nil || string(raw) == "null" {
		return
	}
	if len(raw) > maxPickerSchema {
		info.SchemaOmitted = true
		return
	}
	info.InputSchema = raw
}

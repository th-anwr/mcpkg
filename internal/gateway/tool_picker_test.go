package gateway

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/console"
)

func TestPickerDefinitionAddsSchemaAndFullDescription(t *testing.T) {
	long := strings.Repeat("a", 500)
	tool := &mcp.Tool{Name: "search", Description: long, InputSchema: map[string]any{
		"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}}}
	info := console.ToolInfo{Name: tool.Name, Description: shorten(tool.Description, 300)}
	pickerDefinition(&info, tool)
	if info.FullDescription != long {
		t.Errorf("full description: %d bytes, want %d", len(info.FullDescription), len(long))
	}
	if !strings.Contains(string(info.InputSchema), `"query"`) || info.SchemaOmitted {
		t.Errorf("schema: %s (omitted %v)", info.InputSchema, info.SchemaOmitted)
	}
}

func TestPickerDefinitionLeavesOutWhatIsTooLargeOrMissing(t *testing.T) {
	big := &mcp.Tool{Name: "big", Description: "short", InputSchema: map[string]any{
		"type": "object", "description": strings.Repeat("b", maxPickerSchema)}}
	info := console.ToolInfo{Name: big.Name, Description: big.Description}
	pickerDefinition(&info, big)
	if info.FullDescription != "" || info.InputSchema != nil || !info.SchemaOmitted {
		t.Errorf("big schema: %+v", info)
	}

	bare := &mcp.Tool{Name: "bare"}
	info = console.ToolInfo{Name: bare.Name}
	pickerDefinition(&info, bare)
	if info.FullDescription != "" || info.InputSchema != nil || info.SchemaOmitted {
		t.Errorf("no schema: %+v", info)
	}
}

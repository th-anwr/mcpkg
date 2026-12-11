package catalogue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/store"
)

// rankedSearchArgs is catalogue_search's input when RankedSearch is on.
type rankedSearchArgs struct {
	Query       string `json:"query"`
	Category    string `json:"category"`
	MinGrade    string `json:"min_grade"`
	OnlyWorking bool   `json:"only_working"`
	Limit       int    `json:"limit"`
}

// rankedSearchSchema describes rankedSearchArgs.
func rankedSearchSchema() map[string]any {
	return map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"query"},
		"properties": map[string]any{
			"query":        map[string]any{"type": "string", "maxLength": 200, "description": "Text to search for, e.g. \"github\"."},
			"category":     map[string]any{"type": "string", "maxLength": 80},
			"min_grade":    map[string]any{"type": "string", "enum": []string{"A", "B", "C", "D"}},
			"only_working": map[string]any{"type": "boolean"},
			"limit":        map[string]any{"type": "integer", "minimum": 1, "maximum": 20},
		},
	}
}

// normalizeCatalogueSearch bounds the ranked search input and maps it to the
// website's search parameters. The query stays literal: store.Search escapes
// LIKE wildcards itself.
func normalizeCatalogueSearch(in rankedSearchArgs) (store.SearchParams, error) {
	p := store.SearchParams{
		Query:    strings.TrimSpace(in.Query),
		Category: strings.TrimSpace(in.Category),
		MinGrade: strings.ToUpper(strings.TrimSpace(in.MinGrade)),
		Sort:     "relevance",
		Limit:    in.Limit,
	}
	if p.Query == "" || len(p.Query) > 200 || !utf8.ValidString(p.Query) {
		return p, errors.New("query must be valid UTF-8 and contain 1 to 200 bytes")
	}
	if len(p.Category) > 80 || !utf8.ValidString(p.Category) {
		return p, errors.New("category must be valid UTF-8 and at most 80 bytes")
	}
	switch p.MinGrade {
	case "", "A", "B", "C", "D":
	default:
		return p, errors.New("min_grade must be A, B, C or D")
	}
	if p.Limit == 0 {
		p.Limit = 20
	}
	if p.Limit < 1 || p.Limit > 20 {
		return p, errors.New("limit must be 1 to 20")
	}
	if in.OnlyWorking {
		p.SmokeStatus = "works"
	}
	return p, nil
}

// rankedSearch answers catalogue_search with the website's listing filters
// and ranking (store.Search) instead of the literal substring match. There
// is no HTTP request back into the web process and no second index.
func (s *Server) rankedSearch(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var in rankedSearchArgs
	if err := decodeArgs(req, &in); err != nil {
		return nil, err
	}
	params, err := normalizeCatalogueSearch(in)
	if err != nil {
		return textResult(err.Error()), nil
	}
	matches, _, err := store.New(s.DB).Search(ctx, params)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]string, 0, len(matches))
	for _, item := range matches {
		// N8: the key says who wrote the description.
		out = append(out, map[string]string{
			"slug": item.Slug, "name": item.Name, "title": item.Title,
			"publisher_description": truncate(item.Description, 300),
			"grade":                 item.Grade, "smoke_status": item.SmokeStatus,
		})
	}
	if len(out) == 0 {
		return textResult(fmt.Sprintf("no catalogue entries matched %q", params.Query)), nil
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, err
	}
	return textResult(string(b)), nil
}

package catalogue

import (
	"strings"
	"testing"
)

// The ranked catalogue_search (CATALOGUE_SEARCH=ranked) bounds every input
// before it reaches the website's search.
func TestRankedSearchRejectsUnboundedInput(t *testing.T) {
	cases := []rankedSearchArgs{
		{Query: "  "},
		{Query: strings.Repeat("x", 201)},
		{Query: "x", Limit: -1},
		{Query: "x", Limit: 21},
		{Query: "x", MinGrade: "F"},
		{Query: "x", Category: strings.Repeat("x", 81)},
		{Query: string([]byte{0xff})},
	}
	for _, in := range cases {
		if _, err := normalizeCatalogueSearch(in); err == nil {
			t.Errorf("ranked search accepted invalid input %#v", in)
		}
	}
}

func TestRankedSearchKeepsTheQueryLiteralAndMapsFilters(t *testing.T) {
	p, err := normalizeCatalogueSearch(rankedSearchArgs{Query: "  100%_tool  ", MinGrade: "b", OnlyWorking: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Query != "100%_tool" || p.MinGrade != "B" || p.SmokeStatus != "works" || p.Limit != 20 || p.Sort != "relevance" || p.Offset != 0 {
		t.Fatalf("ranked search parameters = %#v", p)
	}
}

// With the flag off (the default), catalogue_search keeps its one-field
// schema; with it on, the schema lists the ranked filters and nothing else.
func TestCatalogueSearchSchemaFollowsTheFlag(t *testing.T) {
	plain := objectSchema(map[string]any{"query": map[string]any{"type": "string"}})
	if props, _ := plain["properties"].(map[string]any); len(props) != 1 {
		t.Fatalf("default catalogue_search schema properties = %v, want only query", props)
	}
	ranked := rankedSearchSchema()
	props, _ := ranked["properties"].(map[string]any)
	for _, k := range []string{"query", "category", "min_grade", "only_working", "limit"} {
		if _, ok := props[k]; !ok {
			t.Errorf("ranked catalogue_search schema lacks %s", k)
		}
	}
	if len(props) != 5 || ranked["additionalProperties"] != false {
		t.Errorf("ranked catalogue_search schema = %v, want exactly the five filters and no others", ranked)
	}
}

package console

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestPickedToolsTrimsAndDeduplicates(t *testing.T) {
	got, problem := pickedTools([]string{"search", " search ", "list_issues", "search"})
	if problem != "" || !reflect.DeepEqual(got, []string{"search", "list_issues"}) {
		t.Fatalf("pickedTools = %q, %q", got, problem)
	}
}

func TestPickedToolsRefusesBadLists(t *testing.T) {
	many := make([]string, maxPickedTools+1)
	for i := range many {
		many[i] = fmt.Sprintf("t%d", i)
	}
	for what, names := range map[string][]string{
		"no names":      nil,
		"an empty name": {"search", "  "},
		"a long name":   {strings.Repeat("x", 129)},
		"too many":      many,
	} {
		if got, problem := pickedTools(names); problem == "" || got != nil {
			t.Errorf("%s: pickedTools = %q, %q; want a problem", what, got, problem)
		}
	}
}

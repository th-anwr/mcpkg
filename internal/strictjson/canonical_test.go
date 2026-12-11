package strictjson

import (
	"bytes"
	"strings"
	"testing"
)

func TestCanonicalRejectsAmbiguousJSON(t *testing.T) {
	for _, raw := range []string{`{"x":1,"x":2}`, `{"x":{"a":1,"a":2}}`, `{} {}`, `[]`, `{"x":NaN}`, `{"x":` + strings.Repeat("[", 66) + `0` + strings.Repeat("]", 66) + `}`} {
		if _, err := Canonical([]byte(raw), 4096); err == nil {
			t.Fatalf("accepted ambiguous or unbounded JSON: %q", raw)
		}
	}
}
func TestCanonicalOrderAndNumbers(t *testing.T) {
	a, e := Canonical([]byte(`{"z":9007199254740993,"a":true}`), 4096)
	if e != nil {
		t.Fatal(e)
	}
	b, e := Canonical([]byte(`{ "a": true, "z": 9007199254740993 }`), 4096)
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(a, b) || !bytes.Contains(a, []byte("9007199254740993")) {
		t.Fatalf("number lost or map unstable: %s / %s", a, b)
	}
}

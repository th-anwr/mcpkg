package console

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestDashboardHeaderHint: a server added from the catalogue opens its
// credential step with the header its entry lists. The dashboard must never
// pick a header this API refuses, so its list of reserved names and its
// header-name pattern have to match the ones putCredential checks.
func TestDashboardHeaderHint(t *testing.T) {
	b, err := os.ReadFile("../web/static/console.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	m := regexp.MustCompile(`const RESERVED_HEADERS = /\^\(([a-z0-9|-]+)\)\$/i;`).FindStringSubmatch(js)
	if m == nil {
		t.Fatal("console.js has no RESERVED_HEADERS pattern")
	}
	skips := map[string]bool{}
	for _, n := range strings.Split(m[1], "|") {
		skips[n] = true
	}
	for n := range reservedHeaders {
		if !skips[n] {
			t.Errorf("console.js could pick %s as a credential header, which the API refuses", n)
		}
	}
	if !strings.Contains(js, "const HEADER_NAME = /"+headerName.String()+"/;") {
		t.Errorf("console.js and the API disagree on what a header name looks like (API: %s)", headerName)
	}
	for _, want := range []string{"function catalogueCredential(remote)", "hint = catalogueCredential(remote)", "credentialDialog(conn, true, hint)", "function credentialDialog(c, fresh, hint)"} {
		if !strings.Contains(js, want) {
			t.Errorf("console.js lacks %q", want)
		}
	}
	// The secret is the person's to paste. The catalogue may list an example
	// or a default value; none of it is ever filled in.
	line := regexp.MustCompile(`const secret = input\('value', \{[^\n]*`).FindString(js)
	if line == "" || strings.Contains(line, "value:") {
		t.Errorf("the credential step's secret input must start empty: %q", line)
	}
	if strings.Contains(js, "secret.value =") {
		t.Error("console.js fills in the credential step's secret")
	}
}

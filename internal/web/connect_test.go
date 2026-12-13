package web

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/config"
	"github.com/mcpkg/mcpkg/internal/model"
)

// connectSignedIn is an authn.Store where every session belongs to one account.
type connectSignedIn struct{ noSessions }

func (connectSignedIn) SessionAccount(context.Context, []byte, time.Time) (authn.Account, error) {
	return authn.Account{ID: 7, IDP: "github", Name: "Dana", Email: "dana@example.test"}, nil
}

// TestConnectMenu: a server's page has a Connect menu. "Run locally" leads
// to its install configs; "Add to your gateway" is offered only for a server
// with a Streamable HTTP remote, and leads through sign-in to the dashboard,
// which opens the Add server dialog filled in (/console?add=<slug>). Result
// rows link to the menu.
func TestConnectMenu(t *testing.T) {
	cfg := config.Config{SiteName: "mcpkg", SiteURL: "https://mcpkg.test"}
	s, err := New(cfg, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	remote := &model.Tool{Slug: "com.acme.tickets", Name: "com.acme/tickets", Title: "Acme Tickets", Visibility: "listed",
		Remotes: []model.Remote{{Type: "sse", URL: "https://acme.example.com/sse"}, {Type: "streamable-http", URL: "https://{tenant}.acme.example.com/mcp"}}}
	local := &model.Tool{Slug: "acme-files", Name: "acme-files", Visibility: "listed",
		Remotes: []model.Remote{{Type: "sse", URL: "https://files.example.com/sse"}}}
	page := func(tool *model.Tool) string {
		d := s.base("t", "")
		d.Tool, d.Tab = tool, "readme"
		var buf bytes.Buffer
		if err := s.pages["tool"].ExecuteTemplate(&buf, "layout.html", d); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	const add = `href="/signin?next=%2Fconsole%3Fadd%3Dcom.acme.tickets"`
	if body := page(remote); strings.Contains(body, add) || !strings.Contains(body, `class="connect-menu"`) {
		t.Error("with sign-in off, the menu should offer only Run locally (there is no dashboard)")
	}

	s.Auth = authn.New([]*authn.Provider{authn.GitHub("id", "secret")}, connectSignedIn{}, cfg.SiteURL, "key", nil)
	s.Console = http.NotFoundHandler()
	body := page(remote)
	for _, want := range []string{`class="connect-menu"`, `href="?tab=install"`, "Run locally", "Add to your gateway", add} {
		if !strings.Contains(body, want) {
			t.Errorf("server with a Streamable HTTP remote: the page lacks %q", want)
		}
	}
	if body := page(local); strings.Contains(body, "/signin?next=%2Fconsole%3Fadd") || !strings.Contains(body, "Run locally") {
		t.Error("an SSE-only server must not offer Add to your gateway")
	}

	// Sign-in carries next through the provider and passes straight on for
	// someone already signed in.
	get := func(path string, signedIn bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if signedIn {
			r.AddCookie(&http.Cookie{Name: authn.SessionCookie, Value: "session"})
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		return rec
	}
	link := "/signin?next=%2Fconsole%3Fadd%3Dcom.acme.tickets"
	if rec := get(link, true); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/console?add=com.acme.tickets" {
		t.Errorf("signed in: %s = %d %q, want 302 to /console?add=com.acme.tickets", link, rec.Code, rec.Header().Get("Location"))
	}
	s.Auth = authn.New([]*authn.Provider{authn.GitHub("id", "secret")}, noSessions{}, cfg.SiteURL, "key", nil)
	if rec := get(link, false); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `href="/auth/github/start?next=%2fconsole%3fadd%3dcom.acme.tickets"`) {
		t.Errorf("signed out: %s = %d; the sign-in button must carry next on", link, rec.Code)
	}

	d := s.base("t", "")
	d.Top = []*model.Tool{remote}
	var rows bytes.Buffer
	if err := s.pages["home"].ExecuteTemplate(&rows, "layout.html", d); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rows.String(), `href="/tool/com.acme.tickets#connect-menu"`) {
		t.Error("result rows should link to the server's Connect menu")
	}

	for file, wants := range map[string][]string{
		"console.js": {"function addFromCatalogue", "'/api/tools/'", "has('add')", "connectionDialog(p)"},
		"app.js":     {`querySelector("details.connect-menu")`, `"#connect-menu"`},
	} {
		js := get("/static/"+file, false).Body.String()
		for _, want := range wants {
			if !strings.Contains(js, want) {
				t.Errorf("%s lacks %q", file, want)
			}
		}
		if strings.Contains(js, "innerHTML") {
			t.Errorf("%s must never use innerHTML", file)
		}
	}
}

func TestGatewayHelpers(t *testing.T) {
	if got := gatewayAddURL("a.b-c"); got != "/signin?next=%2Fconsole%3Fadd%3Da.b-c" {
		t.Errorf("gatewayAddURL = %q", got)
	}
	cases := []struct {
		remotes []model.Remote
		want    bool
	}{
		{nil, false},
		{[]model.Remote{{Type: "sse", URL: "https://x.example.com/sse"}}, false},
		{[]model.Remote{{Type: "streamable-http"}}, false},
		{[]model.Remote{{Type: "sse", URL: "https://x.example.com/sse"}, {Type: "streamable-http", URL: "https://x.example.com/mcp"}}, true},
	}
	for _, c := range cases {
		if got := gatewayReady(c.remotes); got != c.want {
			t.Errorf("gatewayReady(%+v) = %v, want %v", c.remotes, got, c.want)
		}
	}
}

package web

import (
	"bytes"
	"html/template"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/mcpkg/mcpkg/internal/identity"
	"github.com/mcpkg/mcpkg/internal/model"
)

// imgHosts are the only hosts README images may load from (no tracking pixels
// from arbitrary servers). The CSP img-src is built from this list, and the
// README renderer turns any other image into a labelled text chip instead of
// a broken image (SITE-02).
var imgHosts = []string{
	"raw.githubusercontent.com", "*.githubusercontent.com", "github.com",
	"img.shields.io", "badge.fury.io", "badgen.net", "codecov.io", "user-images.githubusercontent.com",
	// Reviewed 2026-12-01: badge and CDN hosts common in MCP server READMEs.
	"static.pepy.tech", "colab.research.google.com", "deepwiki.com",
	"cdn.jsdelivr.net", "gcore.jsdelivr.net", "fastly.jsdelivr.net",
	"api.star-history.com", "trendshift.io", "glama.ai", "smithery.ai", "lobehub.com", "cursor.com",
	"contrib.rocks", "coveralls.io", "sonarcloud.io", "api.securityscorecards.dev", "www.bestpractices.dev",
}

// cspImgSrc is imgHosts in CSP source syntax.
var cspImgSrc = "https://" + strings.Join(imgHosts, " https://")

func imgHostAllowed(host string) bool {
	host = strings.ToLower(host)
	for _, h := range imgHosts {
		if strings.HasPrefix(h, "*.") {
			if strings.HasSuffix(host, h[1:]) {
				return true
			}
		} else if host == h {
			return true
		}
	}
	return false
}

// imageBlockReason says why a browser would not show an image with this
// destination, or returns "" when it can load.
func imageBlockReason(dest []byte) string {
	u, err := url.Parse(string(dest))
	switch {
	case len(dest) == 0 || err != nil:
		return "Image unavailable"
	case u.Scheme == "http":
		return "Image not shown: not served over HTTPS"
	case u.Scheme != "https" || u.Host == "":
		return "Image unavailable"
	case !imgHostAllowed(u.Hostname()):
		return "Image not shown: " + u.Hostname() + " is not an approved image host"
	}
	return ""
}

// readmeTransformer rewrites relative links/images to the source repo and
// hardens external links. Raw HTML is never rendered (goldmark default).
type readmeTransformer struct {
	linkBase  string // https://github.com/o/r/blob/HEAD/sub/
	imageBase string // https://raw.githubusercontent.com/o/r/HEAD/sub/
}

func (rt *readmeTransformer) Transform(doc *ast.Document, reader text.Reader, pc parser.Context) {
	type block struct {
		img *ast.Image
		why string
	}
	var blocked []block
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := n.(type) {
		case *ast.Link:
			v.Destination = rt.resolve(v.Destination, rt.linkBase)
			if isExternal(v.Destination) {
				v.SetAttributeString("rel", []byte("nofollow ugc noopener"))
			}
		case *ast.Image:
			v.Destination = rt.resolve(v.Destination, rt.imageBase)
			if why := imageBlockReason(v.Destination); why != "" {
				blocked = append(blocked, block{v, why})
				return ast.WalkSkipChildren, nil
			}
			v.SetAttributeString("loading", []byte("lazy"))
			v.SetAttributeString("referrerpolicy", []byte("no-referrer"))
		case *ast.AutoLink:
			// rendered as-is; goldmark filters dangerous schemes
		}
		return ast.WalkContinue, nil
	})
	// Replace blocked images after the walk: their alt text becomes a chip,
	// so a badge inside a link still works as a link.
	for _, b := range blocked {
		chip := ast.NewEmphasis(1)
		chip.SetAttributeString("class", []byte("img-off"))
		chip.SetAttributeString("title", []byte(b.why))
		for c := b.img.FirstChild(); c != nil; {
			next := c.NextSibling()
			chip.AppendChild(chip, c)
			c = next
		}
		if !chip.HasChildren() {
			chip.AppendChild(chip, ast.NewString([]byte("image")))
		}
		b.img.Parent().ReplaceChild(b.img.Parent(), b.img, chip)
	}
}

func isExternal(dest []byte) bool {
	s := string(dest)
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

func (rt *readmeTransformer) resolve(dest []byte, base string) []byte {
	s := strings.TrimSpace(string(dest))
	if s == "" || base == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, "mailto:") {
		return dest
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil
	}
	if u.IsAbs() {
		if u.Scheme != "http" && u.Scheme != "https" {
			return nil
		}
		return dest
	}
	b, err := url.Parse(base)
	if err != nil {
		return dest
	}
	return []byte(b.ResolveReference(u).String())
}

var yamlKey = regexp.MustCompile(`^[A-Za-z_][\w.-]*[ \t]*:`)

// splitFrontMatter separates a leading YAML front matter block: a "---" line,
// key: value lines, then "---" or "...". Rendered as Markdown it becomes a
// rule plus a giant Setext heading (SITE-03).
func splitFrontMatter(src string) (meta, body string) {
	s := strings.TrimPrefix(src, string(rune(0xFEFF))) // byte order mark
	first, rest, ok := strings.Cut(s, "\n")
	if !ok || strings.TrimRight(first, " \t\r") != "---" {
		return "", src
	}
	lines := strings.SplitAfter(rest, "\n")
	for i, l := range lines {
		if i > 60 {
			break
		}
		if t := strings.TrimRight(l, " \t\r\n"); t == "---" || t == "..." {
			meta = strings.Join(lines[:i], "")
			for _, m := range strings.Split(meta, "\n") {
				if t := strings.TrimSpace(m); t == "" || strings.HasPrefix(t, "#") {
					continue
				}
				if !yamlKey.MatchString(m) {
					return "", src
				}
				return meta, strings.Join(lines[i+1:], "")
			}
			return "", src
		}
	}
	return "", src
}

// wrapTables puts each table in its own labelled scroll region, so a wide
// table scrolls instead of crushing its columns (SITE-01). Only goldmark
// emits "<table>" here: raw HTML in a README is never rendered.
func wrapTables(h string) string {
	if !strings.Contains(h, "<table>") {
		return h
	}
	var b strings.Builder
	for n := 1; ; n++ {
		i := strings.Index(h, "<table>")
		if i < 0 {
			break
		}
		b.WriteString(h[:i])
		b.WriteString(`<div class="table-wrap" role="region" aria-label="Table ` + strconv.Itoa(n) + `" tabindex="0"><table>`)
		h = h[i+len("<table>"):]
	}
	b.WriteString(h)
	return strings.ReplaceAll(b.String(), "</table>", "</table></div>")
}

// RenderReadme converts README markdown to safe HTML.
func RenderReadme(t *model.Tool) template.HTML {
	if strings.TrimSpace(t.Readme) == "" {
		return ""
	}
	rt := &readmeTransformer{}
	if repo, ok := identity.ParseRepo(t.RepoURL); ok && repo.IsGitHub() {
		sub := identity.CleanSubfolder(t.RepoSubfolder)
		if sub != "" && !strings.Contains(t.ReadmeURL, "/"+sub+"/") {
			sub = "" // README came from the repo root
		}
		if sub != "" {
			sub += "/"
		}
		rt.linkBase = "https://github.com/" + repo.Owner + "/" + repo.Name + "/blob/HEAD/" + sub
		rt.imageBase = "https://raw.githubusercontent.com/" + repo.Owner + "/" + repo.Name + "/HEAD/" + sub
	}
	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithParserOptions(parser.WithAutoHeadingID(), parser.WithASTTransformers(util.Prioritized(rt, 100))),
	)
	var buf bytes.Buffer
	src := t.Readme
	if strings.HasSuffix(strings.ToLower(t.ReadmeURL), ".rst") || strings.HasSuffix(strings.ToLower(t.ReadmeURL), ".txt") {
		return template.HTML("<pre class=\"plain-readme\">" + template.HTMLEscapeString(src) + "</pre>")
	}
	meta, body := splitFrontMatter(src)
	if err := md.Convert([]byte(body), &buf); err != nil {
		return template.HTML("<pre class=\"plain-readme\">" + template.HTMLEscapeString(src) + "</pre>")
	}
	out := wrapTables(buf.String()) // safe: goldmark omits raw HTML unless WithUnsafe()
	if meta != "" {
		out = `<details class="front-matter"><summary>README metadata</summary><pre>` +
			template.HTMLEscapeString(strings.TrimRight(meta, "\r\n")) + "</pre></details>\n" + out
	}
	return template.HTML(out)
}

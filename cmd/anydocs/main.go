// Command anydocs renders the website/ markdown tree into a static HTML
// site. No config: folder order comes from the NN- filename prefix, page
// order from `order:` front-matter (then filename), titles from `title:`.
//
//	anydocs [-src website] [-out website/dist]
package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	gohtml "html"
	"html/template"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	xhtml "golang.org/x/net/html"
	"gopkg.in/yaml.v3"
)

type front struct {
	Title       string   `yaml:"title"`
	Description string   `yaml:"description"`
	Order       int      `yaml:"order"`
	Aliases     []string `yaml:"aliases"`
	Group       string   `yaml:"group"`
}

type tocItem struct {
	Level   int
	Heading string
	ID      string
}

type redirect struct {
	From   string
	Target string
}

type page struct {
	front
	Section *section
	Src     string // relative source path
	URL     string // absolute site path, e.g. /database/objects.html
	Body    template.HTML
	Parts   []part    // search index entries, one per h2/h3 section
	TOC     []tocItem // h2/h3 headings for on-page navigation
	Prev    *page
	Next    *page
	IsIndex bool
}

// part is one searchable slice of a page: the text before the first h2/h3
// (ID empty), then each h2/h3 with the text up to the next one.
type part struct {
	Heading string `json:",omitempty"`
	ID      string `json:",omitempty"`
	Text    string
}

type section struct {
	Dir         string // e.g. 03-database
	Slug        string // e.g. database
	Num         string // e.g. 03 — the directory prefix, shown in the sidebar
	Title       string
	Group       string // optional sidebar group from section index.md
	GroupHeader string // set only on the first section in a contiguous group
	Order       int
	Pages       []*page
	Index       *page
}

var (
	prefixRe    = regexp.MustCompile(`^(\d+)-(.*)$`)
	tagRe       = regexp.MustCompile(`<[^>]*>`)
	inlineRe    = regexp.MustCompile(`</?(?:a|b|code|em|i|kbd|span|strong|sub|sup)\b[^>]*>`)
	headRe      = regexp.MustCompile(`<h([23]) id="([^"]*)">(.*?)</h[23]>`)
	tableOpenRe = regexp.MustCompile(`<table(?:\s[^>]*)?>`)
	wsRe        = regexp.MustCompile(`\s+`)
)

func main() {
	src := flag.String("src", "website", "source dir")
	out := flag.String("out", "website/dist", "output dir")
	flag.Parse()
	if err := run(*src, *out); err != nil {
		fmt.Fprintln(os.Stderr, "anydocs:", err)
		os.Exit(1)
	}
}

func run(src, out string) error {
	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM, extension.Footnote),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
		goldmark.WithRendererOptions(html.WithUnsafe()),
	)
	tpl := template.Must(template.New("page").Funcs(template.FuncMap{"hasPrefix": strings.HasPrefix}).Parse(pageTpl))
	redirTpl := template.Must(template.New("redirect").Parse(redirectTpl))

	var sections []*section
	byDir := map[string]*section{}
	var home *page

	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			if rel == "dist" || rel == "assets" || strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "_") {
				return filepath.SkipDir
			}
			if strings.Contains(rel, string(filepath.Separator)) {
				return nil // one level only
			}
			s := &section{Dir: rel, Slug: rel, Title: humanize(rel), Order: 1 << 20}
			if m := prefixRe.FindStringSubmatch(rel); m != nil {
				s.Order, _ = strconv.Atoi(m[1])
				s.Num = strconv.Itoa(s.Order)
				s.Slug = m[2]
				s.Title = humanize(m[2])
			}
			sections = append(sections, s)
			byDir[rel] = s
			return nil
		}
		if filepath.Ext(p) != ".md" || strings.HasPrefix(d.Name(), "_") || strings.EqualFold(d.Name(), "README.md") {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fm, body, err := splitFront(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		var buf bytes.Buffer
		if err := md.Convert(body, &buf); err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		rendered := wrapTables(buf.String())
		pg := &page{
			front: fm,
			Src:   rel,
			Body:  template.HTML(rendered),
			Parts: split(rendered),
			TOC:   extractTOC(rendered),
		}
		if pg.Title == "" {
			pg.Title = firstHeading(body, humanize(strings.TrimSuffix(d.Name(), ".md")))
		}
		dir := filepath.Dir(rel)
		name := strings.TrimSuffix(d.Name(), ".md")
		if dir == "." {
			if name == "index" {
				pg.URL = "/index.html"
				home = pg
			} else {
				pg.URL = "/" + name + ".html"
				// top-level loose pages hang off a synthetic section
				s := byDir["."]
				if s == nil {
					s = &section{Dir: ".", Slug: "", Title: "More", Order: 1 << 21}
					byDir["."] = s
					sections = append(sections, s)
				}
				pg.Section = s
				s.Pages = append(s.Pages, pg)
			}
			return nil
		}
		s := byDir[dir]
		pg.Section = s
		if name == "index" {
			pg.IsIndex = true
			pg.URL = "/" + s.Slug + "/index.html"
			s.Index = pg
			if fm.Title != "" {
				s.Title = fm.Title
			}
			if fm.Group != "" {
				s.Group = fm.Group
			}
		} else {
			pg.URL = "/" + s.Slug + "/" + name + ".html"
		}
		s.Pages = append(s.Pages, pg)
		return nil
	})
	if err != nil {
		return err
	}
	if home == nil {
		return fmt.Errorf("missing %s/index.md", src)
	}

	slices.SortStableFunc(sections, func(a, b *section) int { return cmp.Compare(a.Order, b.Order) })
	lastGroup := ""
	for _, s := range sections {
		if s.Group != "" && s.Group != lastGroup {
			s.GroupHeader = s.Group
		}
		lastGroup = s.Group
	}
	home.Body = template.HTML(numberSectionCards(string(home.Body), sections))
	var all []*page
	all = append(all, home)
	for _, s := range sections {
		slices.SortStableFunc(s.Pages, func(a, b *page) int {
			if a.IsIndex != b.IsIndex {
				if a.IsIndex {
					return -1
				}
				return 1
			}
			return cmp.Or(cmp.Compare(a.Order, b.Order), cmp.Compare(a.Src, b.Src))
		})
		all = append(all, s.Pages...)
	}
	for i, p := range all {
		if i > 0 {
			p.Prev = all[i-1]
		}
		if i+1 < len(all) {
			p.Next = all[i+1]
		}
	}

	redirects, err := collectRedirects(all)
	if err != nil {
		return err
	}

	if err := os.RemoveAll(out); err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	// assets
	if err := copyDir(filepath.Join(src, "assets"), filepath.Join(out, "assets")); err != nil {
		return err
	}
	if err := writeExamples(src, out, all, md); err != nil {
		return err
	}
	// search index + llms.txt
	type idx struct {
		Title, URL, Section string
		Parts               []part
	}
	var index []idx
	var llms strings.Builder
	llms.WriteString("# Any docs\n\n> Documentation for Any — a local-first, end-to-end encrypted database with Mongo-style queries, live subscriptions, built-in chat and editor CRDTs, and the anyrt companion runtime.\n\n")
	for _, p := range all {
		sec := ""
		if p.Section != nil {
			sec = p.Section.Title
		}
		index = append(index, idx{p.Title, p.URL, sec, searchParts(p.Parts)})
	}
	writeLLMsEntry := func(p *page) {
		fmt.Fprintf(&llms, "- [%s](%s)", p.Title, p.URL)
		if p.Description != "" {
			fmt.Fprintf(&llms, ": %s", p.Description)
		}
		llms.WriteString("\n")
	}
	writeLLMsEntry(home)
	for _, s := range sections {
		fmt.Fprintf(&llms, "\n## %s\n\n", s.Title)
		for _, p := range s.Pages {
			writeLLMsEntry(p)
		}
	}
	var ij bytes.Buffer
	enc := json.NewEncoder(&ij)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(index); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "search.json"), ij.Bytes(), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "llms.txt"), []byte(llms.String()), 0o644); err != nil {
		return err
	}
	// pages
	for _, p := range all {
		var buf bytes.Buffer
		err := tpl.Execute(&buf, map[string]any{
			"Page":     p,
			"Sections": sections,
			"Root":     rootPrefix(p.URL),
		})
		if err != nil {
			return fmt.Errorf("%s: %w", p.Src, err)
		}
		dst := filepath.Join(out, filepath.FromSlash(strings.TrimPrefix(p.URL, "/")))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, buf.Bytes(), 0o644); err != nil {
			return err
		}
	}
	// redirects
	for _, r := range redirects {
		href := rootPrefix(r.From) + r.Target
		var buf bytes.Buffer
		if err := redirTpl.Execute(&buf, map[string]string{"Href": href, "Target": r.Target}); err != nil {
			return fmt.Errorf("redirect %s: %w", r.From, err)
		}
		dst := filepath.Join(out, filepath.FromSlash(strings.TrimPrefix(r.From, "/")))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, buf.Bytes(), 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("anydocs: %d pages → %s\n", len(all), out)
	return nil
}

func rootPrefix(url string) string {
	depth := strings.Count(strings.TrimPrefix(url, "/"), "/")
	if depth == 0 {
		return "."
	}
	return strings.TrimSuffix(strings.Repeat("../", depth), "/")
}

func splitFront(raw []byte) (front, []byte, error) {
	var fm front
	line, _, found := bytes.Cut(raw, []byte("\n"))
	if !found || !bytes.Equal(bytes.TrimSuffix(line, []byte("\r")), []byte("---")) {
		return fm, raw, nil
	}
	start := len(line) + 1
	for pos := start; pos < len(raw); {
		line, _, found = bytes.Cut(raw[pos:], []byte("\n"))
		next := pos + len(line)
		if found {
			next++
		}
		if bytes.Equal(bytes.TrimSuffix(line, []byte("\r")), []byte("---")) {
			if err := yaml.Unmarshal(raw[start:pos], &fm); err != nil {
				return fm, nil, fmt.Errorf("invalid front matter: %w", err)
			}
			return fm, raw[next:], nil
		}
		pos = next
	}
	return fm, nil, fmt.Errorf("front matter is missing its closing delimiter")
}

func firstHeading(body []byte, fallback string) string {
	for _, l := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(l, "# ") {
			return strings.TrimSpace(l[2:])
		}
	}
	return fallback
}

func humanize(s string) string {
	s = strings.ReplaceAll(s, "-", " ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// plain turns rendered HTML into unescaped text; site.js escapes on display.
// Inline tags vanish, block tags become a space, so words neither merge nor split.
func plain(h string) string {
	h = tagRe.ReplaceAllString(inlineRe.ReplaceAllString(h, ""), " ")
	return strings.TrimSpace(wsRe.ReplaceAllString(gohtml.UnescapeString(h), " "))
}

// split cuts a rendered page at its h2/h3 headings so a search hit links to
// the section it matched. searchParts applies the text budget for the index.
func split(h string) []part {
	var parts []part
	cur, last := part{}, 0
	for _, m := range headRe.FindAllStringSubmatchIndex(h, -1) {
		cur.Text = plain(h[last:m[0]])
		parts = append(parts, cur)
		cur = part{Heading: plain(h[m[6]:m[7]]), ID: h[m[4]:m[5]]}
		last = m[1]
	}
	cur.Text = plain(h[last:])
	return append(parts, cur)
}

func extractTOC(h string) []tocItem {
	var items []tocItem
	for _, m := range headRe.FindAllStringSubmatch(h, -1) {
		lvl := 2
		if m[1] == "3" {
			lvl = 3
		}
		items = append(items, tocItem{Level: lvl, Heading: plain(m[3]), ID: m[2]})
	}
	return items
}

func wrapTables(h string) string {
	h = tableOpenRe.ReplaceAllStringFunc(h, func(m string) string {
		return `<div class="table-wrap">` + m
	})
	return strings.ReplaceAll(h, "</table>", "</table></div>")
}

func collectRedirects(pages []*page) ([]redirect, error) {
	realURLs := make(map[string]string, len(pages))
	for _, p := range pages {
		realURLs[p.URL] = p.Src
	}
	seen := make(map[string]string)
	var out []redirect
	for _, p := range pages {
		for _, raw := range p.Aliases {
			fromRaw, frag, hasArrow := strings.Cut(raw, "->")
			from := "/" + strings.TrimLeft(strings.TrimSpace(fromRaw), "/")
			if from == "/" || from == "/index.html" {
				return nil, fmt.Errorf("%s: invalid alias %q", p.Src, raw)
			}
			if owner, ok := realURLs[from]; ok {
				return nil, fmt.Errorf("%s: alias %s collides with existing page %s", p.Src, from, owner)
			}
			if owner, ok := seen[from]; ok {
				return nil, fmt.Errorf("%s: duplicate alias %s (already claimed by %s)", p.Src, from, owner)
			}
			seen[from] = p.Src
			target := p.URL
			if hasArrow {
				frag = strings.TrimSpace(frag)
				if strings.HasPrefix(frag, "#") {
					target = p.URL + frag
				} else if strings.HasPrefix(frag, "/") {
					target = frag
				} else if frag != "" {
					target = p.URL + "#" + frag
				}
			}
			out = append(out, redirect{From: from, Target: target})
		}
	}
	return out, nil
}

// Keep every heading and search target, with a shared body-text budget per
// page so full reference pages remain completely searchable.
const searchTextLimit = 65536

func searchParts(parts []part) []part {
	bounded := append([]part(nil), parts...)
	order := make([]int, len(parts))
	lengths := make([]int, len(parts))
	for i, p := range parts {
		order[i] = i
		lengths[i] = utf8.RuneCountInString(p.Text)
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(lengths[a], lengths[b]) })
	remaining := searchTextLimit
	for i, index := range order {
		budget := min(lengths[index], remaining/(len(order)-i))
		bounded[index].Text = truncate(parts[index].Text, budget)
		remaining -= budget
	}
	return bounded
}

func truncate(s string, maxRunes int) string {
	count := 0
	for index := range s {
		if count == maxRunes {
			return s[:index]
		}
		count++
	}
	return s
}

func copyDir(from, to string) error {
	if _, err := os.Stat(from); err != nil {
		return nil
	}
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
}

// Resolve sources by their public URLs, which do not depend on section order.
// Custom source trees may omit a client only when no page links to its download.
func writeExamples(src, out string, pages []*page, md goldmark.Markdown) error {
	byURL := make(map[string]*page, len(pages))
	for _, p := range pages {
		byURL[p.URL] = p
	}
	for _, example := range []struct{ url, lang, filename string }{
		{"/quickstart/javascript.html", "js", "client.mjs"},
		{"/quickstart/python.html", "python", "client.py"},
	} {
		p := byURL[example.url]
		if p == nil {
			if referrer := downloadReferrer(pages, "/assets/examples/"+example.filename); referrer != "" {
				return fmt.Errorf("%s: download %s requires a source page at %s", referrer, example.filename, example.url)
			}
			continue
		}
		source, err := os.ReadFile(filepath.Join(src, p.Src))
		if err != nil {
			return fmt.Errorf("%s: %w", p.Src, err)
		}
		_, source, err = splitFront(source)
		if err != nil {
			return fmt.Errorf("%s: %w", p.Src, err)
		}
		// Use the renderer's fence rules, including longer and tilde fences.
		doc := md.Parser().Parse(text.NewReader(source))
		var body bytes.Buffer
		blocks := 0
		_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
			block, ok := n.(*ast.FencedCodeBlock)
			if !entering || !ok || string(block.Language(source)) != example.lang {
				return ast.WalkContinue, nil
			}
			code := block.Lines().Value(source)
			body.Write(code)
			if len(code) > 0 && code[len(code)-1] != '\n' {
				body.WriteByte('\n')
			}
			body.WriteString("\n")
			blocks++
			return ast.WalkContinue, nil
		})
		if blocks == 0 {
			return fmt.Errorf("no %s examples found in %s", example.lang, p.Src)
		}
		directory := filepath.Join(out, "assets", "examples")
		if err := os.MkdirAll(directory, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(directory, example.filename), body.Bytes(), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func downloadReferrer(pages []*page, download string) string {
	for _, p := range pages {
		base := &url.URL{Path: p.URL}
		tokens := xhtml.NewTokenizer(strings.NewReader(string(p.Body)))
		for tokenType := tokens.Next(); tokenType != xhtml.ErrorToken; tokenType = tokens.Next() {
			if tokenType != xhtml.StartTagToken && tokenType != xhtml.SelfClosingTagToken {
				continue
			}
			for _, attr := range tokens.Token().Attr {
				if attr.Key != "href" {
					continue
				}
				link, err := url.Parse(attr.Val)
				if err != nil || link.IsAbs() || link.Host != "" {
					continue
				}
				if base.ResolveReference(link).Path == download {
					return p.Src
				}
			}
		}
	}
	return ""
}

const pageTpl = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Page.Title}} · Any docs</title>
{{if .Page.Description}}<meta name="description" content="{{.Page.Description}}">{{end}}
<link rel="stylesheet" href="{{.Root}}/assets/site.css">
<link rel="icon" href="{{.Root}}/assets/favicon.svg">
</head>
<body>
<div class="shell">
<aside class="side" id="side">
  <div class="side-head">
    <a class="brand" href="{{.Root}}/index.html"><span class="mark"><svg class="logo" viewBox="0 0 57 12" fill="none" xmlns="http://www.w3.org/2000/svg" aria-label="Any"><path fill="currentColor" d="M0 2.4H4.01408V12H0V2.4ZM2.00704 0H14.0493V2.4H2.00704V0ZM4.01408 7.2H8.02817V9.6H4.01408V7.2ZM20.0704 0H24.0845V12H20.0704V0ZM40.9437 0H44.9577V4.8H40.9437V0ZM24.0845 2.4H26.493V4.8H24.0845V2.4ZM25.2887 4.8H27.6972V7.2H25.2887V4.8ZM42.9507 4.8H54.993V7.2H42.9507V4.8ZM26.493 7.2H28.9014V9.6H26.493V7.2ZM28.9014 0H36.9296V12H28.9014V0ZM48.9718 0H57V4.8H48.9718V0ZM44.9577 7.2H52.9859V12H44.9577V7.2ZM8.02817 2.4H16.0563V12H8.02817V2.4Z"/></svg><i class="cursor" aria-hidden="true"></i></span><span class="tag">docs</span></a>
  </div>
  <nav class="side-nav">
{{$cur := .Page.URL}}{{$root := .Root}}
{{range .Sections}}
  {{if .GroupHeader}}<div class="nav-group">{{.GroupHeader}}</div>{{end}}
  <details class="sec"{{if hasPrefix $cur (printf "/%s/" .Slug)}} open{{end}}>
    <summary><span class="num">{{if .Num}}{{.Num}}.{{end}}</span><span class="sec-title">{{.Title}}</span><svg class="chev plus" viewBox="0 0 16 16" fill="none" xmlns="http://www.w3.org/2000/svg" aria-hidden="true"><path d="M6 12L10 8L6 4" stroke="currentColor" stroke-width="1.2" stroke-linecap="round"/></svg><svg class="chev minus" viewBox="0 0 16 16" fill="none" xmlns="http://www.w3.org/2000/svg" aria-hidden="true"><path d="M4 6.671L8 10.671L12 6.671" stroke="currentColor" stroke-width="1.2" stroke-linecap="round"/></svg></summary>
    <ul>
    {{range $p := .Pages}}<li><a href="{{$root}}{{$p.URL}}"{{if eq $p.URL $cur}} class="active" aria-current="page"{{end}}><span class="item-title">{{if $p.IsIndex}}Overview{{else}}{{$p.Title}}{{end}}</span></a></li>
    {{end}}</ul>
  </details>
{{end}}
  </nav>
  <div class="side-foot">
    <a href="{{.Root}}/reference/http-api.html">API</a><a href="{{.Root}}/reference/cli.html">CLI</a><a href="https://github.com/anyproto/any">GitHub</a>
  </div>
</aside>
<div class="content">
<div class="bar">
  <button class="menu" id="menu" aria-label="Menu" aria-controls="side" aria-expanded="false">☰</button>
  <p class="crumb">{{if .Page.Section}}<span class="sec-name">{{.Page.Section.Title}}</span><span class="sep">/</span>{{end}}{{if .Page.IsIndex}}Overview{{else}}{{.Page.Title}}{{end}}</p>
  <div class="search" id="search"><svg class="ico" viewBox="0 0 16 16" fill="none" xmlns="http://www.w3.org/2000/svg" aria-hidden="true"><path fill="currentColor" d="M7 2.5C9.48528 2.5 11.5 4.51472 11.5 7C11.5 7.97182 11.1908 8.87085 10.667 9.60645L13.5303 12.4697C13.8232 12.7626 13.8232 13.2374 13.5303 13.5303C13.2374 13.8232 12.7626 13.8232 12.4697 13.5303L9.60645 10.667C8.87085 11.1908 7.97182 11.5 7 11.5C4.51472 11.5 2.5 9.48528 2.5 7C2.5 4.51472 4.51472 2.5 7 2.5ZM7 3.59961C5.12223 3.59961 3.59961 5.12223 3.59961 7C3.59961 8.87777 5.12223 10.4004 7 10.4004C8.87777 10.4004 10.4004 8.87777 10.4004 7C10.4004 5.12223 8.87777 3.59961 7 3.59961Z"/></svg><input id="q" type="search" placeholder="Search docs… (⌘K / /)" autocomplete="off" aria-label="Search docs" role="combobox" aria-autocomplete="list" aria-controls="results" aria-expanded="false"><span class="esc" aria-hidden="true">ESC</span><div id="results" class="results" role="listbox" hidden></div></div>
</div>
<main class="main">
  {{$showTOC := and (ne .Page.URL "/index.html") (ge (len .Page.TOC) 3)}}
  <div class="page-grid{{if $showTOC}} has-toc{{end}}">
    <div class="article-col">
      {{if $showTOC}}
      <details class="toc-inline">
        <summary>On this page</summary>
        <nav aria-label="On this page"><ul>{{range .Page.TOC}}<li{{if eq .Level 3}} class="sub"{{end}}><a href="#{{.ID}}">{{.Heading}}</a></li>{{end}}</ul></nav>
      </details>
      {{end}}
      <article class="doc">
        {{.Page.Body}}
      </article>
      <nav class="pager">
        {{if .Page.Prev}}<a class="prev" href="{{.Root}}{{.Page.Prev.URL}}"><small>Previous</small><span>{{.Page.Prev.Title}}</span></a>{{end}}
        {{if .Page.Next}}<a class="next" href="{{.Root}}{{.Page.Next.URL}}"><small>Next</small><span>{{.Page.Next.Title}}</span></a>{{end}}
      </nav>
      <footer class="foot">
        <p class="meta"><a href="https://github.com/anyproto/any/edit/main/website/{{.Page.Src}}">Edit this page on GitHub</a> · <code>website/{{.Page.Src}}</code> · <a href="{{.Root}}/llms.txt">llms.txt</a></p>
      </footer>
    </div>
    {{if $showTOC}}
    <aside class="toc" aria-label="On this page">
      <p class="toc-title">On this page</p>
      <ul>{{range .Page.TOC}}<li{{if eq .Level 3}} class="sub"{{end}}><a href="#{{.ID}}">{{.Heading}}</a></li>{{end}}</ul>
    </aside>
    {{end}}
  </div>
</main>
</div>
</div>
<script>window.__root={{.Root}};</script>
<script src="{{.Root}}/assets/site.js"></script>
</body>
</html>`

const redirectTpl = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta http-equiv="refresh" content="0; url={{.Href}}">
<link rel="canonical" href="{{.Href}}">
<title>Redirecting · Any docs</title>
</head>
<body>
<p>Redirecting to <a href="{{.Href}}">{{.Target}}</a>…</p>
<script>location.replace({{.Href}});</script>
</body>
</html>`

// cardHrefRe matches a home-page section card: <a href="<slug>/index.html"><strong>Title</strong>
var cardHrefRe = regexp.MustCompile(`<a href="([a-z0-9-]+)/index\.html"><strong>`)

// numberSectionCards prefixes each home-page section card with the same ordinal the
// sidebar shows, looked up from the section the card links to. A card pointing at
// something that is not a section is left alone.
func numberSectionCards(body string, sections []*section) string {
	num := map[string]string{}
	for _, s := range sections {
		if s.Num != "" {
			num[s.Slug] = s.Num
		}
	}
	return cardHrefRe.ReplaceAllStringFunc(body, func(m string) string {
		sub := cardHrefRe.FindStringSubmatch(m)
		n, ok := num[sub[1]]
		if !ok {
			return m
		}
		return strings.Replace(m, "<strong>", `<strong><span class="num">`+n+`.</span>`, 1)
	})
}

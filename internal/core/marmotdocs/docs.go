// Package marmotdocs is Marmot's own documentation, bundled into the server so the assistant can answer questions about using and setting up Marmot from the docs rather than from memory.
//
// The two files are the docs site's llms.txt (an index: each page's title, address and summary) and llms-full.txt (every page's text), built from web/docs by make docs-llms, which records the commit in data/SOURCE. They are embedded, so an instance never fetches them, and only these pages can be read: nothing here takes an address to fetch.
package marmotdocs

import (
	"bufio"
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
)

var (
	//go:embed data/llms.txt
	indexFile []byte
	//go:embed data/llms-full.txt
	fullFile []byte
	//go:embed data/SOURCE
	sourceFile []byte
)

// Site is the docs site every bundled page lives on.
const Site = "https://marmotdata.io"

// Page is one page of the docs.
type Page struct {
	// Path is the page's address on Site, such as /docs/MCP/, its key.
	Path    string
	URL     string
	Title   string
	Section string
	Summary string
	// Text is the page's markdown, its headings one level down from the site's.
	Text string

	terms  map[string]float64
	length float64
}

// Hit is a page that matched a search.
type Hit struct {
	URL     string
	Title   string
	Snippet string
	Score   float64
}

// Docs is the bundled documentation, read once and never changed.
type Docs struct {
	index  string
	source string
	pages  []*Page
	byPath map[string]*Page
	idf    map[string]float64
	avgLen float64
	fields map[*Page]fields
}

var (
	loadOnce sync.Once
	loaded   *Docs
	loadErr  error
)

// Bundled returns the docs embedded in this binary. They are parsed on first
// use and shared after, since they never change while it runs.
func Bundled() (*Docs, error) {
	loadOnce.Do(func() {
		loaded, loadErr = Parse(indexFile, fullFile)
		if loaded != nil {
			loaded.source = strings.TrimSpace(string(sourceFile))
		}
	})
	return loaded, loadErr
}

// Index is llms.txt as bundled: every page's title, address and summary.
func (d *Docs) Index() string { return d.index }

// Outline is a short map of the docs for a prompt: the documentation's
// page titles grouped by the part of the site they are in, and a count of
// the articles and posts in each other section. It is a tenth of the
// index's size, enough to know what the docs cover; search finds the
// pages themselves.
func (d *Docs) Outline() string {
	var groups []string
	titles := map[string][]string{}
	others := map[string]int{}
	var otherOrder []string
	for _, p := range d.pages {
		if p.Section != "Documentation" {
			if others[p.Section] == 0 {
				otherOrder = append(otherOrder, p.Section)
			}
			others[p.Section]++
			continue
		}
		g := pageGroup(p.Path)
		if _, ok := titles[g]; !ok {
			groups = append(groups, g)
		}
		titles[g] = append(titles[g], p.Title)
	}
	var b strings.Builder
	for _, g := range groups {
		fmt.Fprintf(&b, "- %s: %s\n", g, strings.Join(titles[g], "; "))
	}
	for _, s := range otherOrder {
		fmt.Fprintf(&b, "- %s: %d articles\n", s, others[s])
	}
	return strings.TrimSpace(b.String())
}

// pageGroup is the part of the site a documentation page is in, from its
// path: /docs/Cloud/Tasks/create-a-task is in Cloud/Tasks, and so is the
// part's own page, /docs/Cloud/Tasks/. A page at the top, such as
// /docs/glossary, is in General.
func pageGroup(path string) string {
	rest := strings.TrimPrefix(strings.TrimPrefix(path, "/docs/"), "next/")
	parts := strings.Split(strings.TrimSuffix(rest, "/"), "/")
	if !strings.HasSuffix(rest, "/") {
		parts = parts[:len(parts)-1]
	}
	if len(parts) == 0 {
		return "General"
	}
	return strings.Join(parts, "/")
}

// Source is the commit the docs were built from.
func (d *Docs) Source() string { return d.source }

// Pages are every page, in the index's order.
func (d *Docs) Pages() []*Page { return d.pages }

var indexLine = regexp.MustCompile(`^- \[(.+?)\]\((https?://[^)\s]+)\)(?::\s*(.*))?$`)

// Parse reads an index and the full text that goes with it. The full text
// has the pages in the index's order, each under a "## Title" line; that is
// the only place such a line appears outside a code block, so the pages are
// split there and matched to the index one by one. A count or title that
// does not line up is an error, so a docs build that changed its layout
// fails the tests rather than mixing up pages.
func Parse(index, full []byte) (*Docs, error) {
	d := &Docs{index: strings.TrimSpace(string(index)), byPath: map[string]*Page{}}
	section := ""
	for _, line := range strings.Split(d.index, "\n") {
		if strings.HasPrefix(line, "## ") {
			section = strings.TrimSpace(line[3:])
			continue
		}
		m := indexLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		path, ok := sitePath(m[2])
		if !ok {
			return nil, fmt.Errorf("index entry %q is not on %s", m[1], Site)
		}
		if _, dup := d.byPath[path]; dup {
			return nil, fmt.Errorf("index lists %s twice", path)
		}
		p := &Page{Path: path, URL: Site + path, Title: m[1], Section: section, Summary: strings.TrimSpace(m[3])}
		d.pages = append(d.pages, p)
		d.byPath[path] = p
	}
	if len(d.pages) == 0 {
		return nil, errors.New("the index lists no pages")
	}

	want := make([]string, len(d.pages))
	for i, p := range d.pages {
		want[i] = p.Title
	}
	bodies, err := splitPages(full, want)
	if err != nil {
		return nil, err
	}
	for i, p := range d.pages {
		p.Text = withoutHeadMarkup(bodies[i])
	}
	d.indexTerms()
	return d, nil
}

// splitPages splits the full text into the pages titled want, in order.
// Each page starts with a "## Title" line outside a code block, after the
// "---" that ends the page before it. A page may hold "## " lines of its
// own, so a line starts a page only when it names the next title expected.
// What comes before the first page is the site's own
// introduction.
func splitPages(full []byte, want []string) ([]string, error) {
	var bodies []string
	var cur *strings.Builder
	fence := ""
	afterRule := false
	flush := func() {
		if cur != nil {
			body := strings.TrimSpace(cur.String())
			bodies = append(bodies, strings.TrimSpace(strings.TrimSuffix(body, "---")))
		}
	}
	sc := bufio.NewScanner(bytes.NewReader(full))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		switch {
		case fence == "" && (strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")):
			fence = trimmed[:3]
		case fence != "" && strings.HasPrefix(trimmed, fence):
			fence = ""
		}
		next := len(bodies) + boolInt(cur != nil)
		if fence == "" && (afterRule || cur == nil) && next < len(want) && strings.HasPrefix(line, "## ") &&
			sameTitle(want[next], strings.TrimSpace(line[3:])) {
			flush()
			cur = &strings.Builder{}
			afterRule = false
			continue
		}
		if trimmed != "" {
			afterRule = fence == "" && trimmed == "---"
		}
		if cur != nil {
			cur.WriteString(line)
			cur.WriteByte('\n')
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading the full text: %w", err)
	}
	flush()
	if len(bodies) != len(want) {
		next := "the end"
		if len(bodies) < len(want) {
			next = fmt.Sprintf("%q", want[len(bodies)])
		}
		return nil, fmt.Errorf("the full text has %d of the index's %d pages: %s was not found in order", len(bodies), len(want), next)
	}
	return bodies, nil
}

// sameTitle reports whether the index's title and a page's are the same
// page's: one may qualify the other, as the page "Pipelines (Populating)"
// is "Pipelines" in the index.
func sameTitle(index, page string) bool {
	return strings.HasPrefix(page, index) || strings.HasPrefix(index, page)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// sitePath is the page path a docs address names, or false when it is not
// an address on Site. A bare path is taken as one on Site.
func sitePath(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	if u.Scheme != "" || u.Host != "" {
		host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
		if (u.Scheme != "https" && u.Scheme != "http") || host != "marmotdata.io" || u.Port() != "" || u.User != nil {
			return "", false
		}
	}
	p := u.Path
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p, true
}

// Page returns the page an address or path names. Only bundled pages are
// found: anything else, another site included, is not.
func (d *Docs) Page(addr string) (*Page, bool) {
	path, ok := sitePath(addr)
	if !ok {
		return nil, false
	}
	for _, candidate := range pathVariants(path) {
		if p, ok := d.byPath[candidate]; ok {
			return p, true
		}
	}
	// Case aside, as people and models write paths
	for _, candidate := range pathVariants(path) {
		for key, p := range d.byPath {
			if strings.EqualFold(key, candidate) {
				return p, true
			}
		}
	}
	return nil, false
}

// pathVariants are the forms of a path that name the same page: with and
// without a trailing slash, and the docs' preview version (/docs/next/) for
// the released one and back, since some pages are listed only in one.
func pathVariants(p string) []string {
	base := strings.TrimSuffix(p, "/")
	out := []string{p, base, base + "/"}
	if rest, ok := strings.CutPrefix(base, "/docs/next/"); ok {
		out = append(out, "/docs/"+rest, "/docs/"+rest+"/")
	} else if rest, ok := strings.CutPrefix(base, "/docs/"); ok {
		out = append(out, "/docs/next/"+rest, "/docs/next/"+rest+"/")
	}
	return out
}

// withoutHeadMarkup drops the HTML some pages carry for search engines (a
// canonical link, meta tags, structured data in a script), which says
// nothing the page's text does not and would only skew search.
func withoutHeadMarkup(text string) string {
	var b strings.Builder
	inScript := false
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case inScript:
			if strings.Contains(t, "</script>") {
				inScript = false
			}
			continue
		case strings.HasPrefix(t, "<script"):
			inScript = !strings.Contains(t, "</script>")
			continue
		case strings.HasPrefix(t, "<link"), strings.HasPrefix(t, "<meta"), strings.HasPrefix(t, "<head"), strings.HasPrefix(t, "</head"):
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

// Search scores each word as BM25 over a page's text, plus a fixed amount
// for each of the page's title, address, headings and summary it is in,
// since a word there says what the page is about however long the page is.
// Pages people use Marmot from come before articles and posts.
const (
	bm25K1        = 1.2
	bm25B         = 0.75
	boostTitle    = 2.0
	boostPath     = 1.0
	boostHeadings = 0.8
	boostSummary  = 0.6
)

// boostTitleCover is added in full for a page whose title the query
// explains word for word, and in part for one whose title names more, such
// as a product the question did not ask about. Without it "AI agents MCP"
// found the Claude Agent SDK page ahead of the MCP server page: both
// titles hold one of its words, and the SDK page says agent more often.
const boostTitleCover = 3.0

// sectionWeight favours the documentation over the site's articles and blog
// posts, which compare and explain rather than say how.
var sectionWeight = map[string]float64{"Documentation": 1, "Resources": 0.5, "Blog": 0.4}

// systemWords are kinds and names of systems Marmot catalogs. Each plugin's
// own page is in the plugin registry, not these docs, so a question about
// connecting one looks for how pipelines and plugins are set up, ahead of
// pages that only name the system in passing. The words are kept as Tokens
// gives them, so "postgres" is matched as its singular "postgre".
var systemWords = tokenSet(
	"warehouse", "database", "lakehouse", "snowflake", "bigquery", "redshift", "databricks", "postgres", "postgresql",
	"mysql", "kafka", "s3", "glue", "clickhouse", "dbt", "airflow", "trino", "iceberg", "mongodb", "elasticsearch",
	"dynamodb", "looker", "tableau", "metabase", "sqlserver", "oracle", "athena", "synapse", "bigtable", "spanner",
)

// expansions are words a question implies without saying, with how much
// each counts against a word the person wrote. A system's name implies
// a pipeline, which is how one is connected, and less so a plugin, since
// plugin pages also cover building and publishing them. SSO is spelled out.
var expansions = func() map[string]map[string]float64 {
	out := map[string]map[string]float64{
		"sso": {"single": 1, "sign": 1},
	}
	for w := range systemWords {
		out[w] = map[string]float64{"pipeline": expandPipeline, "plugin": expandPlugin}
	}
	return out
}()

const (
	expandPipeline = 2.0
	expandPlugin   = 1.0
)

func tokenSet(words ...string) map[string]bool {
	out := map[string]bool{}
	for _, w := range words {
		for _, t := range Tokens(w) {
			out[t] = true
		}
	}
	return out
}

type fields struct {
	title, path, headings, summary map[string]bool
}

func set(text string) map[string]bool {
	out := map[string]bool{}
	for _, t := range Tokens(text) {
		out[t] = true
	}
	return out
}

// titleCover is how much of a page's title the query's words cover, each
// title word counted by how rare it is, from 0 to 1.
func (d *Docs) titleCover(title map[string]bool, weights map[string]float64) float64 {
	all, hit := 0.0, 0.0
	for t := range title {
		all += d.idf[t]
		if weights[t] > 0 {
			hit += d.idf[t]
		}
	}
	if all == 0 {
		return 0
	}
	return hit / all
}

func (d *Docs) indexTerms() {
	df := map[string]int{}
	total := 0.0
	d.fields = make(map[*Page]fields, len(d.pages))
	for _, p := range d.pages {
		var heads []string
		for _, line := range strings.Split(p.Text, "\n") {
			if strings.HasPrefix(line, "#") {
				heads = append(heads, strings.TrimSpace(strings.TrimLeft(line, "#")))
			}
		}
		d.fields[p] = fields{title: set(p.Title), path: set(p.Path), headings: set(strings.Join(heads, " ")), summary: set(p.Summary)}
		p.terms = map[string]float64{}
		for _, t := range Tokens(p.Text) {
			p.terms[t]++
			p.length++
		}
		seen := map[string]bool{}
		for t := range p.terms {
			seen[t] = true
		}
		for _, f := range []map[string]bool{d.fields[p].title, d.fields[p].path, d.fields[p].headings, d.fields[p].summary} {
			for t := range f {
				seen[t] = true
			}
		}
		for t := range seen {
			df[t]++
		}
		total += p.length
	}
	n := float64(len(d.pages))
	d.avgLen = math.Max(total/n, 1)
	d.idf = make(map[string]float64, len(df))
	for t, f := range df {
		d.idf[t] = math.Log(1 + (n-float64(f)+0.5)/(float64(f)+0.5))
	}
}

// Search ranks the pages for query, best first, and returns at most limit
// with a short snippet each.
func (d *Docs) Search(query string, limit int) []Hit {
	terms := Tokens(query)
	if len(terms) == 0 || limit <= 0 {
		return nil
	}
	weights := map[string]float64{}
	for _, t := range terms {
		weights[t] = 1
	}
	for _, t := range terms {
		for extra, w := range expansions[t] {
			if weights[extra] < w {
				weights[extra] = w
			}
		}
	}
	type scored struct {
		p     *Page
		score float64
	}
	var all []scored
	for _, p := range d.pages {
		f := d.fields[p]
		s := 0.0
		for t, qw := range weights {
			w := 0.0
			if tf := p.terms[t]; tf > 0 {
				w += tf * (bm25K1 + 1) / (tf + bm25K1*(1-bm25B+bm25B*p.length/d.avgLen))
			}
			if f.title[t] {
				w += boostTitle
			}
			if f.path[t] {
				w += boostPath
			}
			if f.headings[t] {
				w += boostHeadings
			}
			if f.summary[t] {
				w += boostSummary
			}
			s += qw * d.idf[t] * w
		}
		if s > 0 {
			s += boostTitleCover * d.titleCover(f.title, weights)
			weight, ok := sectionWeight[p.Section]
			if !ok {
				weight = 1
			}
			all = append(all, scored{p, s * weight})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].score > all[j].score })
	if len(all) > limit {
		all = all[:limit]
	}
	hits := make([]Hit, len(all))
	for i, s := range all {
		hits[i] = Hit{URL: s.p.URL, Title: s.p.Title, Snippet: snippet(s.p, terms), Score: s.score}
	}
	return hits
}

const snippetRunes = 240

// snippet is the first paragraph of a page that holds a word searched for,
// or failing that its summary.
func snippet(p *Page, terms []string) string {
	want := map[string]bool{}
	for _, t := range terms {
		want[t] = true
	}
	inFence := false
	for _, line := range strings.Split(p.Text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "|") {
			continue
		}
		for _, t := range Tokens(trimmed) {
			if want[t] {
				return clip(trimmed, snippetRunes)
			}
		}
	}
	return clip(p.Summary, snippetRunes)
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

var stopWords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true, "be": true, "by": true, "can": true,
	"do": true, "does": true, "for": true, "from": true, "how": true, "i": true, "in": true, "is": true, "it": true,
	"its": true, "me": true, "my": true, "of": true, "on": true, "or": true, "our": true, "the": true, "this": true,
	"to": true, "via": true, "over": true, "using": true, "into": true, "through": true, "we": true, "what": true, "when": true, "where": true, "which": true, "with": true, "you": true, "your": true,
}

// Tokens are the words of text as search compares them: lower case, split on
// anything that is not a letter or digit, without the commonest words, and
// with a plural's s dropped.
func Tokens(text string) []string {
	fields := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := fields[:0]
	for _, f := range fields {
		if stopWords[f] || len(f) < 2 {
			continue
		}
		if len(f) > 3 && strings.HasSuffix(f, "s") && !strings.HasSuffix(f, "ss") {
			f = f[:len(f)-1]
		}
		out = append(out, f)
	}
	return out
}

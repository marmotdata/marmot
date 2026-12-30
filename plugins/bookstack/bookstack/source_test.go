package bookstack

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	s := &Source{noSleep: true}
	r, err := s.Discover(context.Background(), f.config(extra))
	require.NoError(t, err)
	return r
}

func byMRN(r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	m := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		m[*a.MRN] = a
	}
	return m
}

func edges(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, l := range r.Lineage {
		out = append(out, l.Source+" "+l.Type+" "+l.Target)
	}
	return out
}

func (f *fake) mrn(kind, id string) string {
	return "mrn://asset/" + kind + "/bookstack/\"" + f.host() + "\"." + id
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, nil)
	assets := byMRN(r)
	m := f.mrn

	var got []string
	for k := range assets {
		got = append(got, k)
	}
	// The draft 13 and the template 14 are left out.
	assert.ElementsMatch(t, []string{
		m("shelf", "5"), m("shelf", "6"), m("book", "1"), m("book", "3"), m("chapter", "2"),
		m("page", "10"), m("page", "11"), m("page", "12"), m("page", "20"),
	}, got)

	assert.ElementsMatch(t, []string{
		m("shelf", "5") + " CONTAINS " + m("book", "1"),
		m("shelf", "5") + " CONTAINS " + m("book", "3"),
		m("shelf", "6") + " CONTAINS " + m("book", "3"),
		m("book", "1") + " CONTAINS " + m("chapter", "2"),
		m("chapter", "2") + " CONTAINS " + m("page", "10"),
		m("book", "1") + " CONTAINS " + m("page", "11"),
		m("book", "1") + " CONTAINS " + m("page", "12"),
		m("book", "3") + " CONTAINS " + m("page", "20"),
		// A permalink and a page address on the public host; never the uncatalogued page 99 or another host.
		m("page", "10") + " REFERENCES " + m("page", "11"),
		m("page", "10") + " REFERENCES " + m("page", "12"),
	}, edges(r))

	book := assets[m("book", "1")]
	assert.Equal(t, "Handbook", *book.Name)
	assert.Equal(t, "How we work.", *book.Description)
	assert.Equal(t, map[string]any{
		"book_id": int64(1), "slug": "handbook", "tags": []string{"team: orders", "core"}, "owner": "Ada Lovelace", "created_by": "Admin", "updated_by": "Admin",
		"created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-02T03:04:05Z", "url": f.url() + "/books/handbook",
	}, book.Metadata)

	chapter := assets[m("chapter", "2")]
	assert.Equal(t, map[string]any{
		"chapter_id": int64(2), "slug": "runbooks", "book": "Handbook", "book_id": int64(1), "priority": int64(2), "tags": []string{"ops"},
		"owner": "Admin", "created_by": "Admin", "updated_by": "Admin", "created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-02T03:04:05Z",
		"url": f.url() + "/books/handbook/chapter/runbooks",
	}, chapter.Metadata)

	deploy := assets[m("page", "10")]
	assert.Equal(t, "Deploy", *deploy.Description)
	assert.Equal(t, map[string]any{
		"page_id": int64(10), "slug": "deploying-orders", "book": "Handbook", "book_id": int64(1), "chapter": "Runbooks", "chapter_id": int64(2),
		"priority": int64(1), "editor": "markdown", "draft": false, "template": false, "tags": []string{"kind: runbook"},
		"owner": "Ada Lovelace", "created_by": "Admin", "updated_by": "Ada Lovelace", "created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-02T03:04:05Z",
		"url": f.url() + "/books/handbook/page/deploying-orders",
	}, deploy.Metadata)
	assert.Equal(t, "Shelf Engineering.", *assets[m("shelf", "5")].Description)

	docs := map[string]string{}
	for _, d := range r.Documentation {
		docs[d.MRN] = d.Content
		assert.Equal(t, provider, d.Source)
	}
	assert.Len(t, docs, 4)
	assert.Equal(t, "# Deploy\n\nRun the script. See [loose](/link/11).", docs[m("page", "10")], "a Markdown page keeps its Markdown")
	assert.Equal(t, "## Overview\n\nSome **bold** text.\n\n```sql\nselect 1;\n```", docs[m("page", "12")], "an HTML page is converted")
	assert.Equal(t, "Outside any chapter.\n\n> Mind the gap.", docs[m("page", "11")])

	// Privacy: no email, comment or revision note reaches anything the run sends.
	raw, err := json.Marshal(r)
	require.NoError(t, err)
	for _, trap := range []string{trapEmail, "admin@private.example", trapComment, trapChangelog} {
		assert.NotContains(t, string(raw), trap)
	}
	assert.Zero(t, f.callsTo("GET /api/users"))
	assert.Zero(t, f.callsTo("GET /api/revisions"))
	assert.Zero(t, f.callsTo("GET /api/comments"))
	assert.Zero(t, f.callsTo("GET /api/audit-log"))
	assert.Zero(t, f.callsTo("GET /api/pages/13"), "a draft is never read")
}

func TestDiscoverOptions(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, map[string]any{"include_drafts": true, "include_templates": true, "include_content": false, "include_links": false, "include_shelves": false})
	assets := byMRN(r)
	assert.Contains(t, assets, f.mrn("page", "13"))
	assert.Equal(t, f.url()+"/books/handbook/draft/13", assets[f.mrn("page", "13")].Metadata["url"])
	assert.Equal(t, true, assets[f.mrn("page", "14")].Metadata["template"])
	assert.NotContains(t, assets, f.mrn("shelf", "5"))
	assert.Empty(t, r.Documentation)
	for _, e := range edges(r) {
		assert.NotContains(t, e, "REFERENCES")
	}

	// A list of books keeps those books and only the shelves holding one.
	f = newFake(t)
	r = discover(t, f, map[string]any{"books": []any{"Handbook"}})
	assets = byMRN(r)
	assert.Contains(t, assets, f.mrn("shelf", "5"))
	assert.NotContains(t, assets, f.mrn("shelf", "6"))
	assert.NotContains(t, assets, f.mrn("book", "3"))
	assert.NotContains(t, assets, f.mrn("page", "20"))
	assert.NotContains(t, edges(r), f.mrn("shelf", "5")+" CONTAINS "+f.mrn("book", "3"))

	// MaxPages stops the run early.
	r = discover(t, newFake(t), map[string]any{"max_pages": 2})
	n := 0
	for _, a := range r.Assets {
		if a.Type == pageType {
			n++
		}
	}
	assert.Equal(t, 2, n)
	reason := "The run stopped at 2 pages, the pipeline's max_pages. Raise it to read the rest."
	assert.Equal(t, []pluginsdk.NotRead{{Type: chapterType, Reason: reason}, {Type: pageType, Reason: reason}}, r.NotRead)
}

func TestWhatIsMissingWasReadUnlessNamed(t *testing.T) {
	assert.Contains(t, Meta().Features, "Unread Parts")
	f := newFake(t)
	require.Empty(t, discover(t, f, nil).NotRead)

	// The only page of a book is deleted: the book is sent empty, and nothing counts as unread.
	f.pages = slices.DeleteFunc(f.pages, func(p *fakePage) bool { return p.id == 20 })
	r := discover(t, f, nil)
	assert.Contains(t, byMRN(r), f.mrn("book", "3"))
	assert.NotContains(t, byMRN(r), f.mrn("page", "20"))
	assert.Empty(t, r.NotRead)

	// The last page of a chapter goes the same way.
	f.pages = slices.DeleteFunc(f.pages, func(p *fakePage) bool { return p.id == 10 })
	assert.Empty(t, discover(t, f, nil).NotRead)

	for name, c := range map[string]struct {
		hide   func(f *fake)
		unread []string
	}{
		"no book":    {func(f *fake) { f.hideBooks = true }, []string{bookType, chapterType, pageType}},
		"no content": {func(f *fake) { f.hideContents = true }, []string{chapterType, pageType}},
		"no page":    {func(f *fake) { f.pages = nil }, []string{pageType}},
	} {
		f := newFake(t)
		c.hide(f)
		r := discover(t, f, nil)
		assert.Contains(t, byMRN(r), f.mrn("shelf", "5"), name)
		assert.Equal(t, c.unread, unreadTypes(r), name)
	}
}

func unreadTypes(r *pluginsdk.DiscoveryResult) []string {
	var types []string
	for _, p := range r.NotRead {
		types = append(types, p.Type)
	}
	return types
}

func TestDiscoverFailures(t *testing.T) {
	s := &Source{noSleep: true}
	f := newFake(t)
	f.failPage = 12
	_, err := s.Discover(context.Background(), f.config(nil))
	require.Error(t, err, "a page that cannot be read fails the run rather than withdrawing it")
	assert.Contains(t, err.Error(), "page 12")

	_, err = s.Discover(context.Background(), f.config(map[string]any{"books": []any{"nope"}}))
	require.ErrorContains(t, err, `no book "nope"`)

	_, err = s.Discover(context.Background(), f.config(map[string]any{"token_secret": "wrong"}))
	require.ErrorContains(t, err, "401")

	// A rate limit is waited out.
	f = newFake(t)
	f.rateLimit = 3
	_, err = s.Discover(context.Background(), f.config(nil))
	require.NoError(t, err)

	// Without /api/system only links to the configured address resolve.
	f = newFake(t)
	f.noSystem = true
	r, err := s.Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	for _, e := range edges(r) {
		assert.NotContains(t, e, "REFERENCES")
	}
}

func TestParseConfig(t *testing.T) {
	c, err := parseConfig(pluginsdk.RawConfig{"url": "https://Wiki.Example.com/", "token_id": "abc", "token_secret": "s", "books": []any{" Handbook "}})
	require.NoError(t, err)
	assert.Equal(t, "https://wiki.example.com", c.URL)
	assert.True(t, c.IncludeShelves)
	assert.True(t, c.IncludeContent)
	assert.True(t, c.IncludeLinks)
	assert.False(t, c.IncludeDrafts)
	assert.False(t, c.IncludeTemplates)
	assert.Equal(t, defaultMaxPages, c.MaxPages)
	assert.Equal(t, []string{"handbook"}, c.Books)

	for name, raw := range map[string]pluginsdk.RawConfig{
		"no url":         {"token_id": "a", "token_secret": "b"},
		"ftp url":        {"url": "ftp://x", "token_id": "a", "token_secret": "b"},
		"no secret":      {"url": "https://x", "token_id": "a"},
		"colon secret":   {"url": "https://x", "token_id": "a", "token_secret": "b:c"},
		"bad token id":   {"url": "https://x", "token_id": "a b", "token_secret": "b"},
		"bad book slug":  {"url": "https://x", "token_id": "a", "token_secret": "b", "books": []any{"a/b"}},
		"bad tools book": {"url": "https://x", "token_id": "a", "token_secret": "b", "tools": map[string]any{"books": []any{"../x"}}},
	} {
		_, err := parseConfig(raw)
		assert.Error(t, err, name)
	}
}

func TestPageLink(t *testing.T) {
	base, _ := url.Parse("https://wiki.example.com/docs")
	public, _ := url.Parse("http://public.example.com")
	w := &wiki{base: base, public: public}
	for href, want := range map[string]string{
		"/docs/link/7": "7",
		"https://wiki.example.com/docs/link/7#bkmrk-x": "7",
		"http://public.example.com/link/8":             "8",
		"http://public.example.com/books/Hand/page/p1": "hand/p1",
		"/docs/books/hand/page/p%C3%A9":                "hand/pé",
		"https://elsewhere.example.com/link/7":         "",
		"https://wiki.example.com/link/7":              "",
		"mailto:x@example.com":                         "",
		"/docs/books/hand/chapter/c":                   "",
		"#bkmrk-heading":                               "",
	} {
		id, b, p := w.pageLink(href)
		got := ""
		switch {
		case id != 0:
			got = strconv.FormatInt(id, 10)
		case b != "":
			got = b + "/" + p
		}
		assert.Equal(t, want, got, href)
	}
}

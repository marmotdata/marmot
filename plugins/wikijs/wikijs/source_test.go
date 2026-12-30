package wikijs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := (&Source{noSleep: true}).Discover(context.Background(), f.config(extra))
	require.NoError(t, err)
	return res
}

func assetsByMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	return out
}

func TestDiscoverCataloguesTheTree(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, nil)
	host := `"` + f.host() + `"`
	wiki := "mrn://asset/wiki/wikijs/" + f.host()
	eng := "mrn://asset/folder/wikijs/" + host + ".en.engineering"
	runbooksFolder := "mrn://asset/folder/wikijs/" + host + ".en.engineering.runbooks"
	home := "mrn://asset/page/wikijs/" + host + ".1"
	runbooks := "mrn://asset/page/wikijs/" + host + ".2"
	deploy := "mrn://asset/page/wikijs/" + host + ".3"
	fr := "mrn://asset/page/wikijs/" + host + ".6"

	assets := assetsByMRN(res)
	require.Len(t, assets, 7, "the wiki, two folders and four pages; the draft and the private page are left out")
	assert.Equal(t, "Acme Wiki", *assets[wiki].Name)
	assert.Equal(t, "engineering", *assets[eng].Name)
	assert.Equal(t, map[string]any{"path": "engineering/runbooks", "locale": "en"}, assets[runbooksFolder].Metadata)

	rb := assets[runbooks]
	assert.Equal(t, "Runbooks", *rb.Name)
	assert.Equal(t, "All runbooks", *rb.Description)
	assert.Equal(t, map[string]any{
		"page_id": int64(2), "path": "engineering/runbooks", "locale": "en", "tags": []string{"ops", "runbook"}, "published": true, "private": false,
		"editor": "markdown", "content_type": "markdown", "created_at": "2026-11-01T10:00:00.000Z", "updated_at": "2026-11-03T10:00:00.000Z",
		"author": "Ada Lovelace", "creator": "Ada Lovelace", "url": f.srv.URL + "/en/engineering/runbooks", "text_closed_reason": unsureReason,
	}, rb.Metadata)
	assert.Equal(t, []string{"Wiki.js"}, rb.Providers)

	assert.ElementsMatch(t, []string{
		wiki + " CONTAINS " + eng,
		eng + " CONTAINS " + runbooksFolder,
		wiki + " CONTAINS " + home,
		eng + " CONTAINS " + runbooks,
		runbooksFolder + " CONTAINS " + deploy,
		wiki + " CONTAINS " + fr,
		home + " REFERENCES " + runbooks,
		runbooks + " REFERENCES " + deploy,
	}, edges(res), "the link to the unpublished draft draws no edge")

	docs := map[string]string{}
	for _, d := range res.Documentation {
		docs[d.MRN] = d.Content
		assert.Equal(t, "Wiki.js", d.Source)
	}
	assert.Equal(t, "## Welcome\n\nRead the [runbooks](/en/engineering/runbooks) first.", docs[home], "HTML becomes Markdown and the script is dropped")
	assert.Equal(t, "# Runbooks\n\nSee [deploy](/en/engineering/runbooks/deploy).", docs[runbooks])
	assert.Len(t, docs, 4)
}

func TestDiscoverNeverReadsPrivateData(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, nil)
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	for _, trap := range []string{"@private.example", "secret salary", "private text", "Salary review", "trap stack"} {
		assert.NotContains(t, string(raw), trap)
	}
	for _, q := range f.queries {
		for _, never := range []string{"Email", "history", "comments", "version(", "users { list", "scriptCss"} {
			assert.NotContains(t, q, never, "discovery asked for %s", never)
		}
		if strings.Contains(q, "groups") {
			assert.NotContains(t, q, "users", "discovery asked who is in a group")
		}
	}
}

func TestDiscoverOptions(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, map[string]any{"include_unpublished": true, "include_private": true, "include_content": false, "include_links": false, "include_authors": false, "locales": []any{"en"}, "paths": []any{"engineering", "drafts", "private"}})
	assets := assetsByMRN(res)
	host := `"` + f.host() + `"`
	assert.Contains(t, assets, "mrn://asset/page/wikijs/"+host+".4")
	assert.Contains(t, assets, "mrn://asset/page/wikijs/"+host+".5")
	assert.NotContains(t, assets, "mrn://asset/page/wikijs/"+host+".1", "home is outside the paths")
	assert.NotContains(t, assets, "mrn://asset/page/wikijs/"+host+".6", "the French page is outside the locales")
	assert.Empty(t, res.Documentation)
	for _, e := range res.Lineage {
		assert.Equal(t, containsEdge, e.Type)
	}
	assert.NotContains(t, assets["mrn://asset/page/wikijs/"+host+".2"].Metadata, "author")
	for _, q := range f.queries {
		assert.NotContains(t, q, "content ")
		assert.NotContains(t, q, "authorName")
	}
}

func TestWikiNamedByHostWithoutManageSystem(t *testing.T) {
	f := newFake(t)
	f.titleForbidden = true
	res := discover(t, f, nil)
	assert.Equal(t, f.host(), *assetsByMRN(res)["mrn://asset/wiki/wikijs/"+f.host()].Name)
}

func TestDiscoverFailsOnAnyRefusal(t *testing.T) {
	f := newFake(t)
	f.failSingle = true
	_, err := (&Source{noSleep: true}).Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.True(t, forbidden(err))

	g := newFake(t)
	_, err = (&Source{noSleep: true}).Discover(context.Background(), pluginsdk.RawConfig{"url": g.srv.URL, "api_key": "wrong"})
	require.Error(t, err, "a key Wiki.js reads as the guest fails the run rather than cataloguing what guests see")
	assert.Contains(t, err.Error(), "did not accept the API key")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	for _, bad := range []pluginsdk.RawConfig{
		{"api_key": "k"},
		{"url": "ftp://wiki", "api_key": "k"},
		{"url": "https://wiki.example.com"},
		{"url": "https://wiki.example.com", "api_key": "k", "paths": []any{"a/../b"}},
		{"url": "https://wiki.example.com", "api_key": "k", "paths": []any{"has space"}},
		{"url": "https://wiki.example.com", "api_key": "k", "locales": []any{"english"}},
		{"url": "https://wiki.example.com", "api_key": "k", "tools": map[string]any{"write_paths": []any{"x.y"}}},
	} {
		_, err := s.Validate(bad)
		assert.Error(t, err, "%v", bad)
	}
	c, err := loadConfig(pluginsdk.RawConfig{"url": "https://Wiki.Example.com/", "api_key": " k ", "paths": []any{"/engineering/"}})
	require.NoError(t, err)
	assert.Equal(t, "https://wiki.example.com", c.URL)
	assert.Equal(t, []string{"engineering"}, c.Paths)
	assert.True(t, c.IncludeContent && c.IncludeLinks && c.IncludeAuthors)
	assert.False(t, c.IncludeUnpublished || c.IncludePrivate)
	assert.Equal(t, defaultMaxPages, c.MaxPages)
}

func TestUnderAny(t *testing.T) {
	assert.True(t, underAny("engineering", []string{"engineering"}))
	assert.True(t, underAny("engineering/runbooks", []string{"engineering"}))
	assert.False(t, underAny("engineering-old", []string{"engineering"}))
	assert.False(t, underAny("eng", []string{"engineering"}))
}

func TestHTMLToMarkdown(t *testing.T) {
	got := htmlToMarkdown(`<h1>Title</h1><p>Some <em>text</em> and <code>code</code>.</p><ol><li>one</li><li>two</li></ol><blockquote><p>quoted</p></blockquote><pre><code class="language-go">x := 1</code></pre><table><tr><th>a</th><th>b</th></tr><tr><td>1</td><td>2</td></tr></table><style>p{}</style>`)
	assert.Equal(t, strings.Join([]string{
		"# Title", "", "Some _text_ and `code`.", "", "1. one", "2. two", "", "> quoted", "", "```go", "x := 1", "```", "", "| a | b |", "| --- | --- |", "| 1 | 2 |",
	}, "\n"), got)
}

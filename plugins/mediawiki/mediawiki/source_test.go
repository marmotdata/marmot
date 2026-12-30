package mediawiki

import (
	"context"
	"slices"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const host = `"wiki.acme.test"`

func pageMRNFor(id string) string  { return "mrn://asset/page/mediawiki/" + host + "." + id }
func catMRNFor(slug string) string { return "mrn://asset/category/mediawiki/" + host + "." + slug }
func nsMRNFor(id string) string    { return "mrn://asset/namespace/mediawiki/" + host + "." + id }

const wikiMRN = "mrn://asset/wiki/mediawiki/wiki.acme.test"

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	r, err := f.source().Discover(context.Background(), f.config(extra))
	require.NoError(t, err)
	return r
}

func assetsByMRN(r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, l := range r.Lineage {
		out = append(out, l.Source+" "+l.Type+" "+l.Target)
	}
	return out
}

func TestDiscoverCataloguesTheWiki(t *testing.T) {
	f := newFake(t)
	f.extracts = true
	seedWiki(f)
	r := discover(t, f, map[string]any{"namespaces": []any{0, "12"}})

	assets := assetsByMRN(r)
	var mrns []string
	for _, a := range r.Assets {
		mrns = append(mrns, *a.MRN)
	}
	assert.Equal(t, []string{
		wikiMRN, nsMRNFor("0"), nsMRNFor("12"),
		catMRNFor("operations"), catMRNFor("pipelines"), catMRNFor("data-platform"),
		pageMRNFor("1"), pageMRNFor("2"), pageMRNFor("4"), pageMRNFor("5"),
	}, mrns, "redirects, user pages, talk pages and hidden categories are left out")

	w := assets[wikiMRN]
	assert.Equal(t, "Acme Wiki", *w.Name)
	assert.Equal(t, map[string]any{"wiki_id": "acmewiki", "generator": "MediaWiki 1.47.1", "main_page": "Main Page", "language": "en", "server": "http://wiki.acme.test", "url": "http://wiki.acme.test/wiki/Main_Page"}, w.Metadata)

	assert.Equal(t, "Main", *assets[nsMRNFor("0")].Name)
	assert.Equal(t, map[string]any{"namespace_id": 12, "content": false, "canonical_name": "Help"}, assets[nsMRNFor("12")].Metadata)

	pipelines := assets[catMRNFor("pipelines")]
	assert.Equal(t, "Pipelines that move data.", *pipelines.Description)
	assert.Equal(t, map[string]any{"category": "Pipelines", "has_page": true, "url": "http://wiki.acme.test/wiki/Kategorie:Pipelines"}, pipelines.Metadata)
	assert.Equal(t, false, assets[catMRNFor("operations")].Metadata["has_page"])
	assert.Nil(t, assets[catMRNFor("operations")].Description)

	runbooks := assets[pageMRNFor("2")]
	assert.Equal(t, "Top runbooks.", *runbooks.Description)
	assert.Equal(t, map[string]any{
		"page_id": int64(2), "title": "Runbooks", "namespace": "Main", "namespace_id": 0, "language": "en", "content_model": "wikitext",
		"categories": []string{"Operations"}, "protection": []string{"edit=sysop", "move=sysop"}, "aliases": []string{"Ops runbooks"},
		"last_edited_by": "Ada", "url": "http://wiki.acme.test/wiki/Runbooks",
	}, runbooks.Metadata)
	assert.Equal(t, "http://wiki.acme.test/wiki/Runbooks", runbooks.ExternalLinks[0].URL)

	orders := assets[pageMRNFor("4")]
	assert.Equal(t, []string{"Pipelines"}, orders.Metadata["categories"], "the hidden category is left out")
	assert.Equal(t, "Welcome to the Acme Wiki. Start at Orders.", *assets[pageMRNFor("1")].Description, "the extract's first paragraph")

	help := assets[pageMRNFor("5")]
	assert.NotContains(t, help.Metadata, "last_edited_by", "an anonymous editor's IP address is never recorded")
	assert.Nil(t, help.Description, "an empty extract gives no description")

	assert.ElementsMatch(t, []string{
		wikiMRN + " CONTAINS " + nsMRNFor("0"),
		wikiMRN + " CONTAINS " + nsMRNFor("12"),
		catMRNFor("data-platform") + " CONTAINS " + catMRNFor("pipelines"),
		nsMRNFor("0") + " CONTAINS " + pageMRNFor("1"),
		nsMRNFor("0") + " CONTAINS " + pageMRNFor("2"),
		nsMRNFor("0") + " CONTAINS " + pageMRNFor("4"),
		nsMRNFor("12") + " CONTAINS " + pageMRNFor("5"),
		catMRNFor("operations") + " CONTAINS " + pageMRNFor("2"),
		catMRNFor("pipelines") + " CONTAINS " + pageMRNFor("4"),
		pageMRNFor("1") + " REFERENCES " + pageMRNFor("4"),
		pageMRNFor("4") + " REFERENCES " + pageMRNFor("2"),
		pageMRNFor("4") + " REFERENCES " + pageMRNFor("5"),
		pageMRNFor("4") + " REFERENCES mrn://asset/repository/github/acme.orders",
		pageMRNFor("4") + ` REFERENCES mrn://asset/repository/gitlab/"gitlab.com".acme.data.loader`,
	}, edges(r))

	require.Len(t, r.Documentation, 4)
	assert.Equal(t, pageMRNFor("1"), r.Documentation[0].MRN)
	assert.Equal(t, "Welcome to the **Acme Wiki**. Start at [Orders](http://wiki.acme.test/wiki/Orders).", r.Documentation[0].Content)
	assert.Equal(t, provider, r.Documentation[0].Source)

	assert.NotEmpty(t, f.callsWith("plcontinue", "more"), "links continued over a second answer")
	assert.NotEmpty(t, f.callsWith("gapcontinue", "2"), "the generator continued to the next batch")
	for _, c := range f.callsWith("action", "query") {
		assert.Equal(t, "5", c.Get("maxlag"))
	}
}

func TestDiscoverWithoutTextExtractsUsesTheFirstParagraph(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	r := discover(t, f, map[string]any{"namespaces": []any{12}})
	help := assetsByMRN(r)[pageMRNFor("5")]
	require.NotNil(t, help.Description)
	assert.Equal(t, "How we write.", *help.Description)
	for _, c := range f.callsWith("generator", "allpages") {
		assert.NotContains(t, c.Get("prop"), "extracts")
	}
}

func TestDiscoverOptionsTurnOffLinksContentAndEditors(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	r := discover(t, f, map[string]any{"include_links": false, "include_content": false, "include_editors": false})
	assert.Empty(t, r.Documentation)
	for _, e := range edges(r) {
		assert.NotContains(t, e, "REFERENCES")
	}
	for _, a := range r.Assets {
		assert.NotContains(t, a.Metadata, "last_edited_by")
	}
	for _, c := range f.callsWith("generator", "allpages") {
		assert.NotContains(t, c.Get("prop"), "links")
	}
}

func TestDiscoverMaxPages(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	r := discover(t, f, map[string]any{"max_pages": 2, "include_links": false})
	var pages int
	for _, a := range r.Assets {
		if a.Type == pageType {
			pages++
		}
	}
	assert.Equal(t, 2, pages)
	reason := "The run stopped at 2 pages, the pipeline's max_pages. Raise it to read the rest."
	assert.Equal(t, []pluginsdk.NotRead{{Type: pageType, Reason: reason}, {Type: categoryType, Reason: reason}}, r.NotRead)
	assert.Empty(t, discover(t, f, nil).NotRead)
	assert.Contains(t, Meta().Features, "Unread Parts")
}

func TestAWikiWithoutPagesCountsAsUnread(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	// Namespace 0 has pages and namespace 4 has none, which looks as if they were deleted.
	require.False(t, slices.ContainsFunc(f.pages, func(p *fakePage) bool { return p.ns == 4 }))
	assert.Empty(t, discover(t, f, map[string]any{"namespaces": []any{0, 4}}).NotRead)

	f.pages = nil
	r := discover(t, f, map[string]any{"namespaces": []any{0, 4}})
	require.Len(t, r.NotRead, 2)
	assert.Equal(t, []string{pageType, categoryType}, []string{r.NotRead[0].Type, r.NotRead[1].Type})
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	f.extracts = true
	seedWiki(f)
	a, b := discover(t, f, nil), discover(t, f, nil)
	require.Equal(t, len(a.Assets), len(b.Assets))
	for i := range a.Assets {
		assert.Equal(t, a.Assets[i].Metadata, b.Assets[i].Metadata)
	}
	assert.Equal(t, edges(a), edges(b))
}

func TestDiscoverFailsOnARefusedRead(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	f.failWith["query"] = "readapidenied"
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "readapidenied")
}

func TestDiscoverFailsOnAMissingNamespace(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"namespaces": []any{100}}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "namespace 100 does not exist")
}

func TestDiscoverWaitsOutMaxlag(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	f.lagOnce = true
	discover(t, f, nil)
}

func TestDiscoverLogsInWithABotPassword(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	discover(t, f, map[string]any{"username": "Bot@marmot", "bot_password": fakeBotPassword})
	assert.Len(t, f.callsWith("action", "login"), 1)
	for _, c := range f.callsWith("generator", "allpages") {
		assert.Equal(t, "user", c.Get("assert"), "an authenticated read asserts its account, so a lost session fails instead of reading anonymously")
	}

	f.botPass = "something else entirely"
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"username": "Bot@marmot", "bot_password": fakeBotPassword}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Incorrect username or password")
}

func TestDiscoverSendsAnOAuthToken(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	f.oauthToken = "oauth-token"
	discover(t, f, map[string]any{"access_token": "oauth-token"})
	assert.Empty(t, f.callsWith("action", "login"))

	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"access_token": "wrong"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "assertuserfailed")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	ok := map[string]any{"url": "https://en.wikipedia.org/w/api.php"}
	_, err := s.Validate(ok)
	require.NoError(t, err)

	c, err := parseConfig(ok)
	require.NoError(t, err)
	assert.Equal(t, namespaceIDs{0}, c.Namespaces)
	assert.True(t, c.IncludeContent && c.IncludeLinks && c.IncludeEditors)
	assert.Equal(t, defaultMaxPages, c.MaxPages)
	assert.Equal(t, []string{"github.com"}, c.GitHubHosts)

	for name, cfg := range map[string]map[string]any{
		"no url":             {},
		"not api.php":        {"url": "https://en.wikipedia.org/wiki/Main_Page"},
		"ftp":                {"url": "ftp://wiki.example.com/api.php"},
		"user namespace":     {"url": "https://w.example.com/api.php", "namespaces": []any{2}},
		"user talk":          {"url": "https://w.example.com/api.php", "namespaces": []any{"3"}},
		"special":            {"url": "https://w.example.com/api.php", "namespaces": []any{-1}},
		"category ns":        {"url": "https://w.example.com/api.php", "namespaces": []any{14}},
		"not a number":       {"url": "https://w.example.com/api.php", "namespaces": []any{"main"}},
		"password only":      {"url": "https://w.example.com/api.php", "bot_password": "x"},
		"username only":      {"url": "https://w.example.com/api.php", "username": "Bot@marmot"},
		"both credentials":   {"url": "https://w.example.com/api.php", "username": "Bot@marmot", "bot_password": "x", "access_token": "y"},
		"tools user ns":      {"url": "https://w.example.com/api.php", "tools": map[string]any{"namespaces": []any{2}}},
		"tools bad category": {"url": "https://w.example.com/api.php", "tools": map[string]any{"categories": []any{"a|b"}}},
	} {
		_, err := s.Validate(cfg)
		assert.Error(t, err, name)
	}
}

func TestMetaAndSchemas(t *testing.T) {
	m := Meta()
	assert.Equal(t, "mediawiki", m.ID)
	assert.NotEmpty(t, m.MarmotVersion)
	assert.Len(t, m.AssetSchemas, 4)
}

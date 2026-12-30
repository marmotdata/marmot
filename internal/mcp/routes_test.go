package mcp

import (
	"io/fs"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/consolepages"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
)

// consolePages matches the path of every page in the console's routes folder, one expression per page.
func consolePages(t *testing.T) []*regexp.Regexp {
	t.Helper()
	root := filepath.Join("..", "..", "web", "marmot", "src", "routes")
	var pages []*regexp.Regexp
	require.NoError(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || (d.Name() != "+page.svelte" && d.Name() != "+page.ts") {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		expr := "^"
		for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
			switch {
			case seg == "." || strings.HasPrefix(seg, "("):
			case strings.HasPrefix(seg, "[["):
				expr += "(/[^/]+)?"
			case strings.HasPrefix(seg, "["):
				expr += "/[^/]+"
			default:
				expr += "/" + regexp.QuoteMeta(seg)
			}
		}
		pages = append(pages, regexp.MustCompile(expr+"/?$"))
		return nil
	}))
	require.NotEmpty(t, pages)
	return pages
}

func TestLinksOpenConsolePages(t *testing.T) {
	const root = "https://m.example"
	tc := activityContext(stubPrincipal{})
	pages := consolePages(t)
	table := &asset.Asset{ID: "a1", Name: strPtr("orders"), Type: "Table", Providers: []string{"PostgreSQL"}, MRN: strPtr("mrn://asset/table/postgresql/shop/public.orders")}
	for name, link := range map[string]string{
		"asset":                     assetURL(root, table),
		"asset without an MRN":      assetURL(root, &asset.Asset{ID: "a2", Name: strPtr("a/b c"), Type: "Table", Providers: []string{"PostgreSQL"}}),
		"knowledge entry":           entryURL(root, "k1"),
		"term":                      termURL(root, "t1"),
		"data product":              productURL(root, "p1"),
		"team":                      teamURL(root, "t1"),
		"knowledge needing care":    tc.pageURL(attentionPath(AttentionItem{Kind: "knowledge", AssetID: "k1"})),
		"pipeline needing care":     tc.pageURL(attentionPath(AttentionItem{Kind: "pipeline", ScheduleID: "s1"})),
		"pipeline of a run":         tc.pageURL(pluginRunRow(&plugin.Run{Owner: "schedule:s1"}).path),
		"pipeline of a job":         tc.pageURL(jobRunRow(&runs.JobRun{ID: "j1", ScheduleID: strPtr("s1")}).path),
		"job of a deleted pipeline": tc.pageURL(jobRunRow(&runs.JobRun{ID: "j1"}).path),
		"all pipelines":             tc.pageURL(consolepages.Pipelines),
		"query":                     tc.queryPageURL("shop", "SELECT 1"),
	} {
		u, err := url.Parse(link)
		require.NoError(t, err, name)
		found := false
		for _, p := range pages {
			found = found || p.MatchString(u.EscapedPath())
		}
		assert.NotEmpty(t, link, name)
		assert.True(t, found, "%s links to %s, which is no page of the console", name, link)
	}
}

// A build whose console has pipelines on another page links there from every answer.
func TestPipelineLinksFollowThePageOfTheBuild(t *testing.T) {
	usual := consolepages.Pipelines
	t.Cleanup(func() { consolepages.Pipelines = usual })
	consolepages.Pipelines = "/flows"
	assert.Equal(t, "/flows/s%201", attentionPath(AttentionItem{Kind: "pipeline", ScheduleID: "s 1"}))
	assert.Equal(t, "/flows/s1", pluginRunRow(&plugin.Run{Owner: "schedule:s1"}).path)
	assert.Equal(t, "/flows", jobRunRow(&runs.JobRun{ID: "j1"}).path)
}

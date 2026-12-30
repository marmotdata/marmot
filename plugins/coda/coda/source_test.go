package coda

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	sort.Strings(out)
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	f.exportPolls = 2
	res := discover(t, f, pluginsdk.RawConfig{"token": testToken, "tags": []string{"coda"}})
	assets := byMRN(res)

	const (
		ws       = "mrn://asset/workspace/coda/ws-acme1"
		folder   = "mrn://asset/folder/coda/fl-ops1"
		docA     = "mrn://asset/doc/coda/doca1"
		docB     = "mrn://asset/doc/coda/docb2"
		welcome  = "mrn://asset/page/coda/doca1.canvas-welcome"
		onboard  = "mrn://asset/page/coda/doca1.canvas-onboard"
		embed    = "mrn://asset/page/coda/doca1.canvas-embed"
		pipe     = "mrn://asset/page/coda/docb2.canvas-pipe"
		teams    = "mrn://asset/table/coda/doca1.grid-teams"
		projects = "mrn://asset/table/coda/doca1.grid-projects"
		active   = "mrn://asset/view/coda/doca1.table-active"
		deals    = "mrn://asset/table/coda/docb2.grid-deals"
	)
	var names []string
	for m := range assets {
		names = append(names, m)
	}
	assert.ElementsMatch(t, []string{ws, folder, docA, docB, welcome, onboard, embed, pipe, teams, projects, active, deals}, names)

	assert.ElementsMatch(t, []string{
		docA + " -CONTAINS-> " + active,
		docA + " -CONTAINS-> " + embed,
		docA + " -CONTAINS-> " + projects,
		docA + " -CONTAINS-> " + teams,
		docA + " -CONTAINS-> " + welcome,
		docB + " -CONTAINS-> " + deals,
		docB + " -CONTAINS-> " + pipe,
		folder + " -CONTAINS-> " + docA,
		welcome + " -CONTAINS-> " + onboard,
		ws + " -CONTAINS-> " + docB,
		ws + " -CONTAINS-> " + folder,
		deals + " -REFERENCES-> " + projects,
		projects + " -REFERENCES-> " + teams,
		teams + " -DEPENDS_ON-> " + active,
	}, edges(res))

	d := assets[docA]
	assert.Equal(t, "Team handbook", *d.Name)
	assert.Equal(t, map[string]any{
		"doc_id": "docA1", "owner": "Grace Hopper", "workspace": "Acme", "workspace_id": "ws-Acme1", "folder": "Operations", "folder_id": "fl-Ops1",
		"url": "https://coda.io/d/_ddocA1", "created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-02-03T04:05:06Z",
	}, d.Metadata)
	assert.Equal(t, []string{"coda"}, d.Tags)

	w := assets[welcome]
	assert.Equal(t, "Start here", *w.Description)
	assert.Equal(t, false, w.Metadata["hidden"])
	o := assets[onboard]
	assert.Equal(t, "canvas-Welcome", o.Metadata["parent_page_id"])
	assert.Equal(t, true, o.Metadata["hidden"])

	p := assets[projects]
	assert.Equal(t, "Name", p.Metadata["display_column"])
	assert.Equal(t, "card", p.Metadata["layout"])
	assert.Equal(t, "Welcome", p.Metadata["page"])
	assert.Equal(t, []string{"docA1/grid-Teams"}, p.Metadata["linked_tables"])
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(p.Schema["columns"]), &cols))
	require.Len(t, cols, 6)
	assert.Equal(t, map[string]any{"column_name": "Name", "data_type": "text", "is_nullable": true, "column_id": "c-PName", "calculated": false, "display_column": true}, cols[0])
	assert.Equal(t, []any{"Planned", "Active"}, cols[1]["options"])
	assert.Equal(t, "Teams", cols[2]["linked_table"])
	assert.Equal(t, "docA1/grid-Teams", cols[2]["linked_table_id"])
	assert.Equal(t, true, cols[3]["is_pii"])
	assert.Equal(t, true, cols[4]["calculated"])

	assert.Equal(t, []string{"docA1/grid-Projects", "docZ9/grid-Gone"}, assets[deals].Metadata["linked_tables"], "an unresolved lookup is kept as metadata without an edge")

	v := assets[active]
	assert.Equal(t, map[string]any{"view_id": "table-Active", "doc_id": "docA1", "doc": "Team handbook", "filtered": true, "page": "Onboarding", "page_id": "canvas-Onboard", "layout": "default", "url": "https://coda.io/d/_ddocA1#_tutable-Active", "table_id": "grid-Teams", "table": "Teams"}, v.Metadata)

	docs := map[string]string{}
	for _, doc := range res.Documentation {
		docs[doc.MRN] = doc.Content
		assert.Equal(t, "Coda", doc.Source)
	}
	assert.Equal(t, map[string]string{
		welcome: "# Welcome\n\nAsk Ada or write to [email removed].\n",
		onboard: "Read the handbook first.\n",
		pipe:    "Deals move left to right.\n",
	}, docs, "the embed page has no text, and email addresses are removed")

	assert.Equal(t, []pluginsdk.Statistic{
		{AssetMRN: welcome, MetricName: "marmot.text.open", Value: 1},
		{AssetMRN: onboard, MetricName: "marmot.text.open", Value: 1},
		{AssetMRN: teams, MetricName: "row_count", Value: 4},
		{AssetMRN: projects, MetricName: "row_count", Value: 8},
		{AssetMRN: pipe, MetricName: "marmot.text.open", Value: 1},
	}, res.Statistics)

	raw, err := json.Marshal(res)
	require.NoError(t, err)
	for _, trap := range []string{"owner-trap", "author-trap", "Author Trap", "E2E-TRAP-FORMULA", "User()", "row-trap", "ada-trap", "help-trap", "paula-trap", "org-1"} {
		assert.NotContains(t, string(raw), trap)
	}
	for _, path := range f.paths() {
		assert.NotContains(t, path, "/rows", "discovery never reads rows")
		assert.NotContains(t, path, "/comments")
		assert.NotContains(t, path, "/acl/settings")
	}
}

func TestDiscoverIdempotent(t *testing.T) {
	f := newFake(t)
	cfg := pluginsdk.RawConfig{"token": testToken}
	a := discover(t, f, cfg)
	b := discover(t, f, cfg)
	strip := func(r *pluginsdk.DiscoveryResult) string {
		for i := range r.Assets {
			r.Assets[i].Sources = nil
		}
		raw, _ := json.Marshal(r)
		return string(raw)
	}
	assert.Equal(t, strip(a), strip(b))
}

func TestDiscoverScope(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, pluginsdk.RawConfig{"token": testToken, "docs": []string{"docB2"}, "include_content": false, "include_views": false})
	var types []string
	for _, a := range res.Assets {
		types = append(types, a.Type+":"+*a.Name)
	}
	assert.ElementsMatch(t, []string{"Workspace:Acme", "Doc:Sales tracker", "Page:Pipeline", "Table:Deals"}, types)
	assert.Empty(t, res.Documentation)
	assert.Empty(t, edgesOfType(res, referencesEdge), "Projects is not catalogued in this run, so the lookup draws no edge")
	for _, p := range f.paths() {
		assert.NotContains(t, p, "/export", "no page is exported when content is off")
		assert.NotEqual(t, "GET /apis/v1/docs", p, "a docs list reads each doc instead of listing")
	}

	f2 := newFake(t)
	res = discover(t, f2, pluginsdk.RawConfig{"token": testToken, "workspaces": []string{"ws-Other"}})
	assert.Empty(t, res.Assets)
	assert.Contains(t, f2.paths(), "GET /apis/v1/docs")
}

func edgesOfType(res *pluginsdk.DiscoveryResult, typ string) []pluginsdk.LineageEdge {
	var out []pluginsdk.LineageEdge
	for _, e := range res.Lineage {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for name, setup := range map[string]func(f *fake){
		"columns":  func(f *fake) { f.fail["GET /apis/v1/docs/docA1/tables/grid-Teams/columns"] = http.StatusForbidden },
		"pages":    func(f *fake) { f.fail["GET /apis/v1/docs/docB2/pages"] = http.StatusInternalServerError },
		"export":   func(f *fake) { f.fail["POST /apis/v1/docs/docA1/pages/canvas-Onboard/export"] = http.StatusForbidden },
		"view":     func(f *fake) { f.fail["GET /apis/v1/docs/docA1/tables/table-Active"] = http.StatusNotFound },
		"listing":  func(f *fake) { f.fail["GET /apis/v1/docs"] = http.StatusUnauthorized },
		"no token": func(f *fake) {},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			setup(f)
			cfg := pluginsdk.RawConfig{"token": testToken}
			if name == "no token" {
				cfg = pluginsdk.RawConfig{"token": "wrong"}
			}
			_, err := f.source().Discover(context.Background(), cfg)
			require.Error(t, err)
			if name == "export" {
				assert.Contains(t, err.Error(), "include_content")
			}
		})
	}

	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken, "docs": []string{"docMissing"}})
	require.ErrorContains(t, err, "not one the Coda token can reach")
}

func TestDiscoverExportFailedOrTruncated(t *testing.T) {
	f := newFake(t)
	f.texts["docB2/canvas-Pipe"] = strings.Repeat("é", maxDocBytes)
	res := discover(t, f, pluginsdk.RawConfig{"token": testToken, "docs": []string{"docB2"}})
	require.Len(t, res.Documentation, 1)
	assert.LessOrEqual(t, len(res.Documentation[0].Content), maxDocBytes+1)
	assert.True(t, strings.HasPrefix(res.Documentation[0].Content, "éé"))
}

func TestDiscoverPaging(t *testing.T) {
	f := newFake(t)
	f.pageSize = 1
	res := discover(t, f, pluginsdk.RawConfig{"token": testToken})
	assert.Len(t, res.Assets, 12)
}

func TestConfigValidation(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"token": testToken, "docs": []string{"docA1"}, "tools": map[string]any{"docs": []string{"docA1"}}})
	require.NoError(t, err)
	for name, cfg := range map[string]pluginsdk.RawConfig{
		"no token":      {},
		"bad doc":       {"token": testToken, "docs": []string{"a/b"}},
		"bad workspace": {"token": testToken, "workspaces": []string{"ws 1"}},
		"bad tool doc":  {"token": testToken, "tools": map[string]any{"docs": []string{"../x"}}},
	} {
		_, err := s.Validate(cfg)
		assert.Error(t, err, name)
	}
	c, err := loadConfig(pluginsdk.RawConfig{"token": testToken})
	require.NoError(t, err)
	assert.True(t, c.IncludeContent)
	assert.True(t, c.IncludeViews)
	assert.False(t, c.EnablePreview)
	c, err = loadConfig(pluginsdk.RawConfig{"token": testToken, "include_content": false, "include_views": false})
	require.NoError(t, err)
	assert.False(t, c.IncludeContent)
	assert.False(t, c.IncludeViews)
}

func TestCleanText(t *testing.T) {
	assert.Equal(t, "See [Bob] at [email removed] and Ann.\n", cleanText("See [Bob] at mailto:bob@x.example and [Ann](mailto:ann@y.example).\r\n"))
	assert.Equal(t, "plain\n", cleanText("plain\x07"))
}

func TestDocOfHref(t *testing.T) {
	assert.Equal(t, "docZ9", docOfHref("https://coda.io/apis/v1/docs/docZ9/tables/grid-x", "docA1"))
	assert.Equal(t, "docA1", docOfHref("", "docA1"))
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, "coda", m.ID)
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	assert.Len(t, m.AssetSchemas, 6)
}

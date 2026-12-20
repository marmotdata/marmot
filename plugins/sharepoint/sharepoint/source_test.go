package sharepoint

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func byMRN(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	return out
}

const (
	siteMRN     = "mrn://asset/site/sharepoint/" + testSite
	libraryMRN  = "mrn://asset/library/sharepoint/b!financedocs01"
	folderMRN   = "mrn://asset/folder/sharepoint/b!financedocs01.01folder0001"
	readmeMRN   = "mrn://asset/file/sharepoint/b!financedocs01.01file000001"
	docxMRN     = "mrn://asset/file/sharepoint/b!financedocs01.01file000002"
	listMRN     = "mrn://asset/list/sharepoint/" + testList
	pageMRN     = "mrn://asset/page/sharepoint/" + testPage
	teamMRN     = "mrn://asset/team/microsoft-teams/" + testTeam
	channelMRN  = "mrn://asset/channel/microsoft-teams/" + testChannel
	teamSiteMRN = "mrn://asset/site/sharepoint/" + testTeamSit
)

func TestDiscoverCataloguesSitesAndTeams(t *testing.T) {
	f := newFake(t)
	f.tenant()
	result, err := f.source().Discover(context.Background(), tenantConfig(nil))
	require.NoError(t, err)
	assets := byMRN(result)
	assert.Len(t, result.Assets, 12)

	site := assets[siteMRN]
	assert.Equal(t, "Finance", *site.Name)
	assert.Equal(t, "Finance team site", *site.Description)
	assert.Equal(t, map[string]any{
		"site_id": testSite, "hostname": "contoso.sharepoint.com", "name": "Finance", "group_id": testGroup,
		"owners": []string{"Ana Lopez", "ben@contoso.com"}, "url": "https://contoso.sharepoint.com/sites/Finance",
	}, site.Metadata, "no drifting lastModifiedDateTime")
	assert.Equal(t, []string{"m365"}, site.Tags)
	assert.Equal(t, "Open in SharePoint", site.ExternalLinks[0].Name)

	lib := assets[libraryMRN]
	assert.Equal(t, "Documents", *lib.Name)
	assert.NotContains(t, lib.Metadata, "quota")
	assert.Equal(t, []string{"Ana Lopez", "ben@contoso.com"}, lib.Metadata["owners"])

	readme := assets[readmeMRN]
	assert.Equal(t, map[string]any{
		"drive_id": testDrive, "item_id": "01FILE000001", "path": "/README.md", "mime_type": "text/markdown", "file_type": "Document",
		"author": "Ana Lopez", "modified_by": "Ben Ode", "created_at": "2026-01-04T08:00:00Z", "modified_at": "2026-02-01T09:30:00Z",
		"owners": []string{"Ana Lopez"}, "url": "https://contoso.sharepoint.com/sites/Finance/Shared%20Documents/README.md",
	}, readme.Metadata, "no size")
	assert.Equal(t, "/Reports/q4-summary.docx", assets[docxMRN].Metadata["path"])
	assert.Equal(t, "Document", assets[docxMRN].Metadata["file_type"])
	assert.Equal(t, "/Reports", assets[folderMRN].Metadata["path"])

	lst := assets[listMRN]
	assert.Equal(t, 5, lst.Metadata["column_count"])
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(lst.Schema["columns"]), &cols))
	require.Len(t, cols, 5, "the hidden column is left out")
	assert.Equal(t, "Owner", cols[1]["column_name"])
	assert.Equal(t, "USER", cols[1]["data_type"])
	assert.Equal(t, "Who answers questions", cols[1]["comment"])
	assert.Equal(t, false, cols[0]["is_nullable"])
	assert.Equal(t, "CHOICE", cols[2]["data_type"])
	assert.Equal(t, true, cols[4]["read_only"])

	page := assets[pageMRN]
	assert.Equal(t, "Data glossary", *page.Name)
	assert.Equal(t, "article", page.Metadata["page_layout"])
	require.Len(t, result.Documentation, 1)
	assert.Equal(t, pageMRN, result.Documentation[0].MRN)
	assert.Equal(t, "## Revenue\n\nMoney from orders, see [the model](https://contoso.example/rev).\n\n- One\n- Two", result.Documentation[0].Content)

	team := assets[teamMRN]
	assert.Equal(t, map[string]any{"team_id": testTeam, "visibility": "private", "site_id": testTeamSit, "owners": []string{"Chen Wu"}, "url": "https://teams.microsoft.com/l/team/x"}, team.Metadata)
	assert.Equal(t, []string{"Microsoft Teams"}, team.Providers)
	ch := assets[channelMRN]
	assert.Equal(t, "General", *ch.Name)
	assert.Equal(t, "standard", ch.Metadata["membership_type"])
	assert.Equal(t, "Data Platform", ch.Metadata["team"])
	assert.Equal(t, "private", assets["mrn://asset/channel/microsoft-teams/19:ffeeddccbbaa@thread.tacv2"].Metadata["membership_type"])
	assert.Equal(t, []string{"Chen Wu"}, assets[teamSiteMRN].Metadata["owners"])

	assert.ElementsMatch(t, []string{
		siteMRN + " CONTAINS " + libraryMRN,
		libraryMRN + " CONTAINS " + folderMRN,
		libraryMRN + " CONTAINS " + readmeMRN,
		folderMRN + " CONTAINS " + docxMRN,
		siteMRN + " CONTAINS " + listMRN,
		siteMRN + " CONTAINS " + pageMRN,
		teamSiteMRN + " CONTAINS mrn://asset/library/sharepoint/b!platformdocs01",
		teamMRN + " CONTAINS " + teamSiteMRN,
		teamMRN + " CONTAINS " + channelMRN,
		teamMRN + " CONTAINS mrn://asset/channel/microsoft-teams/19:ffeeddccbbaa@thread.tacv2",
	}, edges(result))
	assert.Equal(t, 1, f.tokens, "the token is cached for the run")
	assert.True(t, f.saw("GET /drives/"+testDrive+"/items/root/children?$top=200&$skiptoken=p2"), "next links are followed")
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	f.tenant()
	run := func() *pluginsdk.DiscoveryResult {
		r, err := f.source().Discover(context.Background(), tenantConfig(nil))
		require.NoError(t, err)
		// LastSyncAt is the run's own time; everything else must be the same.
		for i := range r.Assets {
			for j := range r.Assets[i].Sources {
				r.Assets[i].Sources[j].LastSyncAt = time.Time{}
			}
		}
		return r
	}
	assert.Equal(t, run(), run())
}

func TestDiscoverOptionsLeaveThingsOut(t *testing.T) {
	f := newFake(t)
	f.tenant()
	result, err := f.source().Discover(context.Background(), tenantConfig(map[string]any{
		"include_files": false, "include_lists": false, "include_pages": false, "include_team_sites": false, "include_owners": false,
	}))
	require.NoError(t, err)
	types := map[string]int{}
	for _, a := range result.Assets {
		types[a.Type]++
		assert.NotContains(t, a.Metadata, "owners", *a.MRN)
	}
	assert.Equal(t, map[string]int{"Site": 1, "Library": 1, "Team": 1, "Channel": 2}, types)
	assert.Empty(t, result.Documentation)
	assert.False(t, f.saw("GET /groups/"+testGroup+"/owners"))
}

func TestDiscoverWithoutPageContent(t *testing.T) {
	f := newFake(t)
	f.tenant()
	result, err := f.source().Discover(context.Background(), tenantConfig(map[string]any{"include_page_content": false}))
	require.NoError(t, err)
	assert.Empty(t, result.Documentation)
	assert.Contains(t, byMRN(result), pageMRN)
}

func TestDiscoverStopsAtMaxFiles(t *testing.T) {
	f := newFake(t)
	f.tenant()
	result, err := f.source().Discover(context.Background(), tenantConfig(map[string]any{"max_files": 1}))
	require.NoError(t, err)
	assets := byMRN(result)
	assert.Contains(t, assets, folderMRN)
	assert.NotContains(t, assets, readmeMRN)
	assert.NotContains(t, assets, docxMRN)
}

func TestDiscoverFailsOnAPartialRead(t *testing.T) {
	for _, route := range []string{
		"GET /sites/" + testSite + "/lists/" + testList + "/columns",
		"GET /drives/" + testDrive + "/items/01FOLDER0001/children?$top=200",
		"GET /sites/" + testSite + "/pages/" + testPage + "/microsoft.graph.sitePage?$expand=canvasLayout",
		"GET /groups/" + testGroup + "/owners",
		"GET /teams/" + testTeam + "/channels",
	} {
		t.Run(route, func(t *testing.T) {
			f := newFake(t)
			f.tenant()
			f.on(route, 403, `{"error":{"code":"accessDenied","message":"Either scp or roles claim need to be present in the token."}}`)
			_, err := f.source().Discover(context.Background(), tenantConfig(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403 accessDenied")
		})
	}
}

func TestDiscoverRetriesThrottling(t *testing.T) {
	f := newFake(t)
	f.tenant()
	f.on("GET /teams/"+testTeam, 429, `{"error":{"code":"TooManyRequests"}}`)
	s := f.source()
	config, err := parseConfig(tenantConfig(nil))
	require.NoError(t, err)
	c, err := newClient(context.Background(), config, s, "test")
	require.NoError(t, err)
	var waits int
	c.sleep = func(context.Context, time.Duration) error { waits++; return nil }
	_, err = c.do(context.Background(), "GET", "/teams/"+testTeam, nil, nil)
	require.Error(t, err)
	assert.Equal(t, maxRetries, waits)
}

func TestNextLinkMustStayOnGraph(t *testing.T) {
	f := newFake(t)
	f.tenant()
	f.on("GET /sites/"+testSite+"/lists", 200, `{"value": [], "@odata.nextLink": "https://evil.example/v1.0/sites/x/lists?$skiptoken=1"}`)
	_, err := f.source().Discover(context.Background(), tenantConfig(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "outside")
}

func TestOtherDrivesAreOneDrive(t *testing.T) {
	f := newFake(t)
	f.on("GET /drives/b!OneDriveAna", 200, `{"id": "b!OneDriveAna", "name": "OneDrive", "driveType": "business", "webUrl": "https://contoso-my.sharepoint.com/personal/ana", "owner": {"user": {"displayName": "Ana Lopez"}}}`)
	f.on("GET /drives/b!OneDriveAna/items/root/children?$top=200", 200, `{"value": [{"id": "01ANA0000001", "name": "notes.md", "file": {"mimeType": "text/markdown"}}]}`)
	result, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"drives": []any{"b!OneDriveAna"}}))
	require.NoError(t, err)
	assets := byMRN(result)
	lib := assets["mrn://asset/library/onedrive/b!onedriveana"]
	assert.Equal(t, []string{"Ana Lopez"}, lib.Metadata["owners"])
	assert.Contains(t, assets, "mrn://asset/file/onedrive/b!onedriveana.01ana0000001")
}

func TestUnsafeIDsFailTheRun(t *testing.T) {
	f := newFake(t)
	f.tenant()
	f.on("GET /drives/"+testDrive+"/items/root/children?$top=200", 200, `{"value": [{"id": "../../users", "name": "x", "file": {}}]}`)
	_, err := f.source().Discover(context.Background(), tenantConfig(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not one")
}

func TestConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		config pluginsdk.RawConfig
		want   string
	}{
		"no app":             {pluginsdk.RawConfig{"sites": []any{testSite}}, "set tenant_id and client_id"},
		"bad client":         {pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": "nope", "client_secret": "x"}, "client_id must be"},
		"bad site":           {secretConfig(map[string]any{"sites": []any{"http://contoso.sharepoint.com/sites/x"}}), "neither an https site URL"},
		"bad team":           {secretConfig(map[string]any{"teams": []any{"finance"}}), "not a team ID"},
		"bad drive":          {secretConfig(map[string]any{"drives": []any{"a/b"}}), "not a drive ID"},
		"bad tools library":  {secretConfig(map[string]any{"tools": map[string]any{"libraries": []any{"../x"}}}), "not a drive ID"},
		"max files too high": {secretConfig(map[string]any{"max_files": 999999}), "max"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := (&Source{}).Validate(tc.config)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}

	config, err := parseConfig(secretConfig(nil))
	require.NoError(t, err)
	assert.True(t, config.IncludeFiles && config.IncludeLists && config.IncludePages && config.IncludePageContent && config.IncludeTeamSites && config.IncludeOwners)
	assert.Equal(t, defaultMaxFiles, config.MaxFiles)

	_, err = (&Source{}).Discover(context.Background(), secretConfig(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "at least one site")
}

func TestSignIn(t *testing.T) {
	out, err := (&Source{}).Validate(pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient})
	require.NoError(t, err)
	assert.Equal(t, "api://AzureADTokenExchange", out["audience"], "Marmot's identity through a federated credential")

	_, err = (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn-1", "sites": []any{testSite}})
	require.ErrorIs(t, err, errConnectionNotExchanged)

	f := newFake(t)
	f.tenant()
	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"access_token": testToken, "connection": "conn-1", "teams": []any{testTeam}, "include_team_sites": false})
	require.NoError(t, err)
	assert.Zero(t, f.tokens, "a token Marmot set is used as it is")

	f2 := newFake(t)
	_, err = f2.source().Discover(context.Background(), secretConfig(map[string]any{"client_secret": "wrong", "teams": []any{testTeam}}))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "wrong", "the sign-in error never echoes the request")
	assert.Contains(t, err.Error(), "invalid_client")
}

func TestSiteRef(t *testing.T) {
	for in, want := range map[string]string{
		"https://contoso.sharepoint.com/sites/Finance":        "/sites/contoso.sharepoint.com:/sites/Finance",
		"https://Contoso.sharepoint.com/sites/Finance/":       "/sites/contoso.sharepoint.com:/sites/Finance",
		"https://contoso.sharepoint.com/sites/Sales%20Ops":    "/sites/contoso.sharepoint.com:/sites/Sales%20Ops",
		"https://contoso.sharepoint.com":                      "/sites/contoso.sharepoint.com",
		testSite:                                              "/sites/" + testSite,
		"https://contoso.sharepoint.com/sites/../../me/drive": "",
		"https://user@contoso.sharepoint.com/sites/x":         "",
		"https://contoso.sharepoint.com/sites/x?a=b":          "",
		"https://contoso.sharepoint.com:8443/sites/x":         "",
		"contoso":                                             "",
	} {
		got, err := siteRef(in)
		if want == "" {
			assert.Error(t, err, in)
			continue
		}
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
}

func TestHTMLToText(t *testing.T) {
	for in, want := range map[string]string{
		"<p>Hello <b>world</b></p><p>Second</p>":                       "Hello world\n\nSecond",
		"<h1>Title</h1>text<br>more":                                   "# Title\n\ntext\nmore",
		"<ol><li>a</li><li>b</li></ol>":                                "- a\n- b",
		`<a href="javascript:alert(1)">click</a>`:                       "click",
		`<a href="https://x.example/a">https://x.example/a</a>`:         "https://x.example/a",
		"<script>steal()</script><style>p{}</style>kept":               "kept",
		"&lt;at&gt;everyone&lt;/at&gt; &amp; more":                     "<at>everyone</at> & more",
		"<div>  spaced\n\n   out  </div>":                              "spaced out",
		"<p>a</p><p></p><p></p><p>b</p>":                               "a\n\nb",
		"<table><tr><td>x</td><td>y</td></tr></table>":                 "x y",
		"line\u0007bell":                                               "linebell",
	} {
		assert.Equal(t, want, htmlToText(in), in)
	}
}

func TestColumnTypes(t *testing.T) {
	var cols []column
	require.NoError(t, json.Unmarshal([]byte(`[{"type":"boolean"},{"currency":{}},{"hyperlinkOrPicture":{}},{"calculated":{}},{}]`), &cols))
	var got []string
	for i := range cols {
		got = append(got, cols[i].dataType())
	}
	assert.Equal(t, []string{"BOOLEAN", "CURRENCY", "URL", "CALCULATED", "UNKNOWN"}, got)
}

func TestMetaDeclaresEverything(t *testing.T) {
	m := Meta()
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	assert.Equal(t, "knowledge", m.Category)
	assert.Len(t, m.AssetSchemas, 8)
	var fields []string
	for _, f := range m.ConfigSpec {
		fields = append(fields, f.Name)
	}
	assert.Contains(t, strings.Join(fields, ","), "connection")
}

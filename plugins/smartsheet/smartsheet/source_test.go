package smartsheet

import (
	"context"
	"encoding/json"
	"sort"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func base() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"token": testToken, "zone": "test"}
}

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

func mrnOf(kind, id string) string {
	return "mrn://asset/" + kind + "/smartsheet@test/" + id
}

func TestValidate(t *testing.T) {
	s := &Source{}
	for name, cfg := range map[string]pluginsdk.RawConfig{
		"minimal":    {"token": testToken},
		"region":     {"token": testToken, "region": "eu"},
		"workspaces": {"token": testToken, "workspaces": []string{"1001"}, "tools": map[string]any{"sheets": []string{"3001"}}},
		"connection": {"connection": "conn-1"},
	} {
		_, err := s.Validate(cfg)
		assert.NoError(t, err, name)
	}
	for name, cfg := range map[string]pluginsdk.RawConfig{
		"bad region":    {"token": testToken, "region": "jp"},
		"bad workspace": {"token": testToken, "workspaces": []string{"ops"}},
		"bad sheet":     {"token": testToken, "tools": map[string]any{"sheets": []string{"0"}}},
	} {
		_, err := s.Validate(cfg)
		assert.Error(t, err, name)
	}
	c, err := loadConfig(pluginsdk.RawConfig{"token": testToken})
	require.NoError(t, err)
	assert.Equal(t, "us", c.Region)
	assert.True(t, c.IncludeReports)
	assert.True(t, c.IncludeDashboards)
	assert.False(t, c.EnablePreview)
	c, err = loadConfig(pluginsdk.RawConfig{"token": testToken, "include_reports": false})
	require.NoError(t, err)
	assert.False(t, c.IncludeReports)
}

func TestCredential(t *testing.T) {
	_, err := (&Config{Connection: "c"}).credential()
	assert.ErrorIs(t, err, errConnectionNotExchanged)
	_, err = (&Config{}).credential()
	assert.Error(t, err)
}

func TestRegionPicksTheAPIAddress(t *testing.T) {
	c, err := loadConfig(pluginsdk.RawConfig{"token": testToken, "region": "au"})
	require.NoError(t, err)
	cl, err := (&Source{}).newAPIClient(context.Background(), c, "test")
	require.NoError(t, err)
	assert.Equal(t, "https://api.smartsheet.au/2.0", cl.base)
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, base())
	assets := byMRN(res)
	require.Equal(t, 10, len(assets), "2 workspaces, 2 folders, 4 sheets, a report and a dashboard")

	ops := assets[mrnOf("workspace", "1001")]
	assert.Equal(t, "Operations", *ops.Name)
	assert.Equal(t, map[string]any{"workspace_id": "1001", "access_level": "OWNER", "url": "https://app.smartsheet.com/workspaces/w1001"}, ops.Metadata)

	archive := assets[mrnOf("folder", "2002")]
	assert.Equal(t, map[string]any{"folder_id": "2002", "parent_folder_id": "2001", "workspace_id": "1001", "workspace": "Operations", "url": "https://app.smartsheet.com/folders/x2002"}, archive.Metadata)

	budget := assets[mrnOf("sheet", "3002")]
	assert.Equal(t, "2001", budget.Metadata["folder_id"])
	assert.Equal(t, "Projects", budget.Metadata["folder"])
	assert.Equal(t, []string{"3001", "9999"}, budget.Metadata["source_sheets"])
	assert.Equal(t, "2026-01-05T09:00:00Z", budget.Metadata["created_at"])

	tracker := assets[mrnOf("sheet", "3001")]
	assert.Equal(t, 9, tracker.Metadata["column_count"])
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(tracker.Schema["columns"]), &cols))
	require.Len(t, cols, 9)
	assert.Equal(t, map[string]any{"column_name": "Task Name", "data_type": "TEXT_NUMBER", "is_nullable": false, "column_id": "6001", "primary": true}, cols[0])
	assert.Equal(t, []any{"Open", "Done"}, cols[1]["options"])
	assert.Equal(t, "Where the task is", cols[1]["description"])
	assert.Equal(t, true, cols[2]["is_pii"])
	assert.Equal(t, true, cols[5]["has_formula"])
	assert.Equal(t, "CREATED_BY", cols[6]["system_column_type"])
	assert.Equal(t, true, cols[6]["is_pii"])
	assert.Equal(t, true, cols[7]["hidden"])
	assert.Len(t, cols[8]["options"], maxOptions)
	assert.Equal(t, true, cols[8]["options_truncated"])

	report := assets[mrnOf("report", "4001")]
	assert.Equal(t, []string{"3001", "3002"}, report.Metadata["source_sheets"])
	assert.Equal(t, []string{"1002"}, report.Metadata["source_workspaces"])

	dash := assets[mrnOf("dashboard", "5001")]
	assert.Equal(t, 4, dash.Metadata["widget_count"])
	assert.Equal(t, []string{"3001", "3002"}, dash.Metadata["referenced_sheets"])
	assert.Equal(t, []string{"4001"}, dash.Metadata["referenced_reports"])

	assert.Equal(t, []string{
		mrnOf("dashboard", "5001") + " -REFERENCES-> " + mrnOf("report", "4001"),
		mrnOf("dashboard", "5001") + " -REFERENCES-> " + mrnOf("sheet", "3001"),
		mrnOf("dashboard", "5001") + " -REFERENCES-> " + mrnOf("sheet", "3002"),
		mrnOf("folder", "2001") + " -CONTAINS-> " + mrnOf("folder", "2002"),
		mrnOf("folder", "2001") + " -CONTAINS-> " + mrnOf("sheet", "3002"),
		mrnOf("folder", "2002") + " -CONTAINS-> " + mrnOf("sheet", "3003"),
		mrnOf("sheet", "3001") + " -DEPENDS_ON-> " + mrnOf("report", "4001"),
		mrnOf("sheet", "3001") + " -DEPENDS_ON-> " + mrnOf("sheet", "3002"),
		mrnOf("sheet", "3002") + " -DEPENDS_ON-> " + mrnOf("report", "4001"),
		mrnOf("workspace", "1001") + " -CONTAINS-> " + mrnOf("dashboard", "5001"),
		mrnOf("workspace", "1001") + " -CONTAINS-> " + mrnOf("folder", "2001"),
		mrnOf("workspace", "1001") + " -CONTAINS-> " + mrnOf("report", "4001"),
		mrnOf("workspace", "1001") + " -CONTAINS-> " + mrnOf("sheet", "3001"),
		mrnOf("workspace", "1002") + " -CONTAINS-> " + mrnOf("sheet", "3004"),
	}, edges(res))

	for _, p := range f.requestPaths() {
		assert.NotRegexp(t, `/rows|/discussions|/attachments|^GET /sheets/[0-9]+$|/summary|/shares`, p, "discovery reads no rows, cells, discussions, attachments or sharing")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

// TestDiscoverKeepsNoPeopleOrCellData checks that the email addresses, formula text, cell values and widget contents the fake sends never reach a result.
func TestDiscoverKeepsNoPeopleOrCellData(t *testing.T) {
	f := newFake(t)
	raw := string(mustJSON(t, discover(t, f, base())))
	for _, trap := range []string{"private.example", "Jane Roe", "TRAP-", "Launch", "IF(Done"} {
		assert.NotContains(t, raw, trap)
	}
}

func TestDiscoverFilters(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, pluginsdk.RawConfig{"token": testToken, "zone": "test", "workspaces": []string{"1002"}, "include_reports": false, "include_dashboards": false})
	assert.Len(t, res.Assets, 2)
	for _, p := range f.requestPaths() {
		assert.NotContains(t, p, "/reports/")
		assert.NotContains(t, p, "/sights/")
	}

	_, err := newFake(t).source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken, "workspaces": []string{"1003"}})
	assert.ErrorContains(t, err, "workspace 1003")
}

func TestDiscoverWithoutReportsAndDashboards(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, pluginsdk.RawConfig{"token": testToken, "zone": "test", "include_reports": false, "include_dashboards": false})
	assets := byMRN(res)
	assert.Equal(t, 8, len(assets))
	assert.NotContains(t, assets, mrnOf("report", "4001"))
	assert.NotContains(t, assets, mrnOf("dashboard", "5001"))
	assert.Equal(t, "childrenResourceTypes=folders,sheets", "childrenResourceTypes="+f.requests[2].Query["childrenResourceTypes"])
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, path := range []string{"/workspaces", "/folders/2002/children", "/sheets/3003/columns", "/sheets/3002/crosssheetreferences", "/reports/4001/scope", "/sights/5001"} {
		f := newFake(t)
		f.fail[path] = 403
		_, err := f.source().Discover(context.Background(), base())
		assert.Error(t, err, path)
	}
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	first := discover(t, f, base())
	second := discover(t, f, base())
	require.Equal(t, len(first.Assets), len(second.Assets))
	for i := range first.Assets {
		assert.Equal(t, first.Assets[i].Metadata, second.Assets[i].Metadata)
		assert.Equal(t, first.Assets[i].Schema, second.Assets[i].Schema)
	}
	assert.Equal(t, edges(first), edges(second))
}

func TestSafeLink(t *testing.T) {
	assert.Equal(t, "https://app.smartsheet.eu/sheets/x", safeLink("https://app.smartsheet.eu/sheets/x"))
	assert.Equal(t, "", safeLink("http://app.smartsheet.com/sheets/x"))
	assert.Equal(t, "", safeLink("https://evil.example/smartsheet.com"))
	assert.Equal(t, "", safeLink("javascript:alert(1)"))
}

func TestDuplicateColumnTitlesStayUnique(t *testing.T) {
	cols, truncated := columns([]column{{ID: "1", Title: "Name", Type: "TEXT_NUMBER"}, {ID: "2", Index: 1, Title: "Name", Type: "TEXT_NUMBER"}})
	assert.False(t, truncated)
	assert.Equal(t, "Name (1)", cols[0].Name)
	assert.Equal(t, "Name (2)", cols[1].Name)
}

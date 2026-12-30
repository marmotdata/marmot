package airtable

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func discover(t *testing.T, f *fake, config pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
	result, err := f.source().Discover(context.Background(), config)
	require.NoError(t, err)
	return result
}

func assetByMRN(t *testing.T, r *pluginsdk.DiscoveryResult, mrn string) pluginsdk.Asset {
	t.Helper()
	for _, a := range r.Assets {
		if *a.MRN == mrn {
			return a
		}
	}
	t.Fatalf("no asset %s", mrn)
	return pluginsdk.Asset{}
}

func columnsOf(t *testing.T, a pluginsdk.Asset) []map[string]any {
	t.Helper()
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(a.Schema["columns"]), &cols))
	return cols
}

func lower(s string) string { return strings.ToLower(s) }

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"token": testToken})
	require.NoError(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"token": testToken, "bases": []any{"notabase"}})
	assert.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"token": testToken, "tools": map[string]any{"bases": []any{"app123"}}})
	assert.Error(t, err)

	config, err := loadConfig(pluginsdk.RawConfig{"token": testToken})
	require.NoError(t, err)
	assert.True(t, config.IncludeViews, "views default to on")
	assert.False(t, config.EnablePreview, "the preview defaults to off")
	config, err = loadConfig(pluginsdk.RawConfig{"token": testToken, "include_views": false})
	require.NoError(t, err)
	assert.False(t, config.IncludeViews)
}

func TestCredential(t *testing.T) {
	_, err := (&Config{Connection: "conn"}).credential()
	assert.ErrorIs(t, err, errConnectionNotExchanged)
	_, err = (&Config{}).credential()
	assert.Error(t, err)
	tok, err := (&Config{Connection: "conn", Token: "oauth"}).credential()
	require.NoError(t, err)
	assert.Equal(t, "oauth", tok)
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, pluginsdk.RawConfig{"token": testToken, "tags": []any{"airtable"}})

	assert.Zero(t, f.recordReads(), "discovery must never read records")
	assert.Zero(t, f.writes())
	// 2 bases, 5 tables, 4 views.
	assert.Len(t, r.Assets, 11)

	base := assetByMRN(t, r, "mrn://asset/base/airtable/"+lower(baseOps))
	assert.Equal(t, "Operations", *base.Name)
	assert.Equal(t, map[string]any{"base_id": baseOps, "permission_level": "create", "url": "https://airtable.com/" + baseOps}, base.Metadata)
	assert.Equal(t, []string{"airtable"}, base.Tags)

	projMRN := "mrn://asset/table/airtable/" + lower(baseOps) + "." + lower(tblProj)
	tasksMRN := "mrn://asset/table/airtable/" + lower(baseOps) + "." + lower(tblTasks)
	proj := assetByMRN(t, r, projMRN)
	assert.Equal(t, "Projects", *proj.Name)
	assert.Equal(t, "Every client project. One row per engagement.", *proj.Description)
	assert.Equal(t, map[string]any{
		"table_id": tblProj, "base_id": baseOps, "base": "Operations", "primary_field": "Name", "text_closed_reason": closedReason,
		"url": "https://airtable.com/" + baseOps + "/" + tblProj,
	}, proj.Metadata)

	cols := columnsOf(t, proj)
	require.Len(t, cols, 7)
	assert.Equal(t, map[string]any{"column_name": "Name", "data_type": "singleLineText", "is_nullable": true, "description": "Project name", "field_id": fldProjName}, cols[0])
	assert.Equal(t, []any{"Planned", "Active", "Done"}, cols[1]["choices"])
	assert.Equal(t, "Tasks", cols[2]["linked_table"])
	assert.Equal(t, map[string]any{
		"column_name": "Hours", "data_type": "rollup", "is_nullable": true, "description": "Sum of task estimates", "field_id": fldProjHours,
		"link_field": "Tasks", "linked_table": "Tasks", "source_field": "Estimate", "result_type": "number",
	}, cols[3])
	assert.Equal(t, "IF({Status}='Done', 1, 0)", cols[5]["formula"])
	assert.Equal(t, "number", cols[5]["result_type"])

	vend := assetByMRN(t, r, "mrn://asset/table/airtable/"+lower(baseOps)+"."+lower(tblVend))
	assert.Equal(t, true, vend.Metadata["synced"])
	_, ok := proj.Metadata["synced"]
	assert.False(t, ok)

	view := assetByMRN(t, r, "mrn://asset/view/airtable/"+lower(baseOps)+"."+lower(tblProj)+"."+lower(id("viw", "PForm")))
	assert.Equal(t, "Intake form", *view.Name)
	assert.Equal(t, "form", view.Metadata["view_type"])
	assert.Equal(t, "Projects", view.Metadata["table"])

	edges := map[string]pluginsdk.LineageEdge{}
	for _, e := range r.Lineage {
		edges[e.Source+" "+e.Type+" "+e.Target] = e
	}
	baseMRN := "mrn://asset/base/airtable/" + lower(baseOps)
	assert.Contains(t, edges, baseMRN+" CONTAINS "+projMRN)
	assert.Contains(t, edges, projMRN+" CONTAINS mrn://asset/view/airtable/"+lower(baseOps)+"."+lower(tblProj)+"."+lower(id("viw", "PGrid")))
	cliMRN := "mrn://asset/table/airtable/" + lower(baseOps) + "." + lower(tblCli)
	assert.Contains(t, edges, projMRN+" REFERENCES "+cliMRN)
	assert.Contains(t, edges, cliMRN+" REFERENCES "+projMRN)
	// Marmot keeps one edge per pair, so a link the other side looks up or rolls up gives way to the DEPENDS_ON edge.
	assert.NotContains(t, edges, projMRN+" REFERENCES "+tasksMRN)
	assert.NotContains(t, edges, tasksMRN+" REFERENCES "+projMRN)
	rollup := edges[tasksMRN+" DEPENDS_ON "+projMRN]
	assert.Equal(t, []pluginsdk.ColumnEdge{{FromColumns: []string{"Estimate"}, ToColumn: "Hours", Transform: "rollup"}}, rollup.ColumnLineage)
	lookup := edges[projMRN+" DEPENDS_ON "+tasksMRN]
	assert.Equal(t, []pluginsdk.ColumnEdge{{FromColumns: []string{"Status"}, ToColumn: "Project status", Transform: "lookup"}}, lookup.ColumnLineage)
	// 5 base->table, 4 table->view, 2 links, 2 lookups/rollups.
	assert.Len(t, r.Lineage, 13)

	require.Len(t, r.Documentation, 1)
	assert.Equal(t, projMRN, r.Documentation[0].MRN)
	assert.Equal(t, "Every client project.\nOne row per engagement.", r.Documentation[0].Content)

	for _, a := range r.Assets {
		raw, _ := json.Marshal(a)
		assert.NotContains(t, string(raw), trapEmail)
		assert.NotContains(t, string(raw), trapPhone)
	}
}

func TestLinkWithoutLookupReferences(t *testing.T) {
	f := newFake(t)
	tasks := f.table(baseOps, tblTasks)
	tasks["fields"] = tasks["fields"].([]any)[:3]
	proj := f.table(baseOps, tblProj)
	proj["fields"] = append(proj["fields"].([]any)[:3], proj["fields"].([]any)[4:]...)
	r := discover(t, f, pluginsdk.RawConfig{"token": testToken, "bases": []any{baseOps}})
	projMRN := "mrn://asset/table/airtable/" + lower(baseOps) + "." + lower(tblProj)
	tasksMRN := "mrn://asset/table/airtable/" + lower(baseOps) + "." + lower(tblTasks)
	var types []string
	for _, e := range r.Lineage {
		if (e.Source == projMRN && e.Target == tasksMRN) || (e.Source == tasksMRN && e.Target == projMRN) {
			types = append(types, e.Type)
		}
	}
	assert.Equal(t, []string{"REFERENCES", "REFERENCES"}, types)
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	config := pluginsdk.RawConfig{"token": testToken}
	a, b := discover(t, f, config), discover(t, f, config)
	strip := func(r *pluginsdk.DiscoveryResult) string {
		for i := range r.Assets {
			r.Assets[i].Sources = nil
		}
		raw, _ := json.Marshal(r)
		return string(raw)
	}
	assert.Equal(t, strip(a), strip(b))
}

func TestDiscoverOnlyConfiguredBasesWithoutViews(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, pluginsdk.RawConfig{"token": testToken, "bases": []any{baseCRM}, "include_views": false})
	require.Len(t, r.Assets, 2)
	assert.Equal(t, "Sales CRM", *r.Assets[0].Name)
	assert.Equal(t, "Accounts", *r.Assets[1].Name)
	for _, req := range f.requests {
		assert.NotContains(t, req.Path, baseOps, "a base outside bases must not be read")
	}
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	f := newFake(t)
	f.fail["/v0/meta/bases/"+baseCRM+"/tables"] = http.StatusForbidden
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "INVALID_PERMISSIONS_OR_MODEL_NOT_FOUND")

	f = newFake(t)
	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken, "bases": []any{id("app", "Missing")}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not one the Airtable token can see")

	f = newFake(t)
	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": "wrong"})
	require.Error(t, err)
	assert.Equal(t, http.StatusUnauthorized, statusOf(err))
	assert.NotContains(t, err.Error(), "wrong")
}

func TestChoicesAreCapped(t *testing.T) {
	f := newFake(t)
	var many []any
	for i := range maxChoices + 5 {
		many = append(many, map[string]any{"id": "sel", "name": strings.Repeat("x", i+1)})
	}
	f.table(baseOps, tblProj)["fields"].([]any)[1].(map[string]any)["options"] = map[string]any{"choices": many}
	r := discover(t, f, pluginsdk.RawConfig{"token": testToken, "bases": []any{baseOps}})
	cols := columnsOf(t, assetByMRN(t, r, "mrn://asset/table/airtable/"+lower(baseOps)+"."+lower(tblProj)))
	assert.Len(t, cols[1]["choices"], maxChoices)
	assert.Equal(t, true, cols[1]["choices_truncated"])
}

func TestErrorFor(t *testing.T) {
	err := errorFor(422, []byte(`{"error":{"type":"INVALID_REQUEST_UNKNOWN","message":"Invalid request: parameter validation failed"}}`))
	assert.EqualError(t, err, "Airtable: 422 INVALID_REQUEST_UNKNOWN: Invalid request: parameter validation failed")
	err = errorFor(404, []byte(`{"error":"NOT_FOUND"}`))
	assert.EqualError(t, err, "Airtable: 404 NOT_FOUND")
	err = errorFor(500, []byte(`oops`))
	assert.EqualError(t, err, "Airtable: 500 Internal Server Error")
	assert.NoError(t, errorFor(200, nil))
}

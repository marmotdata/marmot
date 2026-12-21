package atlan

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

const (
	sfConn  = "default/snowflake/1700000000"
	dbtConn = "default/dbt/1700000010"
	sfTable = sfConn + "/ANALYTICS/RAW/ORDERS"
	dbtQN   = dbtConn + "/model/shop.stg_orders"
	procQN  = dbtConn + "/process/stg_orders-orders"
)

// seed is a Snowflake connection with a database, schema, table and columns, a dbt model with a process from it to the table and its column process, and a glossary with two related terms linked to the table. The table carries a certificate, a tag of its own and a propagated one, owners including an email address, custom metadata with a secret and an archived attribute, and an announcement.
func seed() *fakeAtlan {
	f := newFake()
	f.tags = []map[string]any{{"name": "tagPII0001", "displayName": "PII"}, {"name": "tagFin0002", "displayName": "Finance"}}
	f.cms = []map[string]any{{
		"name": "cmGov0001", "displayName": "Governance",
		"attributeDefs": []any{
			map[string]any{"name": "attrTeam01", "displayName": "Steward team", "options": map[string]any{"isArchived": "false"}},
			map[string]any{"name": "attrTok002", "displayName": "API token"},
			map[string]any{"name": "attrOld003", "displayName": "Old field", "options": map[string]any{"isArchived": "true"}},
			map[string]any{"name": "attrUrl004", "displayName": "Source"},
		},
	}}
	f.add(
		ent("c-sf", "Connection", map[string]any{"name": "snowflake-prod", "qualifiedName": sfConn, "connectorName": "snowflake", "category": "warehouse", "host": "Acme.snowflakecomputing.com", "port": 443, "ownerUsers": []any{"jane"}}),
		ent("c-dbt", "Connection", map[string]any{"name": "dbt-cloud", "qualifiedName": dbtConn, "connectorName": "dbt", "category": "elt"}),
		ent("a-db", "Database", map[string]any{"name": "ANALYTICS", "qualifiedName": sfConn + "/ANALYTICS", "connectorName": "snowflake", "connectionQualifiedName": sfConn}),
		ent("a-schema", "Schema", map[string]any{"name": "RAW", "qualifiedName": sfConn + "/ANALYTICS/RAW", "connectorName": "snowflake", "connectionQualifiedName": sfConn}),
		map[string]any{
			"guid": "a-table", "typeName": "Table", "status": "ACTIVE",
			"attributes": map[string]any{
				"name": "ORDERS", "qualifiedName": sfTable, "connectorName": "snowflake", "connectionQualifiedName": sfConn,
				"description": "crawled", "userDescription": "Every order placed",
				"certificateStatus": "VERIFIED", "certificateStatusMessage": "Checked by the data team",
				"ownerUsers": []any{"jane", "bob@example.com"}, "ownerGroups": []any{"data-platform"},
				"announcementTitle": "Migration", "announcementMessage": "Ask alice@example.com",
				"meanings":            []any{refTo("t-order", "AtlasGlossaryTerm", "order@g1")},
				"outputFromProcesses": []any{refTo("p-1", "Process", procQN)},
			},
			"classifications": []any{
				map[string]any{"typeName": "tagPII0001", "entityGuid": "a-table"},
				map[string]any{"typeName": "tagFin0002", "entityGuid": "somewhere-else"},
				map[string]any{"typeName": "tagUnknown", "entityGuid": "a-table"},
			},
			"businessAttributes": map[string]any{"cmGov0001": map[string]any{
				"attrTeam01": "Data Platform", "attrTok002": "abc123", "attrOld003": "x", "attrUrl004": "postgres://u:hunter2@db/x",
			}},
		},
		ent("a-dbt", "DbtModel", map[string]any{"name": "stg_orders", "qualifiedName": dbtQN, "connectorName": "dbt", "connectionQualifiedName": dbtConn, "inputToProcesses": []any{refTo("p-1", "Process", procQN)}}),
		ent("col-1", "Column", map[string]any{"name": "ID", "qualifiedName": sfTable + "/ID", "dataType": "NUMBER", "order": 1, "isNullable": false, "isPrimary": true, "connectionQualifiedName": sfConn}),
		ent("col-2", "Column", map[string]any{"name": "AMOUNT", "qualifiedName": sfTable + "/AMOUNT", "dataType": "NUMBER", "order": 2, "userDescription": "Total", "connectionQualifiedName": sfConn}),
		ent("p-1", "Process", map[string]any{
			"name": "stg_orders to ORDERS", "qualifiedName": procQN, "connectorName": "dbt", "connectionQualifiedName": dbtConn,
			"inputs": []any{refTo("a-dbt", "DbtModel", dbtQN)}, "outputs": []any{refTo("a-table", "Table", sfTable)},
			"columnProcesses": []any{refTo("cp-1", "ColumnProcess", procQN+"/amount")},
		}),
		ent("cp-1", "ColumnProcess", map[string]any{
			"name": "amount", "qualifiedName": procQN + "/amount", "connectionQualifiedName": dbtConn,
			"inputs": []any{refTo("dc-1", "DbtModelColumn", dbtQN+"/amount")}, "outputs": []any{refTo("col-2", "Column", sfTable+"/AMOUNT")},
			"process": refTo("p-1", "Process", procQN),
		}),
		ent("g1", "AtlasGlossary", map[string]any{"name": "Commerce", "qualifiedName": "g1", "shortDescription": "Shop terms"}),
		ent("cat-1", "AtlasGlossaryCategory", map[string]any{"name": "Sales", "qualifiedName": "cat1@g1", "anchor": refTo("g1", "AtlasGlossary", "g1")}),
		ent("t-order", "AtlasGlossaryTerm", map[string]any{
			"name": "Order", "qualifiedName": "order@g1", "shortDescription": "A purchase", "anchor": refTo("g1", "AtlasGlossary", "g1"),
			"categories": []any{refTo("cat-1", "AtlasGlossaryCategory", "cat1@g1")}, "seeAlso": []any{refTo("t-rev", "AtlasGlossaryTerm", "rev@g1")},
		}),
		ent("t-rev", "AtlasGlossaryTerm", map[string]any{
			"name": "Revenue", "qualifiedName": "rev@g1", "shortDescription": "Money in", "anchor": refTo("g1", "AtlasGlossary", "g1"),
			"assignedEntities": []any{refTo("a-table", "Table", sfTable)},
		}),
		ent("deleted", "Table", map[string]any{"name": "OLD", "qualifiedName": sfConn + "/ANALYTICS/RAW/OLD", "connectionQualifiedName": sfConn}),
	)
	f.entities[len(f.entities)-1]["status"] = "DELETED"
	return f
}

func discover(t *testing.T, f *fakeAtlan, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	srv := f.serve(t)
	raw := pluginsdk.RawConfig{"base_url": srv.URL, "api_token": "test-token", "zone": "pz"}
	for k, v := range extra {
		raw[k] = v
	}
	res, err := (&Source{}).Discover(context.Background(), raw)
	require.NoError(t, err)
	return res
}

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func TestDiscover_AssetsLineageAndGlossary(t *testing.T) {
	res := discover(t, seed(), map[string]any{"connection_zones": map[string]any{"snowflake-prod": "sf"}})
	assets := byMRN(res)

	table := "mrn://asset/table/snowflake@sf/analytics.raw.orders"
	model := "mrn://asset/model/atlan@pz/" + strings.ReplaceAll(dbtQN, "/", "-")
	process := "mrn://asset/process/atlan@pz/" + strings.ReplaceAll(procQN, "/", "-")
	var mrns []string
	for m := range assets {
		mrns = append(mrns, m)
	}
	assert.ElementsMatch(t, []string{
		"mrn://asset/connection/atlan@pz/default-snowflake-1700000000",
		"mrn://asset/connection/atlan@pz/default-dbt-1700000010",
		"mrn://asset/database/snowflake@sf/analytics",
		"mrn://asset/schema/snowflake@sf/analytics.raw",
		table, model, process,
	}, mrns)

	a := assets[table]
	assert.Equal(t, "ORDERS", *a.Name)
	assert.Equal(t, "Table", a.Type)
	assert.Equal(t, []string{"Snowflake"}, a.Providers)
	assert.Equal(t, "Every order placed", *a.Description)
	assert.Equal(t, []string{"PII"}, a.Tags, "own tags only, by display name")
	assert.False(t, a.AttachOnly)
	assert.Equal(t, []string{"jane"}, a.Metadata["owners"], "email owners are left out")
	assert.Equal(t, []string{"data-platform"}, a.Metadata["owner_groups"])
	assert.Equal(t, map[string]any{
		"type_name": "Table", "qualified_name": sfTable, "guid": "a-table", "connector_name": "snowflake",
		"connection_qualified_name": sfConn, "certificate_status": "VERIFIED", "certificate_message": "Checked by the data team",
		"custom_metadata": map[string]map[string]any{"Governance": {"Steward team": "Data Platform"}},
	}, a.Metadata["atlan"])
	blob, _ := json.Marshal(res)
	for _, leak := range []string{"bob@example.com", "alice@example.com", "abc123", "hunter2", "Migration", "tagUnknown"} {
		assert.NotContains(t, string(blob), leak)
	}

	cols, err := json.Marshal(a.Schema)
	require.NoError(t, err)
	assert.Contains(t, string(cols), "AMOUNT")
	var schema []map[string]any
	require.NoError(t, json.Unmarshal([]byte(a.Schema["columns"]), &schema))
	require.Len(t, schema, 2)
	assert.Equal(t, "ID", schema[0]["column_name"])
	assert.Equal(t, false, schema[0]["is_nullable"])
	assert.Equal(t, true, schema[0]["is_primary_key"])
	assert.Equal(t, "Total", schema[1]["description"])

	conn := assets["mrn://asset/connection/atlan@pz/default-snowflake-1700000000"]
	assert.Equal(t, "warehouse", conn.Metadata["atlan"].(map[string]any)["connection_category"])
	assert.Equal(t, 2, assets[process].Metadata["atlan"].(map[string]any)["input_count"].(int)+assets[process].Metadata["atlan"].(map[string]any)["output_count"].(int))

	type edge struct{ s, t, k string }
	var edges []edge
	var colEdge *pluginsdk.LineageEdge
	for i, l := range res.Lineage {
		edges = append(edges, edge{l.Source, l.Target, l.Type})
		if l.Type == "DEPENDS_ON" {
			colEdge = &res.Lineage[i]
		}
	}
	assert.ElementsMatch(t, []edge{
		{"mrn://asset/connection/atlan@pz/default-snowflake-1700000000", "mrn://asset/database/snowflake@sf/analytics", "CONTAINS"},
		{"mrn://asset/database/snowflake@sf/analytics", "mrn://asset/schema/snowflake@sf/analytics.raw", "CONTAINS"},
		{"mrn://asset/schema/snowflake@sf/analytics.raw", table, "CONTAINS"},
		{model, process, "FEEDS"},
		{process, table, "PRODUCES"},
		{model, table, "DEPENDS_ON"},
	}, edges)
	require.NotNil(t, colEdge)
	assert.Equal(t, process, colEdge.JobMRN)
	assert.Equal(t, []pluginsdk.ColumnEdge{{FromColumns: []string{"amount"}, ToColumn: "AMOUNT"}}, colEdge.ColumnLineage)

	terms := map[string]pluginsdk.GlossaryTerm{}
	for _, tm := range res.GlossaryTerms {
		terms[tm.Name] = tm
	}
	require.Len(t, terms, 4)
	assert.Equal(t, "", terms["Commerce"].Parent)
	assert.Equal(t, "Commerce", terms["Commerce.Sales"].Parent)
	assert.Equal(t, "Commerce.Sales", terms["Commerce.Order"].Parent)
	assert.Equal(t, "Commerce", terms["Commerce.Revenue"].Parent)
	assert.Equal(t, []string{"Commerce.Revenue"}, terms["Commerce.Order"].RelatedTerms)
	assert.Equal(t, []string{table}, terms["Commerce.Order"].AssetMRNs, "from the table's meanings")
	assert.Equal(t, []string{table}, terms["Commerce.Revenue"].AssetMRNs, "from the term's assignedEntities")
}

func TestDiscover_ZoneFromConnectionHostWithoutAnEntry(t *testing.T) {
	res := discover(t, seed(), map[string]any{"include_glossary": false})
	assets := byMRN(res)
	assert.Contains(t, assets, "mrn://asset/table/snowflake@host=acme.snowflakecomputing.com:443/analytics.raw.orders")
}

func TestDiscover_ZoneByConnectionQualifiedName(t *testing.T) {
	res := discover(t, seed(), map[string]any{"connection_zones": map[string]any{sfConn: "prod"}})
	assert.Contains(t, byMRN(res), "mrn://asset/table/snowflake@prod/analytics.raw.orders")
}

func TestDiscover_AttachOnlyMarksNativeAssetsOnly(t *testing.T) {
	res := discover(t, seed(), map[string]any{"attach_only": true})
	for _, a := range res.Assets {
		assert.Equal(t, a.Providers[0] != providerAtlan, a.AttachOnly, *a.MRN)
	}
}

func TestDiscover_WithoutProcessesLineageRunsStraight(t *testing.T) {
	res := discover(t, seed(), map[string]any{"include_processes": false, "connection_zones": map[string]any{sfConn: "sf"}})
	for _, a := range res.Assets {
		assert.NotEqual(t, "Process", a.Type)
	}
	var kinds []string
	for _, l := range res.Lineage {
		if l.Type != "CONTAINS" {
			kinds = append(kinds, l.Type)
			assert.Empty(t, l.JobMRN)
		}
	}
	assert.Equal(t, []string{"DEPENDS_ON"}, kinds)
}

func TestDiscover_ScopeGoesIntoTheQuery(t *testing.T) {
	f := seed()
	res := discover(t, f, map[string]any{
		"connections": []any{sfConn}, "type_names": []any{"Table"}, "dsl_query": `{"term":{"certificateStatus":"VERIFIED"}}`,
		"include_lineage": false, "include_glossary": false, "include_columns": false,
	})
	assert.Len(t, res.Assets, 1)
	assert.Equal(t, "Table", res.Assets[0].Type)
	require.Len(t, f.searches, 2, "connections, then assets")
	q, _ := json.Marshal(f.searches[1].DSL.Query)
	assert.JSONEq(t, `{"bool":{
		"filter":[{"term":{"__state":"ACTIVE"}},{"exists":{"field":"connectionQualifiedName"}},{"terms":{"__typeName.keyword":["Table"]}},{"terms":{"connectionQualifiedName":["`+sfConn+`"]}}],
		"must_not":[{"terms":{"__typeName.keyword":["Column","Process","ColumnProcess","BIProcess","Connection"]}}],
		"must":[{"term":{"certificateStatus":"VERIFIED"}}]}}`, string(q))
	assert.Contains(t, f.searches[1].Attributes, "cmGov0001.attrTeam01")
	assert.NotContains(t, f.searches[1].Attributes, "cmGov0001.attrOld003", "archived attributes are not asked for")
}

func TestDiscover_PagesThroughSearchResults(t *testing.T) {
	f := seed()
	f.pageSize = 1
	srv := f.serve(t)
	cl := newClient(context.Background(), &Config{BaseURL: srv.URL, APIToken: "test-token", TimeoutSeconds: 5})
	got, err := cl.search(context.Background(), map[string]any{"bool": map[string]any{"filter": []any{termQuery("__typeName.keyword", "Column")}}}, nil)
	require.NoError(t, err)
	assert.Len(t, got, 2)
	assert.Len(t, f.searches, 2)
	assert.Equal(t, 0, f.searches[0].DSL.From)
	assert.Equal(t, 1, f.searches[1].DSL.From, "the next page starts after what came back")
}

func TestDiscover_FailedRequestsFailTheRun(t *testing.T) {
	for _, path := range []string{"/api/meta/search/indexsearch", "/api/meta/types/typedefs/"} {
		f := seed()
		f.fail[path] = http.StatusInternalServerError
		srv := f.serve(t)
		_, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"base_url": srv.URL, "api_token": "test-token"})
		require.Error(t, err, path)
	}
	f := seed()
	srv := f.serve(t)
	_, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"base_url": srv.URL, "api_token": "wrong"})
	require.ErrorContains(t, err, "API token was refused")
	assert.NotContains(t, err.Error(), "wrong")
}

func TestValidate(t *testing.T) {
	ok := pluginsdk.RawConfig{"base_url": "https://acme.atlan.com/", "api_token": "x"}
	_, err := (&Source{}).Validate(ok)
	require.NoError(t, err)

	for name, raw := range map[string]pluginsdk.RawConfig{
		"no url":          {"api_token": "x"},
		"plain http":      {"base_url": "http://acme.atlan.com", "api_token": "x"},
		"url with a path": {"base_url": "https://acme.atlan.com/api/meta", "api_token": "x"},
		"url with a user": {"base_url": "https://u:p@acme.atlan.com", "api_token": "x"},
		"no token":        {"base_url": "https://acme.atlan.com"},
		"bad query":       {"base_url": "https://acme.atlan.com", "api_token": "x", "dsl_query": "certificateStatus:VERIFIED"},
	} {
		_, err := (&Source{}).Validate(raw)
		assert.Error(t, err, name)
	}

	cfg, err := parseConfig(pluginsdk.RawConfig{"base_url": "http://127.0.0.1:9", "api_token": "x", "include_lineage": false})
	require.NoError(t, err)
	assert.False(t, cfg.IncludeLineage, "an explicit false stays false")
	assert.True(t, cfg.IncludeColumns)
	assert.True(t, cfg.IncludeProcesses)
	assert.True(t, cfg.IncludeGlossary)
	assert.False(t, cfg.AttachOnly)
	assert.Equal(t, "http://127.0.0.1:9", cfg.BaseURL)
	assert.Equal(t, 60, cfg.TimeoutSeconds)
}

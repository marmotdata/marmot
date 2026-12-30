package alation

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

const (
	mDB      = "mrn://asset/database/snowflake@prod/analytics"
	mSchema  = "mrn://asset/schema/snowflake@prod/analytics.raw"
	mOrders  = "mrn://asset/table/snowflake@prod/analytics.raw.orders"
	mRevenue = "mrn://asset/view/snowflake@prod/analytics.raw.daily_revenue"
	mLegacy  = "mrn://asset/table/alation@z/9.dbo.orders"
	mDoc     = "mrn://asset/document/alation@z/900"
	mProcess = "mrn://asset/process/alation@z/api-df101"
)

func config(base string, extra map[string]any) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{
		"url": base, "user_id": "102", "refresh_token": "refresh-1", "zone": "z",
		"system_zones": map[string]any{"acme.snowflakecomputing.com": "prod"},
	}
	for k, v := range extra {
		raw[k] = v
	}
	return raw
}

func discover(t *testing.T, raw pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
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

func TestDiscover_ImportsTheCatalog(t *testing.T) {
	f := seeded()
	res := discover(t, config(f.start(t), nil))
	assets := byMRN(res)

	var mrns []string
	for m := range assets {
		mrns = append(mrns, m)
	}
	sort.Strings(mrns)
	assert.Equal(t, []string{mDB, mDoc, mProcess, mSchema, mLegacy, mOrders, mRevenue}, mrns)

	orders := assets[mOrders]
	assert.Equal(t, "ORDERS", *orders.Name)
	assert.Equal(t, "Table", orders.Type)
	assert.Equal(t, []string{"Snowflake"}, orders.Providers)
	assert.Equal(t, "Every order placed.", *orders.Description)
	assert.Equal(t, []string{"endorsed"}, orders.Tags, "the propagated warning is left out")
	assert.Equal(t, []string{"Dana Steward"}, orders.Metadata["owners"], "a display name that is an email address is left out")
	al := orders.Metadata["alation"].(map[string]any)
	assert.Equal(t, 40, al["id"])
	assert.Equal(t, "7.ANALYTICS.RAW.ORDERS", al["key"])
	assert.Equal(t, "Orders", al["title"])
	assert.Equal(t, "Snowflake prod", al["datasource"])
	assert.Equal(t, "snowflake", al["technology"])
	assert.Equal(t, []string{"ENDORSEMENT"}, al["trust_flags"])
	assert.Equal(t, map[string]any{"Notes": "Refreshed hourly", "Domain": []string{"Finance", "Sales"}}, al["custom_fields"])
	var cols []pluginsdk.Column
	require.NoError(t, json.Unmarshal([]byte(orders.Schema["columns"]), &cols))
	assert.Equal(t, []pluginsdk.Column{
		{Name: "ID", DataType: "NUMBER(38,0)", Nullable: false, PrimaryKey: true},
		{Name: "AMOUNT", DataType: "NUMBER(10,2)", Nullable: true, Description: "Order amount"},
	}, cols)

	revenue := assets[mRevenue]
	assert.Equal(t, "View", revenue.Type)
	assert.Equal(t, []string{"deprecated"}, revenue.Tags)

	schema := assets[mSchema]
	assert.Equal(t, "RAW", *schema.Name)
	assert.Equal(t, "Landing tables", *schema.Description)
	assert.Equal(t, []string{"Data Platform"}, schema.Metadata["owners"])

	assert.Equal(t, []string{"Alation"}, assets[mLegacy].Providers)

	doc := assets[mDoc]
	assert.Equal(t, "Revenue playbook", *doc.Name)
	assert.Nil(t, doc.Description, "Alation does not say who may read the text it would start")
	assert.Equal(t, "Finance", doc.Metadata["alation"].(map[string]any)["folder"])
	require.Len(t, res.Documentation, 1)
	assert.Equal(t, pluginsdk.Documentation{MRN: mDoc, Content: "## Why\n\nHow we count _revenue_.\n\n- Gross", Source: "Alation"}, res.Documentation[0])

	proc := assets[mProcess]
	assert.Equal(t, "Daily revenue", *proc.Name)
	assert.Equal(t, "select sum(amount) from orders", *proc.Query)

	assert.Equal(t, []pluginsdk.LineageEdge{
		{Source: mDB, Target: mSchema, Type: "CONTAINS"},
		{Source: mSchema, Target: mOrders, Type: "CONTAINS"},
		{Source: mSchema, Target: mRevenue, Type: "CONTAINS"},
		{Source: mOrders, Target: mRevenue, Type: "DEPENDS_ON", JobMRN: mProcess, ColumnLineage: []pluginsdk.ColumnEdge{{FromColumns: []string{"AMOUNT"}, ToColumn: "TOTAL"}}},
		{Source: mOrders, Target: mProcess, Type: "FEEDS"},
		{Source: mProcess, Target: mRevenue, Type: "PRODUCES"},
	}, sortEdges(res.Lineage))

	terms := map[string]pluginsdk.GlossaryTerm{}
	for _, tm := range res.GlossaryTerms {
		terms[tm.Name] = tm
	}
	require.Len(t, terms, 3)
	assert.Equal(t, "Sales terms", terms["Sales"].Definition)
	order := terms["Sales.Order"]
	assert.Equal(t, "Sales", order.Parent)
	assert.Equal(t, "A confirmed purchase.", order.Definition)
	assert.Equal(t, []string{"Sales.Revenue"}, order.RelatedTerms)
	assert.Equal(t, []string{mOrders, mRevenue}, order.AssetMRNs, "the term's own object set field names the view; the table's field names the term")
	assert.Equal(t, []string{mDoc}, terms["Sales.Revenue"].AssetMRNs)

	// Privacy and secrets: nothing of the traps reaches Marmot.
	out, _ := json.Marshal(res)
	for _, leak := range []string{"hunter2", "example.com", "CREDENTIALS", "Use ORDERS", `"user_id"`, "owner_ids"} {
		assert.NotContains(t, string(out), leak)
	}

	// The stewards are looked up by ID for their display names only, and every request after sign-in carries the API access token.
	users := f.seen("/integration/v2/user/")
	require.Len(t, users, 1)
	assert.Equal(t, "id,display_name", users[0].query.Get("values"))
	assert.Len(t, f.seen("/integration/v2/table/"), 4, "the fake splits each data source's tables over two pages, the second empty for data source 9")
	for _, r := range f.requests {
		if r.path != "/integration/v1/createAPIAccessToken/" {
			assert.Equal(t, "access-1", r.header.Get("TOKEN"), r.path)
		}
	}
}

func sortEdges(in []pluginsdk.LineageEdge) []pluginsdk.LineageEdge {
	out := append([]pluginsdk.LineageEdge{}, in...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Type != out[j].Type {
			return out[i].Type < out[j].Type
		}
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].Target < out[j].Target
	})
	return out
}

func TestDiscover_IsIdempotent(t *testing.T) {
	f := seeded()
	base := f.start(t)
	first := discover(t, config(base, nil))
	second := discover(t, config(base, nil))
	assert.Equal(t, first, second)
}

func TestDiscover_AttachOnlyMarksNativeAssets(t *testing.T) {
	f := seeded()
	assets := byMRN(discover(t, config(f.start(t), map[string]any{"attach_only": true})))
	for _, m := range []string{mDB, mSchema, mOrders, mRevenue} {
		assert.True(t, assets[m].AttachOnly, m)
	}
	for _, m := range []string{mLegacy, mDoc, mProcess} {
		assert.False(t, assets[m].AttachOnly, m)
	}
}

func TestDiscover_HostHintWithoutSystemZones(t *testing.T) {
	f := seeded()
	raw := config(f.start(t), nil)
	delete(raw, "system_zones")
	assets := byMRN(discover(t, raw))
	assert.Contains(t, assets, "mrn://asset/table/snowflake@host=acme.snowflakecomputing.com:443/analytics.raw.orders")
}

func TestDiscover_OAuthClientCredentials(t *testing.T) {
	f := seeded()
	raw := config(f.start(t), map[string]any{"auth_method": "oauth", "client_id": "client-1", "client_secret": "secret-1"})
	delete(raw, "user_id")
	delete(raw, "refresh_token")
	res := discover(t, raw)
	assert.NotEmpty(t, res.Assets)
	assert.Empty(t, f.seen("/integration/v1/createAPIAccessToken/"))
	assert.Equal(t, "Bearer jwt-1", f.seen("/integration/v1/datasource/")[0].header.Get("Authorization"))
}

func TestDiscover_FailedSignInDoesNotEchoTheToken(t *testing.T) {
	f := seeded()
	_, err := (&Source{}).Discover(context.Background(), config(f.start(t), map[string]any{"refresh_token": "wrong-token"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refresh token")
	assert.NotContains(t, err.Error(), "wrong-token")
}

// A read that fails fails the run, so a partial read never withdraws assets.
func TestDiscover_FailedReadFailsTheRun(t *testing.T) {
	for _, path := range []string{"/integration/v2/column/", "/integration/flag/", "/integration/v2/term/", "/integration/v2/dataflow/", "/integration/v2/document/", "/integration/v2/user/"} {
		t.Run(path, func(t *testing.T) {
			f := seeded()
			f.status[path] = http.StatusInternalServerError
			_, err := (&Source{}).Discover(context.Background(), config(f.start(t), nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "500")
		})
	}
}

func TestDiscover_OCFListingMissingOnOlderInstances(t *testing.T) {
	f := seeded()
	delete(f.pages, "/integration/v2/datasource/")
	assert.Contains(t, byMRN(discover(t, config(f.start(t), nil))), mOrders)
}

func TestDiscover_RefusesANextPageOnAnotherHost(t *testing.T) {
	f := seeded()
	f.nextPage["/integration/v2/schema/"] = "https://elsewhere.example/integration/v2/schema/?skip=100"
	_, err := (&Source{}).Discover(context.Background(), config(f.start(t), nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "points away from the Alation instance")
}

func TestDiscover_Scope(t *testing.T) {
	f := seeded()
	res := discover(t, config(f.start(t), map[string]any{
		"datasource_ids": []int{9}, "include_documents": false, "include_glossary": false, "include_lineage": false, "include_columns": false,
	}))
	assert.Equal(t, []string{mLegacy}, func() []string {
		var out []string
		for _, a := range res.Assets {
			out = append(out, *a.MRN)
		}
		return out
	}())
	for _, p := range []string{"/integration/v2/document/", "/integration/v2/term/", "/integration/v2/dataflow/", "/integration/v2/column/", "/integration/v1/search/"} {
		assert.Empty(t, f.seen(p), p)
	}
	for _, r := range f.seen("/integration/v2/table/") {
		assert.Equal(t, "9", r.query.Get("ds_id"))
	}
}

func TestDiscover_WithoutProcessesLineageRunsStraight(t *testing.T) {
	f := seeded()
	res := discover(t, config(f.start(t), map[string]any{"include_processes": false}))
	assert.NotContains(t, byMRN(res), mProcess)
	var feeds []pluginsdk.LineageEdge
	for _, e := range res.Lineage {
		if e.Type == "FEEDS" || e.Type == "PRODUCES" {
			feeds = append(feeds, e)
		}
	}
	assert.Equal(t, []pluginsdk.LineageEdge{{Source: mOrders, Target: mRevenue, Type: "FEEDS"}}, feeds)
}

func TestDiscover_DocumentHubFilter(t *testing.T) {
	f := seeded()
	res := discover(t, config(f.start(t), map[string]any{"document_hub_ids": []int{99}}))
	assert.NotContains(t, byMRN(res), mDoc)
	assert.Empty(t, res.Documentation)
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name  string
		raw   pluginsdk.RawConfig
		field string
	}{
		{"no url", pluginsdk.RawConfig{"user_id": "1", "refresh_token": "x"}, "url"},
		{"user id not numeric", pluginsdk.RawConfig{"url": "https://a.example", "user_id": "jane", "refresh_token": "x"}, "user_id"},
		{"no refresh token", pluginsdk.RawConfig{"url": "https://a.example", "user_id": "1"}, "refresh_token"},
		{"oauth without secret", pluginsdk.RawConfig{"url": "https://a.example", "auth_method": "oauth", "client_id": "c"}, "client_secret"},
		{"unknown auth method", pluginsdk.RawConfig{"url": "https://a.example", "auth_method": "saml"}, "auth_method"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := (&Source{}).Validate(tc.raw)
			require.Error(t, err)
			assert.Contains(t, strings.ToLower(err.Error()), tc.field)
		})
	}
	cfg, err := parseConfig(pluginsdk.RawConfig{"url": "https://a.example/", "user_id": " 1 ", "refresh_token": "x"})
	require.NoError(t, err)
	assert.Equal(t, "https://a.example", cfg.URL)
	assert.Equal(t, authRefreshToken, cfg.AuthMethod)
	assert.Equal(t, 60, cfg.TimeoutSeconds)
	assert.True(t, cfg.IncludeColumns && cfg.IncludeDocuments && cfg.IncludeGlossary && cfg.IncludeLineage && cfg.IncludeProcesses)
	assert.False(t, cfg.IncludeBI || cfg.AttachOnly)
}

func TestDiscover_BIReports(t *testing.T) {
	f := seeded()
	f.pages["/integration/v2/bi/server/"] = []any{[]any{obj("id", 3, "uri", "https://svc:pw@tableau.internal", "title", "Tableau prod")}}
	f.pages["/integration/v2/bi/server/3/report/"] = []any{[]any{
		obj("id", 70, "name", "Revenue dashboard", "external_id", "wb-1", "report_type", "DASHBOARD", "owner", "jane.doe", "source_url", "/views/rev", "bi_object_type", "workbook", "description_at_source", "Daily revenue"),
	}}
	f.pages["/integration/v2/dataflow/"] = []any{obj("dataflow_objects", []any{}, "paths", []any{
		[]any{[]any{obj("otype", "table", "key", "7.ANALYTICS.RAW.DAILY_REVENUE")}, []any{obj("otype", "bi_report", "key", "3.bi_report.wb-1")}},
	})}
	res := discover(t, config(f.start(t), map[string]any{"include_bi": true}))
	const mReport = "mrn://asset/dashboard/alation@z/3.wb-1"
	report, ok := byMRN(res)[mReport]
	require.True(t, ok)
	assert.Equal(t, "Revenue dashboard", *report.Name)
	assert.Equal(t, "Daily revenue", *report.Description)
	assert.Equal(t, "Tableau prod", report.Metadata["alation"].(map[string]any)["bi_server"])
	assert.Contains(t, res.Lineage, pluginsdk.LineageEdge{Source: mRevenue, Target: mReport, Type: "FEEDS"})
	out, _ := json.Marshal(res)
	assert.NotContains(t, string(out), "jane.doe")
	assert.NotContains(t, string(out), "svc:pw")
}

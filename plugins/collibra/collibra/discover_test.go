package collibra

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
	ordersMRN  = "mrn://asset/table/snowflake@prod/analytics.raw.orders"
	revenueMRN = "mrn://asset/table/snowflake@prod/analytics.mart.daily_revenue"
	dbMRN      = "mrn://asset/database/snowflake@prod/analytics"
	rawMRN     = "mrn://asset/schema/snowflake@prod/analytics.raw"
	martMRN    = "mrn://asset/schema/snowflake@prod/analytics.mart"
)

// shopFake is a small Collibra tenant: the Finance community under Data Office, a domain of Snowflake assets Edge registered, a glossary with two related terms and a reports domain, with lineage, term links, tags and responsibilities.
func shopFake() *fakeCollibra {
	f := newFake()
	f.addType("t-db", "Database", "Database", "")
	f.addType("t-schema", "Schema", "Schema", "")
	f.addType("t-table", "Table", "Table", "")
	f.addType("t-sftable", "Snowflake Table", "SnowflakeTable", "t-table")
	f.addType("t-col", "Column", "Column", "")
	f.addType("t-term", "Business Term", "BusinessTerm", "")
	f.addType("t-report", "Report", "Report", "")

	f.communities = []map[string]any{
		{"id": "c-root", "name": "Data Office", "description": "<p>Everything the data office governs</p>"},
		{"id": "c-fin", "name": "Finance", "parent": named("c-root", "Data Office")},
		{"id": "c-hr", "name": "People", "parent": named("c-root", "Data Office")},
	}
	f.domains = []map[string]any{
		{"id": "d-sf", "name": "Snowflake Catalog", "type": named("dt-pdd", "Physical Data Dictionary"), "community": named("c-fin", "Finance")},
		{"id": "d-gl", "name": "Business Glossary", "type": named("dt-gl", "Glossary"), "community": named("c-fin", "Finance"), "description": "Finance terms"},
		{"id": "d-rep", "name": "Reports", "type": named("dt-rep", "Report Catalog"), "community": named("c-root", "Data Office")},
		{"id": "d-hr", "name": "People Data", "type": named("dt-pdd", "Physical Data Dictionary"), "community": named("c-hr", "People")},
	}
	f.addAsset("d-sf", "a-db", "snowflake_prod>ANALYTICS", "ANALYTICS", "t-db", "Database", "Database", "")
	f.addAsset("d-sf", "a-raw", "snowflake_prod>ANALYTICS>RAW", "RAW", "t-schema", "Schema", "Schema", "")
	f.addAsset("d-sf", "a-mart", "snowflake_prod>ANALYTICS>MART", "MART", "t-schema", "Schema", "Schema", "")
	f.addAsset("d-sf", "a-orders", "snowflake_prod>ANALYTICS>RAW>ORDERS", "ORDERS", "t-sftable", "Snowflake Table", "SnowflakeTable", "Accepted",
		[2]any{"Description", "<p>Every order placed in the shop &amp; its total</p>"},
		[2]any{"Retention Period", "7 years"},
		[2]any{"API Token", "abc123"},
		[2]any{"Source Connection", "jdbc:snowflake://svc:hunter2@acct.snowflakecomputing.com/ANALYTICS"},
		[2]any{"Personal Data", true},
	)
	f.addAsset("d-sf", "a-ord-amount", "snowflake_prod>ANALYTICS>RAW>ORDERS>AMOUNT", "AMOUNT", "t-col", "Column", "Column", "",
		[2]any{"Technical Data Type", "NUMBER(10,2)"}, [2]any{"Column Position", 3}, [2]any{"Description", "Order total in euros"})
	f.addAsset("d-sf", "a-ord-id", "snowflake_prod>ANALYTICS>RAW>ORDERS>ID", "ID", "t-col", "Column", "Column", "",
		[2]any{"Technical Data Type", "NUMBER(38,0)"}, [2]any{"Column Position", 1}, [2]any{"Is Nullable", false}, [2]any{"Is Primary Key", "true"})
	f.addAsset("d-sf", "a-ord-cust", "snowflake_prod>ANALYTICS>RAW>ORDERS>CUSTOMER_ID", "CUSTOMER_ID", "t-col", "Column", "Column", "",
		[2]any{"Technical Data Type", "NUMBER(38,0)"}, [2]any{"Column Position", 2}, [2]any{"Is Nullable", false})
	f.addAsset("d-sf", "a-rev", "snowflake_prod>ANALYTICS>MART>DAILY_REVENUE", "DAILY_REVENUE", "t-table", "Table", "Table", "")
	f.addAsset("d-sf", "a-rev-day", "snowflake_prod>ANALYTICS>MART>DAILY_REVENUE>DAY", "DAY", "t-col", "Column", "Column", "",
		[2]any{"Technical Data Type", "DATE"}, [2]any{"Column Position", 1})
	f.addAsset("d-sf", "a-rev-revenue", "snowflake_prod>ANALYTICS>MART>DAILY_REVENUE>REVENUE", "REVENUE", "t-col", "Column", "Column", "",
		[2]any{"Technical Data Type", "NUMBER(12,2)"}, [2]any{"Column Position", 2})
	f.addAsset("d-sf", "a-legacy", "legacy_dw>SALES>PUBLIC>INVOICES", "INVOICES", "t-table", "Table", "Table", "Candidate",
		[2]any{"Description", "Invoices from the old warehouse"})
	f.addAsset("d-rep", "a-report", "Revenue Dashboard", "Revenue Dashboard", "t-report", "Report", "Report", "Accepted",
		[2]any{"Description", "Daily revenue for finance"})
	f.addAsset("d-gl", "a-term-order", "Order", "Order", "t-term", "Business Term", "BusinessTerm", "Accepted",
		[2]any{"Definition", "<p>A confirmed purchase by a customer</p>"}, [2]any{"Description", "Orders are created at checkout"}, [2]any{"Example", "Order 1001"})
	f.addAsset("d-gl", "a-term-rev", "Revenue", "Revenue", "t-term", "Business Term", "BusinessTerm", "Candidate",
		[2]any{"Definition", "Income from orders"})
	f.addAsset("d-hr", "a-hr", "snowflake_prod>HR>PUBLIC>STAFF", "STAFF", "t-table", "Table", "Table", "")

	f.tags = map[string][]string{"pii": {"a-orders", "a-unscoped"}, "certified": {"a-orders", "a-report", "a-term-order"}}

	f.users = map[string]map[string]any{
		"u-jane":  {"id": "u-jane", "userName": "jane.doe@example.com", "firstName": "Jane", "lastName": "Doe", "emailAddress": "jane.doe@example.com", "phoneNumbers": []any{map[string]any{"phoneNumber": "+44 20 7946 0000"}}},
		"u-svc":   {"id": "u-svc", "userName": "svc-edge@example.com", "firstName": "", "lastName": "", "emailAddress": "svc-edge@example.com"},
		"u-email": {"id": "u-email", "userName": "ops", "firstName": "ops@example.com", "lastName": "", "emailAddress": "ops@example.com"},
	}
	f.groups = map[string]map[string]any{"g-dp": {"id": "g-dp", "name": "Data Platform"}}
	f.addResponsibility("a-orders", "Owner", "u-jane", "User")
	f.addResponsibility("a-orders", "Steward", "g-dp", "UserGroup")
	f.addResponsibility("a-orders", "Technical Steward", "u-svc", "User")
	f.addResponsibility("a-orders", "Business Owner", "u-email", "User")
	f.addResponsibility("a-orders", "Steward", "u-gone", "User")
	f.addResponsibility("c-fin", "Owner", "u-jane", "User")

	f.addRelationType("rt-lineage", "is source for", "is target of")
	f.addRelationType("rt-represents", "represents", "is represented by")
	f.addRelationType("rt-related", "relates to", "is related to")
	f.addRelationType("rt-groups", "groups", "is grouped by")
	f.addRelation("rt-lineage", "a-ord-amount", "a-rev-revenue")
	f.addRelation("rt-lineage", "a-rev", "a-report")
	f.addRelation("rt-represents", "a-orders", "a-term-order")
	f.addRelation("rt-represents", "a-ord-amount", "a-term-rev")
	f.addRelation("rt-represents", "a-rev", "a-term-rev")
	f.addRelation("rt-related", "a-term-order", "a-term-rev")
	f.addRelation("rt-groups", "a-db", "a-raw")
	return f
}

func shopConfig(base string) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{
		"url": base, "username": "marmot", "password": "secret", "zone": "cz",
		"communities":             []any{"Finance", "data office"},
		"connection_technologies": map[string]any{"snowflake_prod": "snowflake"},
		"connection_zones":        map[string]any{"SNOWFLAKE_PROD": "prod"},
		"attach_only":             false,
	}
}

func discover(t *testing.T, f *fakeCollibra, cfg pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := (&Source{}).Discover(context.Background(), cfg)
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

func TestDiscover_Shop(t *testing.T) {
	f := shopFake()
	srv := f.server(t)
	res := discover(t, f, shopConfig(srv.URL))
	assets := byMRN(res)

	legacyMRN := "mrn://asset/table/collibra@cz/data-office.finance.snowflake-catalog.legacy_dw>sales>public>invoices"
	reportMRN := "mrn://asset/report/collibra@cz/data-office.reports.revenue-dashboard"
	want := []string{
		"mrn://asset/community/collibra@cz/data-office",
		"mrn://asset/community/collibra@cz/data-office.finance",
		"mrn://asset/community/collibra@cz/data-office.people",
		"mrn://asset/domain/collibra@cz/data-office.finance.snowflake-catalog",
		"mrn://asset/domain/collibra@cz/data-office.finance.business-glossary",
		"mrn://asset/domain/collibra@cz/data-office.reports",
		"mrn://asset/domain/collibra@cz/data-office.people.people-data",
		dbMRN, rawMRN, martMRN, ordersMRN, revenueMRN, legacyMRN, reportMRN,
		"mrn://asset/table/snowflake@prod/hr.public.staff",
	}
	var got []string
	for m := range assets {
		got = append(got, m)
	}
	assert.ElementsMatch(t, want, got)

	orders := assets[ordersMRN]
	assert.Equal(t, "ORDERS", *orders.Name)
	assert.Equal(t, "Table", orders.Type)
	assert.Equal(t, []string{"Snowflake"}, orders.Providers)
	assert.Equal(t, "Every order placed in the shop & its total", *orders.Description)
	assert.Equal(t, []string{"certified", "pii"}, orders.Tags)
	assert.False(t, orders.AttachOnly)
	assert.Equal(t, []string{"Jane Doe"}, orders.Metadata["owners"])
	meta := orders.Metadata["collibra"].(map[string]any)
	assert.Equal(t, map[string]any{
		"id": "a-orders", "type": "Snowflake Table", "full_name": "snowflake_prod>ANALYTICS>RAW>ORDERS",
		"domain": "Snowflake Catalog", "community": "Data Office/Finance", "status": "Accepted",
		"attributes":       map[string]any{"Retention Period": "7 years", "Personal Data": true},
		"responsibilities": map[string][]string{"Owner": {"Jane Doe"}, "Steward": {"Data Platform"}},
	}, meta)
	var colList []pluginsdk.Column
	require.NoError(t, json.Unmarshal([]byte(orders.Schema["columns"]), &colList))
	assert.Equal(t, []pluginsdk.Column{
		{Name: "ID", DataType: "NUMBER(38,0)", Nullable: false, PrimaryKey: true},
		{Name: "CUSTOMER_ID", DataType: "NUMBER(38,0)", Nullable: false},
		{Name: "AMOUNT", DataType: "NUMBER(10,2)", Nullable: true, Description: "Order total in euros"},
	}, colList)

	legacy := assets[legacyMRN]
	assert.Equal(t, []string{"Collibra"}, legacy.Providers)
	assert.Equal(t, "Table", legacy.Type)

	finance := assets["mrn://asset/community/collibra@cz/data-office.finance"]
	assert.Equal(t, []string{"Jane Doe"}, finance.Metadata["owners"])

	// No email address, user ID, phone number or secret appears anywhere in what the run sends.
	blob := dump(t, res)
	for _, leak := range []string{"jane.doe@example.com", "svc-edge", "ops@example.com", "u-jane", "u-svc", "+44", "abc123", "hunter2"} {
		assert.NotContains(t, blob, leak)
	}

	edges := map[string]pluginsdk.LineageEdge{}
	for _, e := range res.Lineage {
		edges[e.Source+" "+e.Type+" "+e.Target] = e
	}
	feeds := edges[ordersMRN+" FEEDS "+revenueMRN]
	assert.Equal(t, []pluginsdk.ColumnEdge{{FromColumns: []string{"AMOUNT"}, ToColumn: "REVENUE"}}, feeds.ColumnLineage)
	assert.Contains(t, edges, revenueMRN+" FEEDS "+reportMRN)
	assert.Contains(t, edges, dbMRN+" CONTAINS "+rawMRN)
	assert.Contains(t, edges, rawMRN+" CONTAINS "+ordersMRN)
	assert.Contains(t, edges, martMRN+" CONTAINS "+revenueMRN)
	assert.Contains(t, edges, "mrn://asset/domain/collibra@cz/data-office.reports CONTAINS "+reportMRN)
	assert.Contains(t, edges, "mrn://asset/community/collibra@cz/data-office CONTAINS mrn://asset/community/collibra@cz/data-office.finance")
	assert.Contains(t, edges, "mrn://asset/community/collibra@cz/data-office.finance CONTAINS mrn://asset/domain/collibra@cz/data-office.finance.snowflake-catalog")
	assert.NotContains(t, edges, "mrn://asset/domain/collibra@cz/data-office.finance.snowflake-catalog CONTAINS "+ordersMRN)
	assert.Len(t, res.Lineage, 14)

	terms := map[string]pluginsdk.GlossaryTerm{}
	for _, tm := range res.GlossaryTerms {
		terms[tm.Name] = tm
	}
	require.Len(t, terms, 5)
	assert.Equal(t, "", terms["Data Office"].Parent)
	assert.Equal(t, "Everything the data office governs", terms["Data Office"].Definition)
	assert.Equal(t, "Data Office", terms["Data Office.Finance"].Parent)
	assert.Equal(t, "Data Office.Finance", terms["Data Office.Finance.Business Glossary"].Parent)
	order := terms["Data Office.Finance.Business Glossary.Order"]
	assert.Equal(t, "Data Office.Finance.Business Glossary", order.Parent)
	assert.Equal(t, "A confirmed purchase by a customer", order.Definition)
	assert.Equal(t, "Orders are created at checkout", order.Description)
	assert.Equal(t, []string{"Data Office.Finance.Business Glossary.Revenue"}, order.RelatedTerms)
	assert.Equal(t, []string{ordersMRN}, order.AssetMRNs)
	assert.Equal(t, []string{"certified"}, order.Tags)
	assert.Equal(t, map[string]any{"Example": "Order 1001"}, order.Metadata["collibra"].(map[string]any)["attributes"])
	rev := terms["Data Office.Finance.Business Glossary.Revenue"]
	assert.Equal(t, []string{revenueMRN, ordersMRN}, rev.AssetMRNs)
	assert.Equal(t, []string{"Data Office.Finance.Business Glossary.Order"}, rev.RelatedTerms)
	assert.Empty(t, rev.Synonyms)

	// The groups relation type is neither lineage nor a glossary link, so its relations are never read.
	for _, r := range f.requests {
		assert.NotContains(t, r, "relationTypeId=rt-groups")
	}
}

func dump(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

func TestDiscover_AttachOnlyByDefault(t *testing.T) {
	f := shopFake()
	srv := f.server(t)
	cfg := shopConfig(srv.URL)
	delete(cfg, "attach_only")
	res := discover(t, f, cfg)
	for _, a := range res.Assets {
		native := a.Providers[0] == "Snowflake"
		assert.Equal(t, native, a.AttachOnly, *a.MRN)
	}
}

func TestDiscover_CommunityScopeAndTypes(t *testing.T) {
	f := shopFake()
	srv := f.server(t)
	cfg := shopConfig(srv.URL)
	cfg["communities"] = []any{"Finance"}
	cfg["asset_types"] = []any{"Report", "SnowflakeTable"}
	res := discover(t, f, cfg)
	var got []string
	for _, a := range res.Assets {
		got = append(got, *a.MRN)
	}
	assert.ElementsMatch(t, []string{
		"mrn://asset/community/collibra@cz/data-office.finance",
		"mrn://asset/domain/collibra@cz/data-office.finance.snowflake-catalog",
		"mrn://asset/domain/collibra@cz/data-office.finance.business-glossary",
		ordersMRN,
	}, got)
	assert.Empty(t, res.GlossaryTerms)
}

func TestDiscover_TechnologyFromAttribute(t *testing.T) {
	f := shopFake()
	f.attributes["a-db"] = append(f.attributes["a-db"], map[string]any{"id": "x", "type": named("at-tech", "Technology"), "value": "Snowflake"})
	srv := f.server(t)
	cfg := shopConfig(srv.URL)
	delete(cfg, "connection_technologies")
	res := discover(t, f, cfg)
	assets := byMRN(res)
	assert.Contains(t, assets, ordersMRN, "the table takes the technology of the database above it")
	assert.Contains(t, assets, dbMRN)
	assert.Contains(t, assets, "mrn://asset/table/collibra@cz/data-office.people.people-data.snowflake_prod>hr>public>staff", "another domain's table has no database with the attribute")
}

func TestDiscover_FailsOnAnyFailedRead(t *testing.T) {
	for _, path := range []string{"/assetTypes", "/communities", "/domains", "/assets", "/attributes", "/tags", "/responsibilities", "/userGroups/g-dp", "/relationTypes", "/relations"} {
		t.Run(path, func(t *testing.T) {
			f := shopFake()
			f.fail[path] = http.StatusInternalServerError
			srv := f.server(t)
			_, err := (&Source{}).Discover(context.Background(), shopConfig(srv.URL))
			require.Error(t, err)
		})
	}
}

func TestDiscover_TokenAuth(t *testing.T) {
	f := shopFake()
	srv := f.server(t)
	cfg := shopConfig(srv.URL)
	delete(cfg, "username")
	delete(cfg, "password")
	cfg["token"] = "jwt-token"
	discover(t, f, cfg)

	cfg["token"] = "wrong"
	_, err := (&Source{}).Discover(context.Background(), cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "check the credentials")
	assert.NotContains(t, err.Error(), "wrong")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"url": "https://acme.collibra.com"})
	require.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"url": "https://acme.collibra.com", "username": "u", "password": "p", "token": "t"})
	require.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"url": "not a url", "token": "t"})
	require.Error(t, err)

	cfg, err := parseConfig(pluginsdk.RawConfig{"url": "https://acme.collibra.com/rest/2.0/", "token": "t"})
	require.NoError(t, err)
	assert.Equal(t, "https://acme.collibra.com", cfg.URL)
	assert.True(t, cfg.AttachOnly)
	assert.True(t, cfg.IncludeColumns)
	assert.True(t, cfg.IncludeGlossary)
	assert.True(t, cfg.IncludeLineage)
	assert.Equal(t, "Technology", cfg.TechnologyAttribute)
	assert.Equal(t, []string{"is source for", "is source of", "feeds"}, cfg.LineageRoles)
	assert.Equal(t, []string{"is synonym of"}, cfg.SynonymRoles)
	assert.Equal(t, 60, cfg.TimeoutSeconds)

	cfg, err = parseConfig(pluginsdk.RawConfig{"url": "https://acme.collibra.com", "token": "t", "attach_only": false, "include_lineage": false})
	require.NoError(t, err)
	assert.False(t, cfg.AttachOnly)
	assert.False(t, cfg.IncludeLineage)
}

func TestPlainText(t *testing.T) {
	assert.Equal(t, "One & two", plainText("<p>One &amp;</p>\n<p>two</p>"))
	assert.Equal(t, "a < b", plainText("a &lt; b"))
	assert.Equal(t, "plain", plainText("  plain "))
	assert.True(t, strings.HasPrefix(plainText("<b>x</b> y"), "x"))
}

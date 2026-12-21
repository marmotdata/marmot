package atlas

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	ordersMRN  = "mrn://asset/table/hive@prod/shop.orders"
	revenueMRN = "mrn://asset/table/hive@prod/shop.daily_revenue"
	shopMRN    = "mrn://asset/database/hive@prod/shop"
)

// shopFake is a small Hive estate as Atlas's Hive hook records it: database shop with orders and daily_revenue, a process that reads one and writes the other, and its column lineage.
func shopFake() *fakeAtlas {
	f := newFake()
	orderCols := []map[string]any{
		hiveColumn("col-amount", "shop.orders", "amount", "decimal(10,2)", 2),
		hiveColumn("col-id", "shop.orders", "id", "bigint", 0),
		hiveColumn("col-cust", "shop.orders", "customer_id", "bigint", 1),
	}
	dt := hiveColumn("col-dt", "shop.orders", "dt", "string", 0)
	f.add(hiveDB("db-shop", "shop", "primary"))
	f.add(hiveTable("tbl-orders", "shop", "orders", "primary", orderCols, map[string]any{
		"description":     "Hook description",
		"userDescription": "Every order placed in the shop",
		"owner":           "jane.doe@example.com, hive",
		"parameters":      map[string]any{"transient_lastDdlTime": "1700000000", "numRows": "42", "orc.compress": "ZLIB", "fs.s3a.secret.key": "hunter2"},
		"rel:partitionKeys": []any{
			map[string]any{"guid": "col-dt", "typeName": "hive_column", "displayText": "dt"},
		},
		"rel:outputFromProcesses": []any{},
		"rel:inputToProcesses":    []any{ref("proc-rev", "hive_process", "shop.daily_revenue@primary:1700000000000")},
		"rel:meanings":            []any{map[string]any{"guid": "term-order", "typeName": "AtlasGlossaryTerm", "displayText": "Order"}},
	}), append(orderCols, dt)...)
	f.entities["tbl-orders"]["classifications"] = []any{
		map[string]any{"typeName": "PII", "entityGuid": "tbl-orders"},
		map[string]any{"typeName": "Propagated", "entityGuid": "tbl-upstream"},
	}
	f.entities["tbl-orders"]["labels"] = []any{"finance"}
	f.entities["tbl-orders"]["businessAttributes"] = map[string]any{
		"Governance": map[string]any{"steward_team": "Data Platform", "api_token": "abc123", "source_url": "jdbc://svc:pw@host/db"},
		"Secrets":    map[string]any{"value": "x"},
	}
	f.entities["tbl-orders"]["customAttributes"] = map[string]any{"cost_centre": "CC-42", "password": "hunter2"}

	revCols := []map[string]any{hiveColumn("col-rev-total", "shop.daily_revenue", "total", "decimal(12,2)", 0)}
	f.add(hiveTable("tbl-rev", "shop", "daily_revenue", "primary", revCols, map[string]any{
		"rel:outputFromProcesses": []any{ref("proc-rev", "hive_process", "shop.daily_revenue@primary:1700000000000")},
	}), revCols...)

	f.add(map[string]any{
		"guid": "proc-rev", "typeName": "hive_process", "status": "ACTIVE",
		"attributes": map[string]any{
			"qualifiedName": "shop.daily_revenue@primary:1700000000000", "name": "daily revenue",
			"inputs":    []any{ref("tbl-orders", "hive_table", "shop.orders@primary")},
			"outputs":   []any{ref("tbl-rev", "hive_table", "shop.daily_revenue@primary")},
			"startTime": 1700000000000, "endTime": 1700000005000, "queryText": "INSERT OVERWRITE ...",
		},
		"relationshipAttributes": map[string]any{"columnLineages": []any{ref("cl-total", "hive_column_lineage", "shop.daily_revenue@primary:1700000000000:total")}},
	})
	f.add(map[string]any{
		"guid": "cl-total", "typeName": "hive_column_lineage", "status": "ACTIVE",
		"attributes": map[string]any{
			"qualifiedName": "shop.daily_revenue@primary:1700000000000:total", "name": "total",
			"inputs":           []any{ref("col-amount", "hive_column", "shop.orders.amount@primary")},
			"outputs":          []any{ref("col-rev-total", "hive_column", "shop.daily_revenue.total@primary")},
			"query":            ref("proc-rev", "hive_process", "shop.daily_revenue@primary:1700000000000"),
			"depenendencyType": "SIMPLE",
		},
	})
	f.atlasSearch["Asset"] = []string{"db-shop", "tbl-orders", "tbl-rev", "proc-rev", "cl-total", "col-id"}
	f.atlasSearch["hive_table"] = []string{"tbl-orders", "tbl-rev"}
	return f
}

var prodZones = pluginsdk.RawConfig{"system_zones": map[string]any{"primary": "prod"}}

func findAsset(r *pluginsdk.DiscoveryResult, m string) *pluginsdk.Asset {
	for i := range r.Assets {
		if *r.Assets[i].MRN == m {
			return &r.Assets[i]
		}
	}
	return nil
}

func findEdge(r *pluginsdk.DiscoveryResult, source, target, kind string) *pluginsdk.LineageEdge {
	for i := range r.Lineage {
		e := r.Lineage[i]
		if e.Source == source && e.Target == target && e.Type == kind {
			return &r.Lineage[i]
		}
	}
	return nil
}

func mrns(r *pluginsdk.DiscoveryResult) []string {
	out := make([]string, 0, len(r.Assets))
	for _, a := range r.Assets {
		out = append(out, *a.MRN)
	}
	return out
}

func TestDiscover_HiveTableLandsOnTheHivePluginsAsset(t *testing.T) {
	f := shopFake()
	res := discoverAtlas(t, f, prodZones)

	orders := findAsset(res, ordersMRN)
	require.NotNil(t, orders, "%v", mrns(res))
	assert.Equal(t, "Table", orders.Type)
	assert.Equal(t, []string{"Hive"}, orders.Providers)
	assert.Equal(t, "orders", *orders.Name)
	assert.Equal(t, "Every order placed in the shop", *orders.Description, "a description a person wrote wins over the hook's")
	assert.Equal(t, []string{"PII", "finance"}, orders.Tags, "a propagated classification stays on the entity it was assigned to")
	assert.False(t, orders.AttachOnly)

	assert.Equal(t, []string{"hive"}, orders.Metadata["owners"], "an email address is never recorded")
	prov := orders.Metadata["atlas"].(map[string]any)
	assert.Equal(t, "hive_table", prov["type_name"])
	assert.Equal(t, "shop.orders@primary", prov["qualified_name"])
	assert.Equal(t, "tbl-orders", prov["guid"])
	assert.Equal(t, "primary", prov["cluster"])
	assert.Equal(t, "MANAGED_TABLE", prov["table_type"])
	assert.Equal(t, map[string]string{"orc.compress": "ZLIB"}, prov["parameters"], "statistics and credentials are left out")
	assert.Equal(t, map[string]map[string]any{"Governance": {"steward_team": "Data Platform"}}, prov["business_metadata"])
	assert.Equal(t, map[string]string{"cost_centre": "CC-42"}, prov["custom_attributes"])

	var cols []pluginsdk.Column
	require.NoError(t, json.Unmarshal([]byte(orders.Schema["columns"]), &cols))
	names := []string{}
	for _, c := range cols {
		names = append(names, c.Name)
	}
	assert.Equal(t, []string{"id", "customer_id", "amount", "dt"}, names, "ordered by position, partition keys last")
	assert.Equal(t, "decimal(10,2)", cols[2].DataType)
	assert.Equal(t, "amount column", cols[2].Description)
	assert.True(t, cols[2].Nullable)

	db := findAsset(res, shopMRN)
	require.NotNil(t, db)
	assert.Equal(t, "Database", db.Type)
	assert.Equal(t, []string{"etl_svc"}, db.Metadata["owners"])
	assert.NotNil(t, findEdge(res, shopMRN, ordersMRN, "CONTAINS"))
	assert.NotNil(t, findEdge(res, shopMRN, revenueMRN, "CONTAINS"))

	all, err := json.Marshal(res)
	require.NoError(t, err)
	for _, secret := range []string{"jane.doe", "hunter2", "abc123", "svc:pw"} {
		assert.NotContains(t, string(all), secret)
	}

	// Columns found by the search are part of their table, never assets.
	for _, m := range mrns(res) {
		assert.NotContains(t, m, "column")
	}

	for _, r := range f.requests {
		assert.Equal(t, "Basic "+base64.StdEncoding.EncodeToString([]byte("marmot:s3cret")), r.auth)
	}
	search := f.requestsTo("/search/basic")
	require.Len(t, search, 1)
	assert.Equal(t, "Asset", search[0].body["typeName"])
	assert.Equal(t, true, search[0].body["excludeDeletedEntities"])
	assert.Equal(t, true, search[0].body["includeSubTypes"])
}

func TestDiscover_ProcessesBecomeAssetsBetweenTheirInputsAndOutputs(t *testing.T) {
	f := shopFake()
	// Only tables are in scope; the process is found through their relationships.
	res := discoverAtlas(t, f, pluginsdk.RawConfig{"system_zones": map[string]any{"primary": "prod"}, "type_names": []string{"hive_table"}, "zone": "lake"})

	proc := "mrn://asset/process/atlas@lake/shop.daily_revenue@primary:1700000000000"
	p := findAsset(res, proc)
	require.NotNil(t, p, "%v", mrns(res))
	assert.Equal(t, "Process", p.Type)
	assert.Equal(t, []string{"Atlas"}, p.Providers)
	assert.Equal(t, "daily revenue", *p.Name)
	prov := p.Metadata["atlas"].(map[string]any)
	assert.Equal(t, 1, prov["input_count"])
	assert.NotContains(t, prov, "startTime")

	assert.NotNil(t, findEdge(res, ordersMRN, proc, "FEEDS"))
	assert.NotNil(t, findEdge(res, proc, revenueMRN, "PRODUCES"))
	col := findEdge(res, ordersMRN, revenueMRN, "DEPENDS_ON")
	require.NotNil(t, col, "column lineage rides on a DEPENDS_ON edge: %v", res.Lineage)
	assert.Equal(t, proc, col.JobMRN)
	assert.Equal(t, []pluginsdk.ColumnEdge{{FromColumns: []string{"amount"}, ToColumn: "total"}}, col.ColumnLineage)
	// The database is out of scope, so there is no asset and no CONTAINS edge to it.
	assert.Nil(t, findAsset(res, shopMRN))
	assert.Nil(t, findEdge(res, shopMRN, ordersMRN, "CONTAINS"))
}

func TestDiscover_WithoutProcessesLineageRunsStraightThrough(t *testing.T) {
	res := discoverAtlas(t, shopFake(), pluginsdk.RawConfig{"system_zones": map[string]any{"primary": "prod"}, "include_processes": false})
	for _, a := range res.Assets {
		assert.NotEqual(t, "Process", a.Type)
	}
	e := findEdge(res, ordersMRN, revenueMRN, "DEPENDS_ON")
	require.NotNil(t, e)
	assert.Empty(t, e.JobMRN)
	assert.Equal(t, []pluginsdk.ColumnEdge{{FromColumns: []string{"amount"}, ToColumn: "total"}}, e.ColumnLineage)
	for _, l := range res.Lineage {
		assert.Contains(t, []string{"CONTAINS", "DEPENDS_ON"}, l.Type)
	}
}

func TestDiscover_LineageAndColumnsCanBeTurnedOff(t *testing.T) {
	f := shopFake()
	res := discoverAtlas(t, f, pluginsdk.RawConfig{"system_zones": map[string]any{"primary": "prod"}, "include_lineage": false, "include_columns": false, "include_glossary": false})
	for _, l := range res.Lineage {
		assert.Equal(t, "CONTAINS", l.Type)
	}
	assert.Empty(t, findAsset(res, ordersMRN).Schema)
	assert.Empty(t, f.requestsTo("/glossary"))
}

func TestDiscover_WithoutAZoneNativeMRNsTakeNone(t *testing.T) {
	res := discoverAtlas(t, shopFake(), pluginsdk.RawConfig{"zone": "lake"})
	assert.NotNil(t, findAsset(res, "mrn://asset/table/hive/shop.orders"), "a Hive cluster name is no host, so without system_zones the default zone is used: %v", mrns(res))
	assert.NotNil(t, findAsset(res, "mrn://asset/process/atlas@lake/shop.daily_revenue@primary:1700000000000"), "the catalog's own assets take the pipeline zone")
}

// attach_only makes entities of systems with a native plugin enrich that plugin's assets only; the catalog's own assets are still created.
func TestDiscover_AttachOnly(t *testing.T) {
	res := discoverAtlas(t, shopFake(), pluginsdk.RawConfig{"system_zones": map[string]any{"primary": "prod"}, "attach_only": true})
	require.NotEmpty(t, res.Assets)
	for _, a := range res.Assets {
		assert.Equal(t, a.Type != "Process", a.AttachOnly, *a.MRN)
	}
}

func TestDiscover_UnknownTypesStayUnderAtlas(t *testing.T) {
	f := newFake()
	f.add(map[string]any{"guid": "hb-1", "typeName": "hbase_table", "status": "ACTIVE", "attributes": map[string]any{"qualifiedName": "default:events@primary", "name": "events", "description": "Click events"}})
	f.add(map[string]any{"guid": "gone", "typeName": "hbase_table", "status": "DELETED", "attributes": map[string]any{"qualifiedName": "default:old@primary", "name": "old"}})
	f.atlasSearch["hbase_table"] = []string{"hb-1", "gone"}
	res := discoverAtlas(t, f, pluginsdk.RawConfig{"type_names": []string{"hbase_table"}, "include_glossary": false})
	require.Len(t, res.Assets, 1, "a deleted entity is not imported")
	a := res.Assets[0]
	assert.Equal(t, "mrn://asset/table/atlas/default:events@primary", *a.MRN)
	assert.Equal(t, "Table", a.Type)
	assert.Equal(t, []string{"Atlas"}, a.Providers)
}

func TestDiscover_Glossary(t *testing.T) {
	f := shopFake()
	f.glossaries = []map[string]any{
		{"guid": "g-sales", "name": "Sales", "qualifiedName": "Sales", "shortDescription": "Sales terms"},
		{"guid": "g-hr", "name": "HR", "qualifiedName": "HR"},
	}
	f.categories["g-sales"] = []map[string]any{
		{"guid": "cat-commerce", "name": "Commerce", "qualifiedName": "Commerce@Sales"},
		{"guid": "cat-orders", "name": "Orders", "qualifiedName": "Commerce.Orders@Sales", "parentCategory": map[string]any{"categoryGuid": "cat-commerce"}},
	}
	f.terms["g-sales"] = []map[string]any{
		{
			"guid": "term-order", "name": "Order", "qualifiedName": "Order@Sales", "shortDescription": "A customer's request to buy",
			"longDescription": "An order holds one or more lines.", "abbreviation": "ORD", "status": "Approved",
			"categories":       []any{map[string]any{"categoryGuid": "cat-orders"}},
			"seeAlso":          []any{map[string]any{"termGuid": "term-revenue", "displayText": "Revenue"}},
			"synonyms":         []any{map[string]any{"termGuid": "term-purchase", "displayText": "Purchase"}},
			"assignedEntities": []any{ref("tbl-rev", "hive_table", "shop.daily_revenue@primary"), ref("not-read", "kafka_topic", "orders@primary")},
		},
		{"guid": "term-revenue", "name": "Revenue", "qualifiedName": "Revenue@Sales", "shortDescription": "Money earned"},
		{"guid": "term-purchase", "name": "Purchase", "qualifiedName": "Purchase@Sales", "shortDescription": "Buying something"},
	}
	res := discoverAtlas(t, f, pluginsdk.RawConfig{"system_zones": map[string]any{"primary": "prod"}, "glossaries": []string{"Sales"}})

	byName := map[string]pluginsdk.GlossaryTerm{}
	for _, term := range res.GlossaryTerms {
		byName[term.Name] = term
	}
	require.Contains(t, byName, "Sales")
	assert.NotContains(t, byName, "HR", "only the configured glossaries")
	assert.Equal(t, "Sales terms", byName["Sales"].Definition)
	assert.Equal(t, "Sales", byName["Sales.Commerce"].Parent)
	assert.Equal(t, "Sales.Commerce", byName["Sales.Commerce.Orders"].Parent)

	order := byName["Sales.Order"]
	assert.Equal(t, "Sales.Commerce.Orders", order.Parent)
	assert.Equal(t, "A customer's request to buy", order.Definition)
	assert.Equal(t, "An order holds one or more lines.", order.Description)
	assert.Equal(t, []string{"Sales.Revenue", "Sales.Purchase"}, order.RelatedTerms)
	assert.Equal(t, []string{"Purchase"}, order.Synonyms)
	assert.Equal(t, "ORD", order.Metadata["abbreviation"])
	assert.Equal(t, "Approved", order.Metadata["status"])
	// From the table's meanings, the term's assigned entities, and a topic the run did not read, named from its type and qualifiedName.
	assert.Equal(t, []string{"mrn://asset/table/hive@prod/shop.daily_revenue", ordersMRN, "mrn://asset/topic/kafka@prod/orders"}, order.AssetMRNs)
	assert.Equal(t, "Sales", byName["Sales.Revenue"].Parent)
}

func TestDiscover_FailedReadsFailTheRun(t *testing.T) {
	for _, path := range []string{"/api/atlas/v2/search/basic", "/api/atlas/v2/entity/bulk", "/api/atlas/v2/glossary"} {
		t.Run(path, func(t *testing.T) {
			f := shopFake()
			f.fail[path] = http.StatusInternalServerError
			_, err := discoverAtlasErr(t, f, nil)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "boom", "the server's error body is not passed on")
		})
	}
}

func TestDiscover_SearchQueryIsPassedOn(t *testing.T) {
	f := shopFake()
	f.atlasSearch["hive_db"] = []string{"db-shop"}
	discoverAtlas(t, f, pluginsdk.RawConfig{"type_names": []string{"hive_table", "hive_db"}, "search_query": "shop", "include_glossary": false})
	search := f.requestsTo("/search/basic")
	require.Len(t, search, 2)
	assert.Equal(t, "hive_table", search[0].body["typeName"])
	assert.Equal(t, "hive_db", search[1].body["typeName"])
	assert.Equal(t, "shop", search[0].body["query"])
}

func TestValidate(t *testing.T) {
	cases := map[string]struct {
		raw     pluginsdk.RawConfig
		wantErr string
	}{
		"atlas":                                 {pluginsdk.RawConfig{"url": "http://atlas:21000"}, ""},
		"atlas needs a url":                     {pluginsdk.RawConfig{}, "url"},
		"atlas password without a user":         {pluginsdk.RawConfig{"url": "http://atlas:21000", "password": "x"}, "password"},
		"purview":                               {pluginsdk.RawConfig{"flavor": "purview", "account": "contoso", "tenant_id": "contoso.onmicrosoft.com", "client_id": "id", "client_secret": "s"}, ""},
		"purview account is a name, not a host": {pluginsdk.RawConfig{"flavor": "purview", "account": "evil.example.com/x", "tenant_id": "t", "client_id": "id", "client_secret": "s"}, "account"},
		"purview needs a secret":                {pluginsdk.RawConfig{"flavor": "purview", "account": "contoso", "tenant_id": "t", "client_id": "id"}, "client_secret"},
		"unknown flavor":                        {pluginsdk.RawConfig{"flavor": "collibra", "url": "http://x"}, "flavor must be one of"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := (&Source{}).Validate(tc.raw)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

func TestValidate_Defaults(t *testing.T) {
	cfg, err := parseConfig(pluginsdk.RawConfig{"url": "http://atlas:21000/"})
	require.NoError(t, err)
	assert.Equal(t, "atlas", cfg.Flavor)
	assert.Equal(t, "http://atlas:21000", cfg.URL)
	assert.True(t, cfg.IncludeColumns)
	assert.True(t, cfg.IncludeLineage)
	assert.True(t, cfg.IncludeProcesses)
	assert.True(t, cfg.IncludeGlossary)
	assert.False(t, cfg.AttachOnly)
	assert.Equal(t, 60, cfg.TimeoutSeconds)

	cfg, err = parseConfig(pluginsdk.RawConfig{"url": "http://atlas:21000", "include_columns": false})
	require.NoError(t, err)
	assert.False(t, cfg.IncludeColumns, "an explicit false is kept")
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, "atlas", m.ID)
	assert.True(t, m.Federates)
	assert.NotEmpty(t, m.MarmotVersion)
	_, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{})
	require.Error(t, err)
}

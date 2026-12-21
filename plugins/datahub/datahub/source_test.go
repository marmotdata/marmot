package datahub

import (
	"encoding/json"
	"sort"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	mOrders    = "mrn://asset/table/snowflake@prod/analytics.public.orders"
	mSummary   = "mrn://asset/view/snowflake@prod/analytics.public.order_summary"
	mRawCust   = "mrn://asset/table/snowflake@prod/raw.public.customers"
	mDBTModel  = "mrn://asset/model/dbt@prod/analytics.public.customers"
	mBucket    = "mrn://asset/bucket/s3@prod/landing-bucket"
	mTopic     = "mrn://asset/topic/kafka@prod/orders.v1"
	mLookView  = "mrn://asset/lookml-view/looker@prod/shop.orders"
	mTeradata  = "mrn://asset/table/datahub/teradata.sales.orders"
	mDatabase  = "mrn://asset/database/snowflake@prod/analytics"
	mSchema    = "mrn://asset/schema/snowflake@prod/analytics.public"
	mDashboard = "mrn://asset/dashboard/looker/7"
	mTile      = "mrn://asset/chart/looker/7.42"
	mLook      = "mrn://asset/look/looker/5"
	mFlow      = "mrn://asset/pipeline/airflow@prod/load_orders"
	mJob       = "mrn://asset/task/airflow@prod/load_orders.load"
	mModel     = "mrn://asset/model/datahub@prod/mlflow.churn"
)

func TestDiscoverAssets(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, nil)

	var mrns []string
	for _, a := range result.Assets {
		mrns = append(mrns, *a.MRN)
	}
	assert.ElementsMatch(t, []string{
		mDatabase, mSchema, mOrders, mSummary, mRawCust, mDBTModel, mBucket, mTopic, mLookView, mTeradata,
		mDashboard, mTile, mLook, mFlow, mJob, mModel,
	}, mrns)

	// Both pages of datasets were read, the second by its scroll id.
	calls := f.calls(opDatasets)
	require.Len(t, calls, 2)
	assert.Equal(t, "dXNlcjpwYWdlLTI=", calls[1].Variables["input"].(map[string]any)["scrollId"])
}

func TestDiscoverDataset(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, nil)

	orders := assetByMRN(result, mOrders)
	require.NotNil(t, orders)
	assert.Equal(t, "orders", *orders.Name)
	assert.Equal(t, "Table", orders.Type)
	assert.Equal(t, []string{"Snowflake"}, orders.Providers)
	// The description someone edited in DataHub wins over the ingested one.
	assert.Equal(t, "Every order placed in the web shop", *orders.Description)
	assert.Equal(t, []string{"Tier1"}, orders.Tags)
	assert.Equal(t, []string{"Sales.Customer"}, orders.Terms)
	assert.Equal(t, []string{"Alice Smith", "Data Engineering"}, orders.Metadata["owners"])
	assert.Equal(t, "Commerce", orders.Metadata["domain"])
	assert.Equal(t, []string{"Sales.Customer"}, orders.Metadata["glossary_terms"])
	assert.Equal(t, 3, orders.Metadata["column_count"])
	assert.Equal(t, []string{"order_id"}, orders.Metadata["primary_key"])

	dh := orders.Metadata["datahub"].(map[string]any)
	assert.Equal(t, "urn:li:dataset:(urn:li:dataPlatform:snowflake,analytics.public.orders,PROD)", dh["urn"])
	assert.Equal(t, "snowflake", dh["platform"])
	assert.Equal(t, "PROD", dh["env"])
	assert.Equal(t, "ANALYTICS.PUBLIC.ORDERS", dh["qualified_name"])
	assert.Equal(t, map[string]string{"table_type": "BASE TABLE"}, dh["custom_properties"])
	assert.Equal(t, f.server.URL+"/dataset/urn:li:dataset:%28urn:li:dataPlatform:snowflake%2Canalytics.public.orders%2CPROD%29", dh["url"])
	require.Len(t, orders.ExternalLinks, 1)
	assert.Equal(t, "DataHub", orders.ExternalLinks[0].Name)
	require.Len(t, orders.Sources, 1)
	assert.Equal(t, "DataHub", orders.Sources[0].Name)
	assert.Equal(t, 2, orders.Sources[0].Priority)

	var columns []map[string]any
	require.NoError(t, json.Unmarshal([]byte(orders.Schema["columns"]), &columns))
	assert.Equal(t, []map[string]any{
		{"column_name": "order_id", "data_type": "NUMBER(38,0)", "is_nullable": false, "comment": "Order key", "is_primary_key": true},
		{"column_name": "customer_id", "data_type": "NUMBER(38,0)", "is_nullable": true, "is_primary_key": false, "tags": []any{"PII"}},
		{"column_name": "amount", "data_type": "NUMBER(12,2)", "is_nullable": true, "comment": "Order total in euros", "is_primary_key": false, "tags": []any{"Finance"}},
	}, columns)

	// Version 2 field paths lose their type annotations.
	topic := assetByMRN(result, mTopic)
	require.NotNil(t, topic)
	require.NoError(t, json.Unmarshal([]byte(topic.Schema["columns"]), &columns))
	assert.Equal(t, "id", columns[0]["column_name"])
	assert.Equal(t, "address.city", columns[1]["column_name"])
	assert.Equal(t, "eu", topic.Metadata["datahub"].(map[string]any)["platform_instance"])
}

func TestDiscoverFoldsObjectPathsIntoTheBucket(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, nil)

	bucket := assetByMRN(result, mBucket)
	require.NotNil(t, bucket)
	assert.Equal(t, "landing-bucket", *bucket.Name)
	assert.Nil(t, bucket.Description, "the path's description does not describe the bucket")
	assert.Empty(t, bucket.Schema)

	result = discover(t, f, map[string]any{"include_object_paths": true})
	assert.Nil(t, assetByMRN(result, mBucket))
	object := assetByMRN(result, "mrn://asset/object/s3@prod/landing-bucket.orders.2026")
	require.NotNil(t, object)
	assert.Equal(t, "Raw order drops", *object.Description)
}

func TestDiscoverDBTSourceIsItsWarehouseTable(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, nil)
	assert.Nil(t, assetByMRN(result, "mrn://asset/source/dbt@prod/raw.public.customers"))
	assert.Contains(t, edgeSet(result), mRawCust+" DEPENDS_ON "+mDBTModel)
}

func TestDiscoverOtherKinds(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, nil)

	db := assetByMRN(result, mDatabase)
	require.NotNil(t, db)
	assert.Equal(t, "ANALYTICS", *db.Name)
	assert.Equal(t, "Database", db.Type)

	dash := assetByMRN(result, mDashboard)
	require.NotNil(t, dash)
	assert.Equal(t, "Order overview", *dash.Name)
	assert.Equal(t, 1, dash.Metadata["chart_count"])
	require.Len(t, dash.ExternalLinks, 2)
	assert.Equal(t, "Open in Looker", dash.ExternalLinks[1].Name)

	tile := assetByMRN(result, mTile)
	require.NotNil(t, tile)
	assert.Equal(t, "LINE", tile.Metadata["chart_type"])

	job := assetByMRN(result, mJob)
	require.NotNil(t, job)
	assert.Equal(t, "Task", job.Type)
	assert.Equal(t, []string{"hourly"}, job.Tags)
	assert.Equal(t, "load_orders", job.Metadata["flow"])

	model := assetByMRN(result, mModel)
	require.NotNil(t, model)
	assert.Equal(t, []string{"DataHub"}, model.Providers)
	assert.Equal(t, "classifier", model.Metadata["model_type"])
}

func edgeSet(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	sort.Strings(out)
	return out
}

func TestDiscoverLineage(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, nil)

	assert.ElementsMatch(t, []string{
		mDatabase + " CONTAINS " + mSchema,
		mSchema + " CONTAINS " + mOrders,
		mSchema + " CONTAINS " + mSummary,
		mDashboard + " CONTAINS " + mTile,
		mFlow + " CONTAINS " + mJob,
		mJob + " PRODUCES " + mOrders,
		mOrders + " DEPENDS_ON " + mSummary,
		mRawCust + " DEPENDS_ON " + mDBTModel,
		mTile + " DEPENDS_ON " + mDashboard,
		mLookView + " DEPENDS_ON " + mTile,
		mBucket + " FEEDS " + mJob,
		mRawCust + " FEEDS " + mJob,
		mRawCust + " DEPENDS_ON " + mOrders,
		mOrders + " DEPENDS_ON " + mModel,
	}, edgeSet(result))

	for _, e := range result.Lineage {
		switch {
		case e.Source == mOrders && e.Target == mSummary:
			assert.Equal(t, []pluginsdk.ColumnEdge{
				{FromColumns: []string{"amount"}, ToColumn: "total", Transform: "SUM"},
				{FromColumns: []string{"order_id"}, ToColumn: "order_date"},
			}, e.ColumnLineage)
			assert.Empty(t, e.JobMRN)
		case e.Source == mRawCust && e.Target == mOrders:
			// The job's column lineage between its input and output.
			assert.Equal(t, mJob, e.JobMRN)
			assert.Equal(t, []pluginsdk.ColumnEdge{{FromColumns: []string{"id"}, ToColumn: "customer_id", Transform: "IDENTITY"}}, e.ColumnLineage)
		}
	}

	// Without lineage only the structure remains, and DataHub is not asked for it.
	result = discover(t, f, map[string]any{"include_lineage": false})
	for _, e := range result.Lineage {
		assert.Equal(t, "CONTAINS", e.Type)
	}
	for _, r := range f.calls(opDatasets)[2:] {
		assert.Equal(t, false, r.Variables["withLineage"])
	}
}

func TestDiscoverLineagePages(t *testing.T) {
	f := newFake(t)
	// The view reports two upstreams but the first page holds one, so the rest is read by opLineage.
	var page map[string]any
	require.NoError(t, json.Unmarshal(mustRead(t, "testdata/marmotDatasets.json"), &page))
	results := page["data"].(map[string]any)["scrollAcrossEntities"].(map[string]any)["searchResults"].([]any)
	summary := results[1].(map[string]any)["entity"].(map[string]any)
	summary["upstream"].(map[string]any)["total"] = 2
	raw, _ := json.Marshal(page)
	f.overrides[opDatasets] = string(raw)
	f.overrides[opLineage] = `{"data":{"entity":{"urn":"x","upstream":{"total":2,"relationships":[{"type":"DownstreamOf","entity":{"urn":"urn:li:dataset:(urn:li:dataPlatform:snowflake,raw.public.customers,PROD)","type":"DATASET"}}]}}}}`

	result := discover(t, f, nil)
	assert.Contains(t, edgeSet(result), mRawCust+" DEPENDS_ON "+mSummary)
	calls := f.calls(opLineage)
	require.Len(t, calls, 1)
	assert.Equal(t, float64(1), calls[0].Variables["start"])

	// A page that adds nothing fails the run instead of importing part of the graph.
	f.overrides[opLineage] = `{"data":{"entity":{"urn":"x","upstream":{"total":2,"relationships":[]}}}}`
	_, err := (&Source{}).Discover(t.Context(), f.config(nil))
	assert.Error(t, err)
}

func TestDiscoverGlossary(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, nil)
	require.Len(t, result.GlossaryTerms, 3)
	assert.Equal(t, "Sales", result.GlossaryTerms[0].Name)
	assert.Equal(t, "Terms the sales team uses", result.GlossaryTerms[0].Definition)
	assert.Empty(t, result.GlossaryTerms[0].Parent)
	assert.Equal(t, "Sales.Customer", result.GlossaryTerms[1].Name)
	assert.Equal(t, "Sales", result.GlossaryTerms[1].Parent)
	assert.Equal(t, "A person or company that has placed an order", result.GlossaryTerms[1].Definition)
	assert.Equal(t, []string{"Alice Smith"}, result.GlossaryTerms[1].Metadata["owners"])
	// Order comes later in the scroll than Customer and is still named; the retired term DataHub does not list is left out.
	assert.Equal(t, []string{"Sales.Order"}, result.GlossaryTerms[1].RelatedTerms)
	assert.Equal(t, "Sales.Order", result.GlossaryTerms[2].Name)
	assert.Empty(t, result.GlossaryTerms[2].RelatedTerms, "Marmot adds the other side of each link")

	// Without the glossary nothing is assigned, but the names still travel in metadata; terms can go on tags too.
	result = discover(t, f, map[string]any{"include_glossary": false, "glossary_terms_as_tags": true})
	assert.Empty(t, result.GlossaryTerms)
	orders := assetByMRN(result, mOrders)
	assert.Empty(t, orders.Terms)
	assert.Equal(t, []string{"Customer"}, orders.Metadata["glossary_terms"])
	assert.Equal(t, []string{"Tier1", "Customer"}, orders.Tags)
}

func TestDiscoverScope(t *testing.T) {
	f := newFake(t)

	result := discover(t, f, map[string]any{"platforms": []any{"looker"}})
	for _, a := range result.Assets {
		assert.Contains(t, []string{"Looker"}, a.Providers[0], *a.MRN)
	}
	input := f.calls(opDatasets)[0].Variables["input"].(map[string]any)
	assert.Equal(t, []any{map[string]any{"and": []any{map[string]any{"field": "platform", "values": []any{"urn:li:dataPlatform:looker"}}}}}, input["orFilters"])

	// A domain is filtered on by URN, whether it was named or given as a URN.
	result = discover(t, f, map[string]any{"domains": []any{"Commerce"}})
	assert.ElementsMatch(t, []string{mDatabase, mOrders}, mrnsOf(result))
	input = f.calls(opContainers)[1].Variables["input"].(map[string]any)
	assert.Equal(t, []any{map[string]any{"and": []any{map[string]any{"field": "domains", "values": []any{"urn:li:domain:commerce"}}}}}, input["orFilters"])

	_, err := (&Source{}).Discover(t.Context(), f.config(map[string]any{"domains": []any{"Nowhere"}}))
	assert.ErrorContains(t, err, `domain "Nowhere"`)

	// A container covers everything below it.
	result = discover(t, f, map[string]any{"containers": []any{"ANALYTICS"}})
	assert.ElementsMatch(t, []string{mDatabase, mSchema, mOrders, mSummary}, mrnsOf(result))
}

func mrnsOf(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, a := range result.Assets {
		out = append(out, *a.MRN)
	}
	return out
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	first := discover(t, f, nil)
	second := discover(t, f, nil)
	strip := func(r *pluginsdk.DiscoveryResult) {
		for i := range r.Assets {
			for j := range r.Assets[i].Sources {
				r.Assets[i].Sources[j].LastSyncAt = first.Assets[0].Sources[0].LastSyncAt
			}
		}
	}
	strip(second)
	assert.Equal(t, first, second)
}

func TestDiscoverFailsOnErrors(t *testing.T) {
	f := newFake(t)
	f.overrides[opCharts] = `{"errors":[{"message":"Unauthorized to perform this action"}],"data":null}`
	_, err := (&Source{}).Discover(t.Context(), f.config(nil))
	assert.ErrorContains(t, err, "Unauthorized to perform this action")

	_, err = (&Source{}).Discover(t.Context(), f.config(map[string]any{"token": "wrong"}))
	assert.ErrorContains(t, err, "refused the token")
}

func TestConfigDefaults(t *testing.T) {
	config, err := loadConfig(pluginsdk.RawConfig{"url": "https://datahub.example.com/api/v2/graphql", "token": "t"})
	require.NoError(t, err)
	assert.True(t, config.IncludeDatasets)
	assert.True(t, config.IncludeLineage)
	assert.True(t, config.LinkToDataHub)
	assert.False(t, config.IncludeObjectPaths)
	assert.Equal(t, 200, config.PageSize)
	assert.Equal(t, 2, config.SourcePriority)

	config, err = loadConfig(pluginsdk.RawConfig{"url": "https://datahub.example.com", "token": "t", "include_datasets": false})
	require.NoError(t, err)
	assert.False(t, config.IncludeDatasets)

	_, err = loadConfig(pluginsdk.RawConfig{"url": "https://datahub.example.com"})
	assert.Error(t, err)
}

func TestEndpoints(t *testing.T) {
	assert.Equal(t, "http://gms:8080/api/graphql", graphQLEndpoint("http://gms:8080/"))
	assert.Equal(t, "https://dh.example.com/api/v2/graphql", graphQLEndpoint("https://dh.example.com/api/v2/graphql"))
	assert.Equal(t, "https://dh.example.com", uiBase("https://dh.example.com/api/v2/graphql", ""))
	assert.Equal(t, "https://ui.example.com", uiBase("http://gms:8080", "https://ui.example.com/"))
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, "datahub", m.ID)
	assert.NotEmpty(t, m.MarmotVersion)
}

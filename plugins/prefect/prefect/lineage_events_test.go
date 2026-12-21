package prefect

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assetEventsFixture is what prefecthq/prefect:3.9.8 answered on /events/filter after a flow ran a @materialize("s3://lake/orders/daily.parquet", asset_deps=[postgres://db.example.com:5432/shop/public/orders]) task, newest first, with the flow id swapped for the fixture's.
const assetEventsFixture = `[
  {
    "occurred": "2026-12-21T12:15:40.350562Z",
    "event": "prefect.asset.materialization.succeeded",
    "resource": {"prefect.resource.id": "s3://lake/orders/daily.parquet"},
    "related": [
      {"prefect.resource.id": "postgres://db.example.com:5432/shop/public/orders", "prefect.resource.role": "asset"},
      {"prefect.resource.id": "prefect.flow-run.c10251d6-7e2b-4c4a-b982-a55c41e06f48", "prefect.resource.role": "flow-run", "prefect.resource.name": "upbeat-oriole"},
      {"prefect.resource.id": "prefect.task-run.01a29887-6737-7536-87ac-9bccc7cefc4d", "prefect.resource.role": "task-run", "prefect.resource.name": "write_daily-181"},
      {"prefect.resource.id": "prefect.flow.70fe693d-da43-4c8b-9435-64a7c8a5ac6b", "prefect.resource.role": "flow", "prefect.resource.name": "nightly-etl"}
    ],
    "payload": {},
    "id": "01a29887-673e-71ef-8352-2665d2491f42",
    "follows": null,
    "received": "2026-12-21T12:15:40.373085Z"
  },
  {
    "occurred": "2026-12-21T12:15:40.350442Z",
    "event": "prefect.asset.referenced",
    "resource": {"prefect.resource.id": "postgres://db.example.com:5432/shop/public/orders"},
    "related": [
      {"prefect.resource.id": "prefect.flow-run.c10251d6-7e2b-4c4a-b982-a55c41e06f48", "prefect.resource.role": "flow-run", "prefect.resource.name": "upbeat-oriole"},
      {"prefect.resource.id": "prefect.flow.70fe693d-da43-4c8b-9435-64a7c8a5ac6b", "prefect.resource.role": "flow", "prefect.resource.name": "nightly-etl"}
    ],
    "payload": {},
    "id": "01a29887-673e-744f-b9cc-4cf96cf85893",
    "follows": null,
    "received": "2026-12-21T12:15:40.372925Z"
  },
  {
    "occurred": "2026-12-20T12:15:40.350442Z",
    "event": "prefect.asset.referenced",
    "resource": {"prefect.resource.id": "databricks://adb-1.azuredatabricks.net/shop/sales/orders"},
    "related": [
      {"prefect.resource.id": "prefect.flow.70fe693d-da43-4c8b-9435-64a7c8a5ac6b", "prefect.resource.role": "flow", "prefect.resource.name": "nightly-etl"}
    ]
  }
]`

const nightlyPipeline = "mrn://asset/pipeline/prefect/nightly-etl"

func TestDiscover_DrawsLineageFromAssetEvents(t *testing.T) {
	fake := seededPrefect(t).withEvents(t, nightlyFlowID, assetEventsFixture)

	result := discover(t, fake, nil)

	// The same names plugins/s3, plugins/postgresql and plugins/databricks give these assets in their end to end fixtures.
	assert.True(t, hasEdge(result, nightlyPipeline, "mrn://asset/bucket/s3/lake", "PRODUCES"))
	assert.True(t, hasEdge(result, "mrn://asset/table/postgresql@host=db.example.com:5432/shop.public.orders", nightlyPipeline, "FEEDS"))
	assert.True(t, hasEdge(result, "mrn://asset/table/unity-catalog/shop.sales.orders", nightlyPipeline, "FEEDS"))

	// The materialization and the reference name the same upstream table once.
	count := 0
	for _, e := range result.Lineage {
		if e.Type == "FEEDS" || e.Type == "PRODUCES" {
			count++
		}
	}
	assert.Equal(t, 3, count)

	var filter map[string]any
	for _, body := range fake.filters("events") {
		f := body["filter"].(map[string]any)
		if ids := f["related"].(map[string]any)["id"].([]any); len(ids) == 1 && ids[0] == "prefect.flow."+nightlyFlowID {
			filter = f
		}
	}
	require.NotNil(t, filter, "no events filter for the nightly-etl flow")
	assert.ElementsMatch(t, []any{"prefect.asset.materialization.succeeded", "prefect.asset.referenced"}, filter["event"].(map[string]any)["name"])
	assert.NotEmpty(t, filter["occurred"].(map[string]any)["since"])
}

func TestDiscover_ReadsEveryPageOfAssetEventsFromTheConfiguredServer(t *testing.T) {
	// next_page names another host; the plugin takes only its token, or the third event would be lost.
	fake := seededPrefect(t).withEvents(t, nightlyFlowID, assetEventsFixture)
	fake.eventsPageSize = 1

	result := discover(t, fake, nil)

	assert.True(t, hasEdge(result, "mrn://asset/table/unity-catalog/shop.sales.orders", nightlyPipeline, "FEEDS"))
}

func TestDiscover_FailsWhenAssetEventsCannotBeRead(t *testing.T) {
	// Sending the flow without its asset lineage would withdraw the edges a previous run drew.
	fake := seededPrefect(t).withEvents(t, nightlyFlowID, assetEventsFixture)
	fake.failEvents = true

	_, err := (&Source{}).Discover(t.Context(), map[string]any{"host": fake.start(t)})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "asset events")
}

func TestDiscover_AsksForEventsOnceWhenTheServerHasNoEventsAPI(t *testing.T) {
	fake := seededPrefect(t)

	discover(t, fake, nil)

	assert.Equal(t, 1, fake.requestCount("events"))
}

// One test per asset key scheme, each against the MRN the owning plugin's end to end fixture expects.
func TestAssetKey_MapsToTheNativePluginsMRN(t *testing.T) {
	for key, want := range map[string]string{
		"postgres://pg.internal/pgshop/inventory/products":              "mrn://asset/table/postgresql@host=pg.internal:5432/pgshop.inventory.products",
		"postgresql://pg.internal:6543/pgshop/inventory/products":       "mrn://asset/table/postgresql@host=pg.internal:6543/pgshop.inventory.products",
		"mysql://my.internal/shop/customers":                            "mrn://asset/table/mysql@host=my.internal:3306/shop.customers",
		"mariadb://maria.internal/shop/customers":                       "mrn://asset/table/mariadb@host=maria.internal:3306/shop.customers",
		"clickhouse://ch.internal/shop/orders":                          "mrn://asset/table/clickhouse@host=ch.internal:9000/shop.orders",
		"redshift://rs.example.com/analytics/public/orders":             "mrn://asset/table/redshift@host=rs.example.com:5439/analytics.public.orders",
		"snowflake://acme.snowflakecomputing.com/ANALYTICS/MART/ORDERS": "mrn://asset/table/snowflake/analytics.mart.orders",
		"databricks://adb-1.azuredatabricks.net/shop/sales/orders":      "mrn://asset/table/unity-catalog/shop.sales.orders",
		"bigquery://e2e-project/sales/orders":                           "mrn://asset/table/bigquery/e2e-project.sales.orders",
		"s3://e2e-landing/orders/2026.json":                             "mrn://asset/bucket/s3/e2e-landing",
		"gs://e2e-raw/orders.parquet":                                   "mrn://asset/bucket/gcs/e2e-raw",
		"gcs://e2e-raw/orders.parquet":                                  "mrn://asset/bucket/gcs/e2e-raw",
	} {
		target, ok := parseAssetKey(key)
		require.True(t, ok, key)
		assert.Equal(t, want, target.MRN(), key)
	}
}

func TestAssetEventEdges_IgnoresOtherEvents(t *testing.T) {
	edges := assetEventEdges(nightlyPipeline, []assetEvent{{Event: "prefect.flow-run.Completed", Resource: map[string]string{"prefect.resource.id": "s3://lake/x"}}})
	assert.Empty(t, edges)
}

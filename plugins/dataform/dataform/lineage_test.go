package dataform

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const lineageLoc = "/v1/projects/acme-analytics/locations/us"

func link(name, src, dst string) map[string]any {
	return map[string]any{
		"name":   "projects/acme-analytics/locations/us/links/" + name,
		"source": map[string]any{"fullyQualifiedName": src}, "target": map[string]any{"fullyQualifiedName": dst},
		"startTime": "2026-12-01T00:00:00Z", "endTime": "2026-12-19T00:00:00Z",
	}
}

func process(id, display, sourceType string) map[string]any {
	return map[string]any{
		"name": "projects/acme-analytics/locations/us/processes/" + id, "displayName": display,
		"origin": map[string]any{"sourceType": sourceType, "name": "projects/acme-analytics/locations/us"},
	}
}

func withLineage(f *fake) {
	search := "POST " + lineageLoc + ":searchLinks"
	f.set(search+" target=bigquery:acme-analytics.staging.stg_orders", map[string]any{"links": []any{
		link("l1", "bigquery:acme-raw.shop.orders", "bigquery:acme-analytics.staging.stg_orders"),
	}})
	f.set(search+" source=bigquery:acme-analytics.marts.orders_v", map[string]any{"links": []any{
		link("l2", "bigquery:acme-analytics.marts.orders_v", "bigquery:acme-bi.reports.weekly"),
	}})
	f.set(search+" target=bigquery:acme-raw.shop.orders", map[string]any{"links": []any{
		link("l3", "bigquery:acme-raw.landing.orders_json", "bigquery:acme-raw.shop.orders"),
	}})
	f.set(search+" source=bigquery:acme-analytics.marts.fct_orders", map[string]any{"links": []any{
		link("l4", "bigquery:acme-analytics.marts.fct_orders", "gcs:acme-exports/orders.csv"),
	}})
	f.set("POST "+lineageLoc+":batchSearchLinkProcesses", map[string]any{"processLinks": []any{
		map[string]any{"process": "projects/acme-analytics/locations/us/processes/p-dataform", "links": []any{map[string]any{"link": "projects/acme-analytics/locations/us/links/l1"}}},
		map[string]any{"process": "projects/acme-analytics/locations/us/processes/p-weekly", "links": []any{map[string]any{"link": "projects/acme-analytics/locations/us/links/l2"}}},
	}})
	f.set("GET /v1/projects/acme-analytics/locations/us/processes/p-dataform", process("p-dataform", "Dataform stg_orders", "BIGQUERY"))
	f.set("GET /v1/projects/acme-analytics/locations/us/processes/p-weekly", process("p-weekly", "weekly report", "BIGQUERY"))
}

const (
	pDataform = "mrn://asset/process/data-lineage/acme-analytics.us.p-dataform"
	pWeekly   = "mrn://asset/process/data-lineage/acme-analytics.us.p-weekly"
	weekly    = "mrn://asset/table/bigquery/acme-bi.reports.weekly"
	ordersRaw = "mrn://asset/table/bigquery/acme-raw.landing.orders_json"
)

func TestDataLineageIsOptIn(t *testing.T) {
	f := newFake(t)
	withLineage(f)
	discover(t, f, nil)
	assert.Zero(t, f.count("POST "+lineageLoc+":searchLinks"))
}

func TestDataLineage(t *testing.T) {
	f := newFake(t)
	withLineage(f)
	res := discover(t, f, map[string]any{"use_data_lineage_api": true, "lineage_location": "us"})
	all := edges(res)
	// The link Dataform's own job made fills in the job of the edge the compilation already gave.
	assert.Contains(t, all, rawOrders+" DEPENDS_ON "+stgOrders+" job="+pDataform)
	assert.NotContains(t, all, rawOrders+" DEPENDS_ON "+stgOrders)
	// A job Dataform did not run, downstream of a view.
	assert.Contains(t, all, ordersView+" DEPENDS_ON "+weekly+" job="+pWeekly)
	// Upstream of a declared source, with no process recorded.
	assert.Contains(t, all, ordersRaw+" DEPENDS_ON "+rawOrders)
	// Cloud Storage is outside BigQuery and left out.
	for _, e := range all {
		assert.NotContains(t, e, "acme-exports")
	}
	assert.Len(t, all, 17+2)

	assets := byMRN(res)
	p := assets[pWeekly]
	require.NotNil(t, p.MRN)
	assert.Equal(t, "weekly report", *p.Name)
	assert.Equal(t, "Process", p.Type)
	assert.Equal(t, []string{"Data Lineage"}, p.Providers)
	assert.Equal(t, map[string]any{"process_id": "p-weekly", "project_id": testProject, "location": "us", "origin_source_type": "BIGQUERY", "origin_name": "projects/acme-analytics/locations/us"}, p.Metadata)
	assert.Contains(t, assets, pDataform)

	// Five built tables searched both ways, one declared source upstream only.
	assert.Equal(t, 11, f.count("POST "+lineageLoc+":searchLinks"))
	var req map[string]any
	require.NoError(t, json.Unmarshal([]byte(f.bodies["POST "+lineageLoc+":batchSearchLinkProcesses"]), &req))
	assert.Len(t, req["links"], 4)
}

func TestDataLineageIsBounded(t *testing.T) {
	f := newFake(t)
	withLineage(f)
	res := discover(t, f, map[string]any{"use_data_lineage_api": true, "lineage_location": "us", "max_lineage_links": 1})
	var req map[string]any
	require.NoError(t, json.Unmarshal([]byte(f.bodies["POST "+lineageLoc+":batchSearchLinkProcesses"]), &req))
	assert.Len(t, req["links"], 1)
	assert.Len(t, edges(res), 17)
}

func TestDataLineageFailureFailsTheRun(t *testing.T) {
	f := newFake(t)
	withLineage(f)
	f.failWith("POST "+lineageLoc+":batchSearchLinkProcesses", 403)
	_, err := f.source().Discover(context.Background(), baseConfig(map[string]any{"use_data_lineage_api": true, "lineage_location": "us"}))
	require.Error(t, err)
}

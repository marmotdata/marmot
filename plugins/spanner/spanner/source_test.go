package spanner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateDefaults(t *testing.T) {
	config, err := loadConfig(pluginsdk.RawConfig{"project_id": "acme"})
	require.NoError(t, err)
	assert.True(t, config.IncludeViews)
	assert.True(t, config.IncludeChangeStreams)
	assert.True(t, config.IncludeSequences)
	assert.True(t, config.IncludeForeignKeyEdge)

	config, err = loadConfig(pluginsdk.RawConfig{"project_id": "acme", "include_views": false, "include_sequences": false})
	require.NoError(t, err)
	assert.False(t, config.IncludeViews)
	assert.False(t, config.IncludeSequences)
	assert.True(t, config.IncludeChangeStreams)
}

func TestValidateRefuses(t *testing.T) {
	for name, raw := range map[string]pluginsdk.RawConfig{
		"no project":           {},
		"bad project":          {"project_id": "Acme Corp"},
		"bad instance":         {"project_id": "acme", "instances": []any{"Orders!"}},
		"bad database":         {"project_id": "acme", "databases": []any{"x"}},
		"bad query database":   {"project_id": "acme", "query_database": "a/b"},
		"emulator with key":    {"project_id": "acme", "emulator_host": "localhost:9010", "credentials": map[string]any{"credentials_json": "{}"}},
		"emulator with scheme": {"project_id": "acme", "emulator_host": "http://localhost:9010"},
		"bad allow entry":      {"project_id": "acme", "tools": map[string]any{"backup_databases": []any{"shop"}}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := (&Source{}).Validate(raw)
			assert.Error(t, err)
		})
	}
}

func TestQueryTarget(t *testing.T) {
	config, err := loadConfig(pluginsdk.RawConfig{"project_id": "acme", "instances": []any{"orders"}, "databases": []any{"shop"}})
	require.NoError(t, err)
	instance, database, err := config.queryTarget()
	require.NoError(t, err)
	assert.Equal(t, "orders", instance)
	assert.Equal(t, "shop", database)

	config, err = loadConfig(pluginsdk.RawConfig{"project_id": "acme", "instances": []any{"aa", "bb"}})
	require.NoError(t, err)
	_, _, err = config.queryTarget()
	assert.ErrorContains(t, err, "query_instance")
}

func discover(t *testing.T, f *fakeBackend, raw pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := f.source().Discover(context.Background(), raw)
	require.NoError(t, err)
	return res
}

func assetByMRN(t *testing.T, res *pluginsdk.DiscoveryResult, mrn string) pluginsdk.Asset {
	t.Helper()
	for _, a := range res.Assets {
		if *a.MRN == mrn {
			return a
		}
	}
	var have []string
	for _, a := range res.Assets {
		have = append(have, *a.MRN)
	}
	t.Fatalf("no asset %s in %s", mrn, strings.Join(have, ", "))
	return pluginsdk.Asset{}
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Type+" "+strings.TrimPrefix(e.Source, "mrn://asset/")+" -> "+strings.TrimPrefix(e.Target, "mrn://asset/"))
	}
	return out
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

func TestDiscoverGoogleSQL(t *testing.T) {
	f := newFake()
	res := discover(t, f, pluginsdk.RawConfig{"project_id": "acme", "databases": []any{"shop"}})

	instance := assetByMRN(t, res, "mrn://asset/instance/spanner/acme.orders")
	assert.Equal(t, map[string]any{
		"project_id": "acme", "instance_id": "orders", "emulator": false, "display_name": "Orders",
		"instance_config": "regional-europe-west1", "state": "READY", "edition": "STANDARD", "node_count": 1, "processing_units": 1000,
	}, instance.Metadata)
	require.Len(t, instance.ExternalLinks, 1)

	db := assetByMRN(t, res, "mrn://asset/database/spanner/acme.orders.shop")
	assert.Equal(t, map[string]any{
		"project_id": "acme", "instance_id": "orders", "database_id": "shop", "dialect": dialectGoogleSQL, "state": "READY",
		"version_retention_period": "2d", "drop_protection": false, "create_time": "2025-01-02T03:04:05Z", "encryption": "GOOGLE_DEFAULT_ENCRYPTION",
	}, db.Metadata)

	orders := assetByMRN(t, res, "mrn://asset/table/spanner/acme.orders.shop.orders")
	assert.Equal(t, "Orders", *orders.Name)
	assert.Equal(t, []string{"CustomerId", "OrderId"}, orders.Metadata["primary_key"])
	assert.Equal(t, "Customers", orders.Metadata["parent_table"])
	assert.Equal(t, "CASCADE", orders.Metadata["on_delete"])
	assert.Equal(t, "IN PARENT", orders.Metadata["interleave_type"])
	// The index Spanner manages for the foreign key is left out; storing columns are not key columns.
	assert.JSONEq(t, `[{"name":"OrdersByTotal","columns":["Total DESC"],"storing":["ProductId"],"unique":false,"null_filtered":false,"interleaved_in":"Customers"}]`, asJSON(t, orders.Metadata["indexes"]))
	assert.JSONEq(t, `[{"name":"FK_OrderProduct","columns":["ProductId"],"referenced_table":"Products","referenced_columns":["ProductId"],"on_delete":"NO ACTION","enforced":true}]`, asJSON(t, orders.Metadata["foreign_keys"]))
	assert.JSONEq(t, `[
		{"column_name":"CustomerId","data_type":"INT64","is_nullable":false,"is_primary_key":true},
		{"column_name":"OrderId","data_type":"INT64","is_nullable":false,"is_primary_key":true},
		{"column_name":"Total","data_type":"NUMERIC","is_nullable":true},
		{"column_name":"ProductId","data_type":"STRING(36)","is_nullable":true,"is_foreign_key":true}]`, orders.Schema["columns"])

	customers := assetByMRN(t, res, "mrn://asset/table/spanner/acme.orders.shop.customers")
	assert.Equal(t, "OLDER_THAN(CreatedAt, INTERVAL 30 DAY)", customers.Metadata["row_deletion_policy"])
	assert.JSONEq(t, `[
		{"column_name":"CustomerId","data_type":"INT64","is_nullable":false,"is_primary_key":true},
		{"column_name":"Tier","data_type":"STRING(10)","is_nullable":true,"default_expression":"'basic'"},
		{"column_name":"Upper","data_type":"STRING(10)","is_nullable":true,"generation_expression":"UPPER(Tier)"}]`, customers.Schema["columns"])

	view := assetByMRN(t, res, "mrn://asset/view/spanner/acme.orders.shop.bigorders")
	assert.Equal(t, "INVOKER", view.Metadata["security_type"])
	require.NotNil(t, view.Query)
	assert.Equal(t, "SELECT OrderId FROM Orders WHERE Total > 100", *view.Query)

	stream := assetByMRN(t, res, "mrn://asset/changestream/spanner/acme.orders.shop.everything")
	assert.Equal(t, true, stream.Metadata["all_tables"])
	assert.Equal(t, map[string]string{"retention_period": "36h"}, stream.Metadata["options"])

	seq := assetByMRN(t, res, "mrn://asset/sequence/spanner/acme.orders.shop.ticketseq")
	assert.Equal(t, map[string]string{"sequence_kind": "bit_reversed_positive"}, seq.Metadata["options"])

	for _, a := range res.Assets {
		assert.NotContains(t, *a.MRN, "information_schema", "system schemas are not catalogued")
		assert.NotContains(t, *a.MRN, "ledger", "databases outside the config are not catalogued")
	}

	assert.ElementsMatch(t, []string{
		"CONTAINS instance/spanner/acme.orders -> database/spanner/acme.orders.shop",
		"CONTAINS database/spanner/acme.orders.shop -> table/spanner/acme.orders.shop.customers",
		"CONTAINS database/spanner/acme.orders.shop -> table/spanner/acme.orders.shop.orders",
		"CONTAINS database/spanner/acme.orders.shop -> table/spanner/acme.orders.shop.products",
		"CONTAINS database/spanner/acme.orders.shop -> view/spanner/acme.orders.shop.bigorders",
		"CONTAINS database/spanner/acme.orders.shop -> changestream/spanner/acme.orders.shop.everything",
		"CONTAINS database/spanner/acme.orders.shop -> sequence/spanner/acme.orders.shop.ticketseq",
		"DEPENDS_ON table/spanner/acme.orders.shop.customers -> table/spanner/acme.orders.shop.orders",
		"FOREIGN_KEY table/spanner/acme.orders.shop.orders -> table/spanner/acme.orders.shop.products",
		// A change stream for ALL is fed by every table, never by a view.
		"FEEDS table/spanner/acme.orders.shop.customers -> changestream/spanner/acme.orders.shop.everything",
		"FEEDS table/spanner/acme.orders.shop.orders -> changestream/spanner/acme.orders.shop.everything",
		"FEEDS table/spanner/acme.orders.shop.products -> changestream/spanner/acme.orders.shop.everything",
	}, edges(res))
}

func TestDiscoverPostgreSQL(t *testing.T) {
	f := newFake()
	f.instances[0].Autoscaling, f.instances[0].MinNodes, f.instances[0].MaxNodes = true, 1, 5
	res := discover(t, f, pluginsdk.RawConfig{"project_id": "acme", "databases": []any{"ledger"}, "zone": "eu"})

	instance := assetByMRN(t, res, "mrn://asset/instance/spanner@eu/acme.orders")
	assert.Equal(t, 1, instance.Metadata["autoscaling_min_nodes"])
	assert.Equal(t, 5, instance.Metadata["autoscaling_max_nodes"])
	assert.NotContains(t, instance.Metadata, "node_count", "an autoscaled instance's size drifts")

	accounts := assetByMRN(t, res, "mrn://asset/table/spanner@eu/acme.orders.ledger.accounts")
	assert.NotContains(t, accounts.Metadata, "schema", "public is the default schema")
	assert.Equal(t, dialectPostgreSQL, accounts.Metadata["dialect"])

	entries := assetByMRN(t, res, "mrn://asset/table/spanner@eu/acme.orders.ledger.billing.entries")
	assert.Equal(t, "billing", entries.Metadata["schema"])

	invoices := assetByMRN(t, res, "mrn://asset/table/spanner@eu/acme.orders.ledger.invoices")
	assert.JSONEq(t, `[{"name":"invoices_by_account","columns":["account_id"],"unique":true,"null_filtered":false}]`, asJSON(t, invoices.Metadata["indexes"]))

	seq := assetByMRN(t, res, "mrn://asset/sequence/spanner@eu/acme.orders.ledger.ticket_seq")
	assert.Equal(t, map[string]string{"sequence_kind": "bit_reversed_positive"}, seq.Metadata["options"])

	assert.Contains(t, edges(res), "DEPENDS_ON table/spanner@eu/acme.orders.ledger.accounts -> table/spanner@eu/acme.orders.ledger.invoices")
	assert.Contains(t, edges(res), "FEEDS table/spanner@eu/acme.orders.ledger.billing.entries -> changestream/spanner@eu/acme.orders.ledger.billing.entries_stream")
	for _, a := range res.Assets {
		assert.NotContains(t, *a.MRN, "pg_class")
	}
}

func TestDiscoverOptionsLeaveObjectsOut(t *testing.T) {
	f := newFake()
	res := discover(t, f, pluginsdk.RawConfig{"project_id": "acme", "databases": []any{"shop"},
		"include_views": false, "include_change_streams": false, "include_sequences": false, "include_foreign_key_lineage": false})
	for _, a := range res.Assets {
		assert.Contains(t, []string{typeInstance, typeDatabase, typeTable}, a.Type)
	}
	for _, e := range edges(res) {
		assert.NotContains(t, e, "FOREIGN_KEY")
	}
	for _, q := range f.queries {
		assert.NotContains(t, q, "change_stream")
		assert.NotContains(t, q, "sequences")
		assert.NotContains(t, q, ".views")
	}
}

// R-PLUGIN-8: one catalog view that cannot be read fails the run rather than sending tables without columns.
func TestDiscoverFailsOnPartialRead(t *testing.T) {
	for _, view := range []string{"columns", "index_columns", "key_column_usage", "views", "change_stream_tables", "sequence_options"} {
		t.Run(view, func(t *testing.T) {
			f := newFake()
			f.failView = view
			_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"project_id": "acme"})
			require.Error(t, err)
			assert.Contains(t, err.Error(), view)
			assert.True(t, f.closed)
		})
	}
}

func TestDiscoverFailsOnMissingInstance(t *testing.T) {
	f := newFake()
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"project_id": "acme", "instances": []any{"orders", "billing"}})
	assert.ErrorContains(t, err, "instance billing was not found")
}

// Two runs over the same source send the same assets and edges, so a second run changes nothing.
func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake()
	strip := func(res *pluginsdk.DiscoveryResult) string {
		for i := range res.Assets {
			res.Assets[i].Sources = nil
		}
		return asJSON(t, res)
	}
	first := strip(discover(t, f, pluginsdk.RawConfig{"project_id": "acme"}))
	second := strip(discover(t, f, pluginsdk.RawConfig{"project_id": "acme"}))
	assert.Equal(t, first, second)
}

func TestEmulatorLeavesOutLinksAndEncryption(t *testing.T) {
	f := newFake()
	res := discover(t, f, pluginsdk.RawConfig{"project_id": "acme", "emulator_host": "localhost:9010", "databases": []any{"shop"}})
	db := assetByMRN(t, res, "mrn://asset/database/spanner/acme.orders.shop")
	assert.NotContains(t, db.Metadata, "encryption")
	assert.Empty(t, db.ExternalLinks)
	assert.Equal(t, true, assetByMRN(t, res, "mrn://asset/instance/spanner/acme.orders").Metadata["emulator"])
}

func TestMetaDeclaresTools(t *testing.T) {
	meta := Meta()
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
}

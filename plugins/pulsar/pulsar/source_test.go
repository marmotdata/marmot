package pulsar

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assetsByMRN(t *testing.T, r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		require.NotContains(t, out, *a.MRN, "asset sent twice")
		out[*a.MRN] = a
	}
	return out
}

func edgeSet(r *pluginsdk.DiscoveryResult) map[string]bool {
	out := map[string]bool{}
	for _, e := range r.Lineage {
		out[e.Source+" "+e.Type+" "+e.Target] = true
	}
	return out
}

func TestValidateDefaultsAndErrors(t *testing.T) {
	cfg, err := loadConfig(pluginsdk.RawConfig{"admin_url": "http://pulsar.example.com:8080/"})
	require.NoError(t, err)
	assert.True(t, cfg.IncludeSchemas)
	assert.True(t, cfg.IncludeSubscriptions)
	assert.True(t, cfg.IncludeFunctions)
	assert.False(t, cfg.IncludeSystem)
	assert.Equal(t, "http://pulsar.example.com:8080", cfg.AdminURL)

	cfg, err = loadConfig(pluginsdk.RawConfig{"admin_url": "http://pulsar.example.com:8080", "include_schemas": false, "include_functions": false})
	require.NoError(t, err)
	assert.False(t, cfg.IncludeSchemas)
	assert.False(t, cfg.IncludeFunctions)

	for name, raw := range map[string]pluginsdk.RawConfig{
		"no url":            {},
		"token and oauth2":  {"admin_url": "http://p:8080", "token": "t", "oauth2_issuer_url": "https://auth.example.com/", "oauth2_client_id": "a", "oauth2_client_secret": "b"},
		"oauth2 sans id":    {"admin_url": "http://p:8080", "oauth2_issuer_url": "https://auth.example.com/"},
		"bad namespace":     {"admin_url": "http://p:8080", "namespaces": []any{"shop"}},
		"bad tools scope":   {"admin_url": "http://p:8080", "tools": map[string]any{"scope": []any{"shop/*/orders"}}},
		"empty scope entry": {"admin_url": "http://p:8080", "tools": map[string]any{"scope": []any{"shop/"}}},
	} {
		_, err := loadConfig(raw)
		assert.Error(t, err, name)
	}
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	f.seed()
	srv := f.serve()
	result, err := f.source().Discover(context.Background(), f.config(srv, map[string]any{"tags": []any{"pulsar"}}))
	require.NoError(t, err)
	assets := assetsByMRN(t, result)

	// System tenant, functions worker namespace and __ topics are left out.
	assert.NotContains(t, assets, "mrn://asset/tenant/pulsar@prod/pulsar")
	assert.NotContains(t, assets, "mrn://asset/namespace/pulsar@prod/public.functions")
	assert.NotContains(t, assets, "mrn://asset/topic/pulsar@prod/shop.orders.__change_events")

	tenant := assets["mrn://asset/tenant/pulsar@prod/shop"]
	assert.Equal(t, "Tenant", tenant.Type)
	assert.Equal(t, map[string]any{"tenant": "shop", "admin_roles": []string{"shop-admin"}, "allowed_clusters": []string{"standalone"}}, tenant.Metadata)
	assert.Equal(t, []string{"pulsar"}, tenant.Tags)

	ns := assets["mrn://asset/namespace/pulsar@prod/shop.orders"]
	assert.Equal(t, "orders", *ns.Name)
	assert.Equal(t, map[string]any{
		"namespace":                     "shop/orders",
		"replication_clusters":          []string{"standalone"},
		"encryption_required":           false,
		"schema_validation_enforced":    false,
		"retention_time_minutes":        1440,
		"retention_size_mb":             int64(512),
		"message_ttl_seconds":           3600,
		"backlog_quota_limit_bytes":     int64(268435456),
		"backlog_quota_limit_seconds":   int64(-1),
		"backlog_quota_policy":          "producer_request_hold",
		"schema_compatibility_strategy": "BACKWARD",
		"allow_auto_update_schema":      true,
	}, ns.Metadata)
	// A namespace with no own retention or TTL carries neither.
	assert.NotContains(t, assets["mrn://asset/namespace/pulsar@prod/public.default"].Metadata, "retention_time_minutes")

	created := assets["mrn://asset/topic/pulsar@prod/shop.orders.created"]
	assert.Equal(t, "created", *created.Name)
	assert.Equal(t, map[string]any{
		"topic_name":     "persistent://shop/orders/created",
		"persistence":    "persistent",
		"partitions":     0,
		"subscriptions":  []string{"audit", "billing"},
		"schema_type":    "AVRO",
		"schema_version": int64(2),
	}, created.Metadata)
	var cols []column
	require.NoError(t, json.Unmarshal([]byte(created.Schema["columns"]), &cols))
	assert.Equal(t, []column{{Name: "id", DataType: "long"}, {Name: "note", DataType: "string", Nullable: true, Description: "Free text"}}, cols)
	assert.Contains(t, created.Schema["value"], `"name":"Order"`)

	events := assets["mrn://asset/topic/pulsar@prod/shop.orders.events"]
	assert.Equal(t, 2, events.Metadata["partitions"])
	assert.NotContains(t, assets, "mrn://asset/topic/pulsar@prod/shop.orders.events-partition-0")
	assert.Empty(t, events.Schema)

	clicks := assets["mrn://asset/topic/pulsar@prod/shop.orders.clicks"]
	assert.Equal(t, map[string]any{"topic_name": "non-persistent://shop/orders/clicks", "persistence": "non-persistent", "partitions": 4}, clicks.Metadata)

	fn := assets["mrn://asset/function/pulsar@prod/shop.orders.enrich"]
	assert.Equal(t, "Function", fn.Type)
	assert.Equal(t, map[string]any{
		"namespace":             "shop/orders",
		"parallelism":           1,
		"inputs":                []string{"persistent://shop/orders/created"},
		"topics_pattern":        "persistent://shop/orders/audit-.*",
		"runtime":               "JAVA",
		"class_name":            "org.example.Enrich",
		"package":               "https://artifacts.example.com/enrich.jar",
		"processing_guarantees": "ATLEAST_ONCE",
		"output":                "persistent://shop/orders/enriched",
		"user_config":           map[string]any{"region": "eu"},
	}, fn.Metadata)

	sink := assets["mrn://asset/pipeline/pulsar@prod/shop.orders.orders-to-pg"]
	assert.Equal(t, "Pipeline", sink.Type)
	assert.Equal(t, map[string]any{
		"connector_kind": "sink",
		"namespace":      "shop/orders",
		"parallelism":    0,
		"archive":        "builtin://jdbc-postgres",
		"class_name":     "org.apache.pulsar.io.jdbc.PostgresJdbcAutoSchemaSink",
		"configs":        map[string]any{"jdbcUrl": "jdbc:postgresql://PG.example.com:5432/shop", "tableName": "orders", "userName": "writer"},
		"inputs":         []string{"persistent://shop/orders/enriched"},
	}, sink.Metadata)

	src := assets["mrn://asset/pipeline/pulsar@prod/shop.orders.legacy"]
	assert.Equal(t, "source", src.Metadata["connector_kind"])
	assert.Equal(t, "persistent://shop/orders/created", src.Metadata["topic"])

	edges := edgeSet(result)
	for _, want := range []string{
		"mrn://asset/tenant/pulsar@prod/shop CONTAINS mrn://asset/namespace/pulsar@prod/shop.orders",
		"mrn://asset/namespace/pulsar@prod/shop.orders CONTAINS mrn://asset/topic/pulsar@prod/shop.orders.created",
		"mrn://asset/namespace/pulsar@prod/shop.orders CONTAINS mrn://asset/topic/pulsar@prod/shop.orders.clicks",
		"mrn://asset/topic/pulsar@prod/shop.orders.created FEEDS mrn://asset/function/pulsar@prod/shop.orders.enrich",
		"mrn://asset/function/pulsar@prod/shop.orders.enrich PRODUCES mrn://asset/topic/pulsar@prod/shop.orders.enriched",
		"mrn://asset/topic/pulsar@prod/shop.orders.enriched FEEDS mrn://asset/pipeline/pulsar@prod/shop.orders.orders-to-pg",
		"mrn://asset/pipeline/pulsar@prod/shop.orders.orders-to-pg PRODUCES mrn://asset/table/postgresql@host=pg.example.com:5432/shop.public.orders",
		"mrn://asset/topic/kafka@host=kafka-1:9092/legacy.orders FEEDS mrn://asset/pipeline/pulsar@prod/shop.orders.legacy",
		"mrn://asset/pipeline/pulsar@prod/shop.orders.legacy PRODUCES mrn://asset/topic/pulsar@prod/shop.orders.created",
	} {
		assert.True(t, edges[want], "missing edge %s; have %v", want, edges)
	}
	assert.Len(t, result.Lineage, len(edges))
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	f.seed()
	srv := f.serve()
	first, err := f.source().Discover(context.Background(), f.config(srv, nil))
	require.NoError(t, err)
	second, err := f.source().Discover(context.Background(), f.config(srv, nil))
	require.NoError(t, err)
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	assert.JSONEq(t, string(a), string(b))
}

func TestDiscoverFilters(t *testing.T) {
	f := newFake(t)
	f.seed()
	srv := f.serve()
	result, err := f.source().Discover(context.Background(), f.config(srv, map[string]any{
		"namespaces": []any{"shop/orders"}, "include_schemas": false, "include_subscriptions": false, "include_functions": false,
	}))
	require.NoError(t, err)
	assets := assetsByMRN(t, result)
	assert.NotContains(t, assets, "mrn://asset/tenant/pulsar@prod/public")
	assert.NotContains(t, assets, "mrn://asset/function/pulsar@prod/shop.orders.enrich")
	created := assets["mrn://asset/topic/pulsar@prod/shop.orders.created"]
	assert.NotContains(t, created.Metadata, "subscriptions")
	assert.NotContains(t, created.Metadata, "schema_type")
	assert.Empty(t, created.Schema)
	for _, call := range f.calls {
		assert.NotContains(t, call, "/admin/v3/")
		assert.NotContains(t, call, "/schemas/")
	}

	result, err = f.source().Discover(context.Background(), f.config(srv, map[string]any{"include_system": true}))
	require.NoError(t, err)
	assets = assetsByMRN(t, result)
	assert.Contains(t, assets, "mrn://asset/tenant/pulsar@prod/pulsar")
	assert.Contains(t, assets, "mrn://asset/topic/pulsar@prod/public.functions.assignments")
	assert.Contains(t, assets, "mrn://asset/topic/pulsar@prod/shop.orders.__change_events")
}

func TestDiscoverWithoutFunctionsWorker(t *testing.T) {
	f := newFake(t)
	f.seed()
	f.noWorker = true
	srv := f.serve()
	result, err := f.source().Discover(context.Background(), f.config(srv, nil))
	require.NoError(t, err)
	assets := assetsByMRN(t, result)
	assert.Contains(t, assets, "mrn://asset/topic/pulsar@prod/shop.orders.created")
	assert.NotContains(t, assets, "mrn://asset/function/pulsar@prod/shop.orders.enrich")
}

// TestDiscoverFailsOnPartialReads covers R-PLUGIN-8: a read that fails for one object fails the run.
func TestDiscoverFailsOnPartialReads(t *testing.T) {
	for _, path := range []string{
		"/admin/v2/tenants/shop",
		"/admin/v2/namespaces/shop/orders",
		"/admin/v2/persistent/shop/orders/created/subscriptions",
		"/admin/v2/schemas/shop/orders/created/schema",
		"/admin/v2/persistent/shop/orders/events/partitions",
		"/admin/v3/functions/shop/orders/enrich",
		"/admin/v3/sinks/shop/orders",
	} {
		f := newFake(t)
		f.seed()
		f.fail[path] = http.StatusInternalServerError
		srv := f.serve()
		_, err := f.source().Discover(context.Background(), f.config(srv, nil))
		assert.Error(t, err, path)
	}
}

func TestTokenIsSent(t *testing.T) {
	f := newFake(t)
	f.seed()
	f.token = "jwt-value"
	srv := f.serve()
	_, err := f.source().Discover(context.Background(), f.config(srv, nil))
	require.Error(t, err)
	_, err = f.source().Discover(context.Background(), f.config(srv, map[string]any{"token": "jwt-value"}))
	require.NoError(t, err)
}

func TestSafeConfig(t *testing.T) {
	got := safeConfig(map[string]any{
		"batchSize": float64(200), "tableName": "orders", "password": "x", "sasl.jaas.config": "x", "accessKey": "x",
		"nested": map[string]any{"a": 1}, "mongoUri": "mongodb://user:pw@mongo:27017/db?authSource=admin", "jdbcUrl": "not a url",
	})
	assert.Equal(t, map[string]any{"batchSize": float64(200), "tableName": "orders", "mongoUri": "mongodb://mongo:27017/db"}, got)
}

func TestParseTopic(t *testing.T) {
	for in, want := range map[string]string{
		"persistent://shop/orders/created":       "persistent://shop/orders/created",
		"non-persistent://shop/orders/clicks":    "non-persistent://shop/orders/clicks",
		"shop/orders/created":                    "persistent://shop/orders/created",
		"created":                                "persistent://public/default/created",
		"persistent://shop/orders/x-partition-3": "persistent://shop/orders/x-partition-3",
	} {
		got, err := parseTopic(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got.String())
	}
	for _, bad := range []string{"", "a/b", "kafka://a/b/c", "a//c"} {
		_, err := parseTopic(bad)
		assert.Error(t, err, bad)
	}
	p, _ := parseTopic("persistent://shop/orders/x-partition-3")
	assert.Equal(t, "persistent://shop/orders/x", p.parent().String())
}

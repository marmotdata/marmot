package eventhubs

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func byMRN(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	return out
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

const (
	nsMRN       = "mrn://asset/namespace/azure-event-hubs/sales-eh"
	ordersMRN   = "mrn://asset/event-hub/azure-event-hubs/sales-eh.orders"
	clicksMRN   = `mrn://asset/event-hub/azure-event-hubs/sales-eh."clicks.v1"`
	captureMRN  = "mrn://asset/container/azureblob@host=saleslake.blob.core.windows.net:443/eh-capture"
	paymentsMRN = "mrn://asset/schema-group/azure-event-hubs/sales-eh.payments"
	paymentMRN  = "mrn://asset/schema/azure-event-hubs/sales-eh.payments.payment"
)

func TestDiscoverThroughResourceManager(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), secretConfig(map[string]any{
		"resource_groups": []any{testRG}, "schemas": []any{"Sales-EH/payments/payment"},
	}))
	require.NoError(t, err)

	assets := byMRN(result)
	assert.ElementsMatch(t, []string{
		nsMRN, ordersMRN, clicksMRN,
		"mrn://asset/consumer-group/azure-event-hubs/sales-eh.orders.$default",
		"mrn://asset/consumer-group/azure-event-hubs/sales-eh.orders.billing",
		`mrn://asset/consumer-group/azure-event-hubs/sales-eh."clicks.v1".$default`,
		paymentsMRN, paymentMRN,
	}, keys(assets))

	ns := assets[nsMRN]
	assert.Equal(t, "Namespace", ns.Type)
	assert.Equal(t, "Sales-EH", *ns.Name)
	nsID := "/subscriptions/" + testSub + "/resourceGroups/" + testRG + "/providers/Microsoft.EventHub/namespaces/Sales-EH"
	assert.Equal(t, map[string]any{
		"subscription_id": testSub, "resource_group": testRG, "location": "West Europe", "sku": "Standard",
		"status": "Active", "provisioning_state": "Succeeded", "created_at": "2026-03-01T10:00:00.000Z",
		"endpoint": "https://Sales-EH.servicebus.windows.net:443/", "kafka_enabled": true, "kafka_endpoint": "Sales-EH.servicebus.windows.net:9093",
		"zone_redundant": true, "auto_inflate": true, "maximum_throughput_units": 10, "minimum_tls_version": "1.2",
		"public_network_access": "Enabled", "local_auth_disabled": false, "url": portalBase + nsID,
	}, ns.Metadata, "no updatedAt or capacity, which drift")

	assert.Equal(t, map[string]any{
		"namespace": "Sales-EH", "partition_count": 4, "partition_ids": []string{"0", "1", "2", "3"}, "status": "Active",
		"created_at": "2026-03-02T02:45:55.877Z", "retention_hours": int64(96), "cleanup_policy": "Delete", "tombstone_retention_hours": 1,
		"capture_enabled": true, "capture_encoding": "Avro", "capture_interval_seconds": 120, "capture_size_limit_bytes": int64(10485763),
		"capture_skip_empty_archives": true, "capture_destination": "EventHubArchive.AzureBlockBlob", "capture_storage_account": "saleslake",
		"capture_container": "eh-capture", "capture_archive_name_format": "{Namespace}/{EventHub}/{PartitionId}/{Year}/{Month}/{Day}/{Hour}/{Minute}/{Second}",
	}, assets[ordersMRN].Metadata)
	assert.Equal(t, map[string]any{
		"namespace": "Sales-EH", "partition_count": 2, "partition_ids": []string{"0", "1"}, "status": "Active",
		"created_at": "2026-03-03T00:00:00Z", "retention_hours": int64(24), "capture_enabled": false,
	}, assets[clicksMRN].Metadata, "a legacy messageRetentionInDays becomes hours")
	assert.Equal(t, map[string]any{"namespace": "Sales-EH", "event_hub": "orders", "created_at": "2026-03-05T00:00:00Z", "user_metadata": "owned by billing"},
		assets["mrn://asset/consumer-group/azure-event-hubs/sales-eh.orders.billing"].Metadata)
	assert.Equal(t, map[string]any{"namespace": "Sales-EH", "schema_type": "Avro", "schema_compatibility": "Forward", "created_at": "2026-10-13T03:08:11.1671879Z"},
		assets[paymentsMRN].Metadata)

	schema := assets[paymentMRN]
	assert.Equal(t, map[string]any{"namespace": "Sales-EH", "schema_group": "payments", "format": "Avro", "version": 3, "schema_id": "b489dc4916744e3db72dda8f9693f392"}, schema.Metadata)
	assert.Equal(t, paymentSchema, schema.Schema["definition"])
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(schema.Schema["columns"]), &cols))
	var names []string
	for _, c := range cols {
		names = append(names, c["column_name"].(string)+":"+c["data_type"].(string))
	}
	assert.Equal(t, []string{"id:string", "amount:decimal", "note:string", "payer:Payer", "payer.email:string", "tags:array<string>"}, names)

	assert.ElementsMatch(t, []string{
		nsMRN + " -CONTAINS-> " + ordersMRN,
		nsMRN + " -CONTAINS-> " + clicksMRN,
		ordersMRN + " -PRODUCES-> " + captureMRN,
		ordersMRN + " -CONTAINS-> mrn://asset/consumer-group/azure-event-hubs/sales-eh.orders.$default",
		ordersMRN + " -CONTAINS-> mrn://asset/consumer-group/azure-event-hubs/sales-eh.orders.billing",
		clicksMRN + ` -CONTAINS-> mrn://asset/consumer-group/azure-event-hubs/sales-eh."clicks.v1".$default`,
		nsMRN + " -CONTAINS-> " + paymentsMRN,
		paymentsMRN + " -CONTAINS-> " + paymentMRN,
	}, edges(result))
	for _, a := range f.agents {
		assert.Equal(t, "marmot-plugin-eventhubs", a)
	}
}

func TestDiscoverSkipsTheSchemaRegistryOfABasicNamespace(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"namespaces": []any{"basic-eh"}}))
	require.NoError(t, err)
	assert.Equal(t, []string{"mrn://asset/namespace/azure-event-hubs/basic-eh"}, keys(byMRN(result)))
	assert.NotContains(t, f.requests, "GET /subscriptions/"+testSub+"/resourceGroups/rg-other/providers/Microsoft.EventHub/namespaces/basic-eh/schemagroups")
}

func TestStorageAccountZoneNamesTheCaptureContainer(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"namespaces": []any{"sales-eh"}, "storage_account_zones": map[string]any{"saleslake": "lake"}}))
	require.NoError(t, err)
	assert.Contains(t, edges(result), ordersMRN+" -PRODUCES-> mrn://asset/container/azureblob@lake/eh-capture")
}

// A read that fails fails the run, so a partial read never withdraws what the catalog holds.
func TestDiscoverFailsOnAFailedRead(t *testing.T) {
	for _, path := range []string{nsBase + "/eventhubs", nsBase + "/eventhubs/orders/consumergroups", nsBase + "/schemagroups"} {
		f := newFake(t)
		f.failPath = path
		_, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"namespaces": []any{testNS}}))
		require.Error(t, err, path)
		assert.Contains(t, err.Error(), "AuthorizationFailed")
	}
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"schemas": []any{"Sales-EH/payments/missing"}}))
	require.ErrorContains(t, err, "ItemNotFound")
	_, err = f.source().Discover(context.Background(), secretConfig(map[string]any{"schemas": []any{"Sales-EH/nogroup/payment"}}))
	require.ErrorContains(t, err, "has no schema group nogroup")
}

func TestDiscoverThroughAConnectionString(t *testing.T) {
	r := newFakeReader()
	var ns string
	result, err := readerSource(r, &ns).Discover(context.Background(), pluginsdk.RawConfig{
		"connection_string": emulatorCS, "namespace": "emulatorNs1", "event_hubs": []any{"orders", "clicks.v1", "orders"},
	})
	require.NoError(t, err)
	assert.Equal(t, "emulatorNs1", ns)
	assert.True(t, r.closed)
	assets := byMRN(result)
	assert.ElementsMatch(t, []string{
		"mrn://asset/namespace/azure-event-hubs/emulatorns1",
		"mrn://asset/event-hub/azure-event-hubs/emulatorns1.orders",
		`mrn://asset/event-hub/azure-event-hubs/emulatorns1."clicks.v1"`,
	}, keys(assets))
	assert.Equal(t, map[string]any{"endpoint": "sb://localhost/"}, assets["mrn://asset/namespace/azure-event-hubs/emulatorns1"].Metadata)
	assert.Equal(t, map[string]any{"namespace": "emulatorNs1", "partition_count": 2, "partition_ids": []string{"0", "1"}, "created_at": "2026-12-20T08:00:00Z"},
		assets["mrn://asset/event-hub/azure-event-hubs/emulatorns1.orders"].Metadata)
	assert.Len(t, result.Lineage, 2)

	_, err = readerSource(newFakeReader(), nil).Discover(context.Background(), pluginsdk.RawConfig{"connection_string": emulatorCS, "event_hubs": []any{"orders", "gone"}})
	require.ErrorContains(t, err, "gone", "an event hub that cannot be read fails the run")
}

func TestConnectionStringNamesTheNamespace(t *testing.T) {
	c, err := parseConfig(pluginsdk.RawConfig{"connection_string": "Endpoint=sb://contoso-eh.servicebus.windows.net/;SharedAccessKeyName=k;SharedAccessKey=v", "event_hubs": []any{"a"}})
	require.NoError(t, err)
	assert.Equal(t, "contoso-eh", c.Namespace)
	c, err = parseConfig(pluginsdk.RawConfig{"connection_string": "Endpoint=sb://127.0.0.1:5672;SharedAccessKeyName=k;SharedAccessKey=v;UseDevelopmentEmulator=true", "event_hubs": []any{"a"}})
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1", c.Namespace)
}

func TestValidate(t *testing.T) {
	s := &Source{}
	cases := map[string]pluginsdk.RawConfig{
		"no identity":              {"subscription_id": testSub},
		"bad subscription":         {"tenant_id": testTenant, "client_id": testClient, "client_secret": "x", "subscription_id": "nope"},
		"bad client":               {"tenant_id": testTenant, "client_id": "nope", "client_secret": "x", "subscription_id": testSub},
		"bad resource group":       secretConfig(map[string]any{"resource_groups": []any{"a/b"}}),
		"bad namespace":            secretConfig(map[string]any{"namespaces": []any{"x"}}),
		"bad schema":               secretConfig(map[string]any{"schemas": []any{"payments/payment"}}),
		"event hubs without cs":    secretConfig(map[string]any{"event_hubs": []any{"orders"}}),
		"cs and identity":          {"connection_string": emulatorCS, "event_hubs": []any{"a"}, "tenant_id": testTenant},
		"cs without hubs":          {"connection_string": emulatorCS},
		"cs with entity path":      {"connection_string": "Endpoint=sb://x.servicebus.windows.net/;SharedAccessKeyName=k;SharedAccessKey=v;EntityPath=orders", "event_hubs": []any{"orders"}},
		"cs without endpoint":      {"connection_string": "SharedAccessKeyName=k;SharedAccessKey=v", "event_hubs": []any{"orders"}},
		"cs with schemas":          {"connection_string": emulatorCS, "event_hubs": []any{"a"}, "schemas": []any{"a1234b/g/s"}},
		"cs with a bad event hub":  {"connection_string": emulatorCS, "event_hubs": []any{"a/b"}},
		"cs with resource groups":  {"connection_string": emulatorCS, "event_hubs": []any{"a"}, "resource_groups": []any{"rg"}},
		"secret, no subscription":  {"tenant_id": testTenant, "client_id": testClient, "client_secret": "x"},
		"bad tenant":               {"tenant_id": "a b", "client_id": testClient, "client_secret": "x", "subscription_id": testSub},
		"namespace with identity":  secretConfig(map[string]any{"namespace": "sales"}),
		"federated, no client id":  {"tenant_id": testTenant, "subscription_id": testSub},
		"federated, bad client id": {"tenant_id": testTenant, "client_id": "x", "subscription_id": testSub},
	}
	for name, raw := range cases {
		_, err := s.Validate(raw)
		assert.Error(t, err, name)
	}

	out, err := s.Validate(pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "subscription_id": testSub})
	require.NoError(t, err)
	assert.Equal(t, "api://AzureADTokenExchange", out["audience"], "no secret federates")
	out, err = s.Validate(secretConfig(nil))
	require.NoError(t, err)
	assert.Empty(t, out["audience"])
	_, err = s.Validate(pluginsdk.RawConfig{"connection_string": emulatorCS, "event_hubs": []any{"orders"}})
	require.NoError(t, err)
}

func TestSignIn(t *testing.T) {
	meta := Meta()
	require.NoError(t, pluginsdk.ValidateSignIn(meta.SignIn, meta.ConfigSpec))
	got, _, err := pluginsdk.DeriveAudience(meta.SignIn, pluginsdk.RawConfig{"audience": "marmot", "tenant_id": testTenant, "client_id": testClient})
	require.NoError(t, err)
	assert.Equal(t, "api://AzureADTokenExchange", got)
	assert.True(t, slices.ContainsFunc(meta.ConfigSpec, func(f pluginsdk.ConfigField) bool { return f.Name == "connection_string" && f.Sensitive }))
	assert.True(t, slices.ContainsFunc(meta.ConfigSpec, func(f pluginsdk.ConfigField) bool { return f.Name == "client_secret" && f.Sensitive }))
}

func TestErrorsNeverCarryTheSecret(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"client_secret": "wrong-secret"}))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "wrong-secret")
	assert.Contains(t, err.Error(), "invalid_client")
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	cfg := secretConfig(map[string]any{"schemas": []any{"Sales-EH/payments/payment"}})
	a, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	b, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	assert.JSONEq(t, string(ja), string(jb))
}

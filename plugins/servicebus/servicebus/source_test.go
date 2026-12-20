package servicebus

import (
	"context"
	"encoding/json"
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

func sb(assetType, path string) string {
	return "mrn://asset/" + assetType + "/azure-service-bus/" + path
}

func TestDiscoverThroughResourceManager(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"resource_groups": []any{testRG}}))
	require.NoError(t, err)
	assets := byMRN(result)
	ns, orders, dlq, events := sb("namespace", "sales-sb"), sb("queue", "sales-sb.orders"), sb("queue", "sales-sb.orders-dlq"), sb("topic", "sales-sb.events")
	billing, audit := sb("subscription", "sales-sb.events.billing"), sb("subscription", "sales-sb.events.audit")
	assert.ElementsMatch(t, []string{ns, orders, dlq, events, billing, audit}, keys(assets))

	nsID := "/subscriptions/" + testSub + "/resourceGroups/" + testRG + "/providers/Microsoft.ServiceBus/namespaces/Sales-SB"
	assert.Equal(t, map[string]any{
		"subscription_id": testSub, "resource_group": testRG, "location": "North Europe", "sku": "Premium", "status": "Active",
		"provisioning_state": "Succeeded", "created_at": "2026-02-01T10:00:00Z", "endpoint": "https://Sales-SB.servicebus.windows.net:443/",
		"zone_redundant": true, "minimum_tls_version": "1.2", "public_network_access": "Enabled", "local_auth_disabled": true, "url": portalBase + nsID,
	}, assets[ns].Metadata)
	assert.Equal(t, map[string]any{
		"namespace": "Sales-SB", "status": "Active", "default_message_time_to_live": "P14D", "created_at": "2026-02-02T00:00:00Z",
		"lock_duration": "PT1M", "max_delivery_count": 5, "max_size_mb": int64(1024), "max_message_size_kb": int64(1024),
		"requires_session": false, "requires_duplicate_detection": true, "duplicate_detection_window": "PT10M",
		"dead_lettering_on_expiration": true, "partitioned": false, "express": false, "forward_dead_lettered_messages_to": "orders-dlq",
	}, assets[orders].Metadata, "no counts, sizes or access times, which drift, and no unlimited idle timeout")
	assert.Equal(t, map[string]any{
		"namespace": "Sales-SB", "status": "Active", "created_at": "2026-02-03T00:00:00Z", "max_size_mb": int64(5120),
		"requires_duplicate_detection": false, "support_ordering": true, "partitioned": false, "express": false,
	}, assets[events].Metadata)
	assert.Equal(t, map[string]any{
		"namespace": "Sales-SB", "topic": "events", "status": "Active", "created_at": "2026-02-04T00:00:00Z", "lock_duration": "PT30S",
		"max_delivery_count": 10, "requires_session": false, "dead_lettering_on_expiration": false, "dead_lettering_on_filter_errors": true,
		"rules": []string{"eu: sql region = 'eu' | action SET priority = 'high'"}, "forward_to": "orders",
	}, assets[billing].Metadata)
	assert.Equal(t, []string{"$Default: sql 1=1", "json: correlation content_type=application/json, subject=audit, user.tenant=eu"}, assets[audit].Metadata["rules"])
	assert.Equal(t, "orders-dlq", assets[audit].Metadata["forward_dead_lettered_messages_to"], "an absolute URL becomes the entity's name")

	assert.ElementsMatch(t, []string{
		ns + " -CONTAINS-> " + orders, ns + " -CONTAINS-> " + dlq, ns + " -CONTAINS-> " + events,
		orders + " -DLQ-> " + dlq,
		events + " -FEEDS-> " + billing, events + " -FEEDS-> " + audit,
		billing + " -FEEDS-> " + orders, audit + " -DLQ-> " + dlq,
	}, edges(result))
	for _, a := range f.agents {
		assert.Equal(t, "marmot-plugin-servicebus", a)
	}
}

func TestDiscoverThroughTheManagementEndpoint(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), f.atomConfig(nil))
	require.NoError(t, err)
	assets := byMRN(result)
	ns, orders, dlq := sb("namespace", "sbemulatorns"), sb("queue", "sbemulatorns.orders"), sb("queue", "sbemulatorns.orders-dlq")
	events, billing := sb("topic", "sbemulatorns.events"), sb("subscription", "sbemulatorns.events.billing")
	assert.ElementsMatch(t, []string{ns, orders, dlq, events, billing}, keys(assets))
	assert.Equal(t, map[string]any{"sku": "Standard", "created_at": "2026-12-20T08:00:00.72Z", "endpoint": "sb://" + f.srv.Listener.Addr().String() + "/"}, assets[ns].Metadata)
	assert.Equal(t, map[string]any{
		"namespace": "sbemulatorns", "status": "Active", "default_message_time_to_live": "PT1H", "created_at": "2026-12-20T08:00:00.033",
		"lock_duration": "PT1M", "max_delivery_count": 3, "max_size_mb": int64(100), "requires_session": false, "requires_duplicate_detection": false,
		"dead_lettering_on_expiration": true, "partitioned": false, "express": false, "forward_dead_lettered_messages_to": "orders-dlq",
	}, assets[orders].Metadata)
	assert.Equal(t, []string{
		"$Default: sql 1=1",
		"eu: sql region = 'eu' | action SET priority = 'high'",
		"json: correlation content_type=application/json, subject=audit, user.tenant=eu",
	}, assets[billing].Metadata["rules"], "the same rule lines the Resource Manager path gives")
	assert.ElementsMatch(t, []string{
		ns + " -CONTAINS-> " + orders, ns + " -CONTAINS-> " + dlq, ns + " -CONTAINS-> " + events,
		orders + " -DLQ-> " + dlq, events + " -FEEDS-> " + billing, billing + " -FEEDS-> " + orders,
	}, edges(result))
}

func TestDiscoverFailsOnAFailedRead(t *testing.T) {
	for _, path := range []string{nsBase + "/queues", nsBase + "/topics", nsBase + "/topics/events/subscriptions", nsBase + "/topics/events/subscriptions/audit/rules"} {
		f := newFake(t)
		f.failPath = path
		_, err := f.source().Discover(context.Background(), secretConfig(nil))
		require.Error(t, err, path)
		assert.Contains(t, err.Error(), "AuthorizationFailed")
	}
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), f.atomConfig(map[string]any{"connection_string": "Endpoint=sb://" + f.srv.Listener.Addr().String() + ";SharedAccessKeyName=Other;SharedAccessKey=x;UseDevelopmentEmulator=true"}))
	require.ErrorContains(t, err, "MissingToken")
	assert.NotContains(t, err.Error(), "TrackingId", "tracking ids change with every call")
}

func TestNamespacesFilter(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"namespaces": []any{"other-sb"}}))
	require.NoError(t, err)
	assert.Empty(t, result.Assets)
}

func TestConnectionStrings(t *testing.T) {
	cs := parseConnString("Endpoint=sb://contoso.servicebus.windows.net/;SharedAccessKeyName=k;SharedAccessKey=v")
	assert.Equal(t, "https://contoso.servicebus.windows.net", cs.baseURL())
	assert.Equal(t, "http://localhost:5300", parseConnString("Endpoint=sb://localhost;UseDevelopmentEmulator=true").baseURL())
	assert.Equal(t, "http://127.0.0.1:1234", parseConnString("Endpoint=sb://127.0.0.1:1234;UseDevelopmentEmulator=true").baseURL())
	c, err := parseConfig(pluginsdk.RawConfig{"connection_string": "Endpoint=sb://contoso-sb.servicebus.windows.net/;SharedAccessKeyName=k;SharedAccessKey=v"})
	require.NoError(t, err)
	assert.Equal(t, "contoso-sb", c.Namespace)
}

func TestValidate(t *testing.T) {
	s := &Source{}
	cs := "Endpoint=sb://x.servicebus.windows.net/;SharedAccessKeyName=k;SharedAccessKey=v"
	cases := map[string]pluginsdk.RawConfig{
		"no identity":          {"subscription_id": testSub},
		"bad subscription":     secretConfig(map[string]any{"subscription_id": "nope"}),
		"bad client":           secretConfig(map[string]any{"client_id": "nope"}),
		"bad tenant":           secretConfig(map[string]any{"tenant_id": "a b"}),
		"bad resource group":   secretConfig(map[string]any{"resource_groups": []any{"a/b"}}),
		"bad namespace":        secretConfig(map[string]any{"namespaces": []any{"x"}}),
		"namespace w/o cs":     secretConfig(map[string]any{"namespace": "sales"}),
		"bad tools entity":     secretConfig(map[string]any{"tools": map[string]any{"entities": []any{"orders"}}}),
		"cs and identity":      {"connection_string": cs, "tenant_id": testTenant},
		"cs with entity path":  {"connection_string": cs + ";EntityPath=orders"},
		"cs without endpoint":  {"connection_string": "SharedAccessKeyName=k;SharedAccessKey=v"},
		"cs without key":       {"connection_string": "Endpoint=sb://x.servicebus.windows.net/;SharedAccessKeyName=k"},
		"cs with namespaces":   {"connection_string": cs, "namespaces": []any{"sales-sb"}},
		"federated, no client": {"tenant_id": testTenant, "subscription_id": testSub},
	}
	for name, raw := range cases {
		_, err := s.Validate(raw)
		assert.Error(t, err, name)
	}
	out, err := s.Validate(pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "subscription_id": testSub})
	require.NoError(t, err)
	assert.Equal(t, "api://AzureADTokenExchange", out["audience"])
	_, err = s.Validate(secretConfig(map[string]any{"tools": map[string]any{"entities": []any{"sales-sb/orders", "sales-sb/events/Subscriptions/billing"}}}))
	require.NoError(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"connection_string": cs})
	require.NoError(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"connection_string": "Endpoint=sb://x.servicebus.windows.net/;SharedAccessSignature=SharedAccessSignature sr=a&sig=b&se=1&skn=k"})
	require.NoError(t, err)
}

func TestSignIn(t *testing.T) {
	meta := Meta()
	require.NoError(t, pluginsdk.ValidateSignIn(meta.SignIn, meta.ConfigSpec))
	got, _, err := pluginsdk.DeriveAudience(meta.SignIn, pluginsdk.RawConfig{"audience": "marmot", "tenant_id": testTenant, "client_id": testClient})
	require.NoError(t, err)
	assert.Equal(t, "api://AzureADTokenExchange", got)
	for _, f := range meta.ConfigSpec {
		if f.Name == "connection_string" || f.Name == "client_secret" {
			assert.True(t, f.Sensitive, f.Name)
		}
	}
}

func TestErrorsNeverCarryTheSecret(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"client_secret": "wrong-secret"}))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "wrong-secret")
}

func TestDiscoverIsIdempotent(t *testing.T) {
	for _, cfg := range []func(f *fake) pluginsdk.RawConfig{func(*fake) pluginsdk.RawConfig { return secretConfig(nil) }, func(f *fake) pluginsdk.RawConfig { return f.atomConfig(nil) }} {
		f := newFake(t)
		a, err := f.source().Discover(context.Background(), cfg(f))
		require.NoError(t, err)
		b, err := f.source().Discover(context.Background(), cfg(f))
		require.NoError(t, err)
		ja, _ := json.Marshal(a)
		jb, _ := json.Marshal(b)
		assert.JSONEq(t, string(ja), string(jb))
	}
}

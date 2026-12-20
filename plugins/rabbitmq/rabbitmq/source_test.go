package rabbitmq

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	result, err := (&Source{}).Discover(context.Background(), f.config(extra))
	require.NoError(t, err)
	return result
}

func byMRN(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edgeStrings(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	sort.Strings(out)
	return out
}

func TestDiscoverAssets(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, nil)
	assets := byMRN(result)

	want := []string{
		"mrn://asset/virtual-host/rabbitmq/-",
		"mrn://asset/virtual-host/rabbitmq/billing",
		"mrn://asset/exchange/rabbitmq/-.orders",
		`mrn://asset/exchange/rabbitmq/-."orders.audit"`,
		"mrn://asset/exchange/rabbitmq/-.dlx",
		"mrn://asset/exchange/rabbitmq/-.unrouted",
		"mrn://asset/exchange/rabbitmq/-.partners",
		`mrn://asset/queue/rabbitmq/-."orders.created"`,
		"mrn://asset/queue/rabbitmq/-.audit",
		`mrn://asset/queue/rabbitmq/-."orders.dead"`,
		"mrn://asset/stream/rabbitmq/-.events",
		"mrn://asset/queue/rabbitmq/billing.invoices",
	}
	got := make([]string, 0, len(assets))
	for m := range assets {
		got = append(got, m)
	}
	assert.ElementsMatch(t, want, got, "the default and amq.* exchanges and the exclusive queue are left out")

	root := assets["mrn://asset/virtual-host/rabbitmq/-"]
	assert.Equal(t, "/", *root.Name)
	assert.Equal(t, vhostType, root.Type)
	assert.Equal(t, "Default virtual host", *root.Description)
	assert.Equal(t, "classic", root.Metadata["default_queue_type"])
	assert.Equal(t, false, root.Metadata["protected_from_deletion"])
	assert.Len(t, root.Metadata["policies"], 2)
	assert.Equal(t, "federate-partners", root.Metadata["policies"].([]map[string]any)[0]["name"], "policies are sorted by name")

	shovels := root.Metadata["shovels"].([]map[string]any)
	require.Len(t, shovels, 3)
	assert.Equal(t, "amqps://partner.example.com/partners", shovels[2]["destination_uri"], "credentials and query are taken out of URIs")
	assert.Equal(t, "amqp://localhost", shovels[2]["source_uri"])
	for _, s := range shovels {
		for _, v := range s {
			assert.NotContains(t, v, "hunter2")
		}
	}
	assert.Equal(t, []map[string]any{{"name": "partner-eu", "uri": "amqp://eu.partner.example.com:5673/shared", "exchange": "partner.events"}}, root.Metadata["federation_upstreams"])

	billing := assets["mrn://asset/virtual-host/rabbitmq/billing"]
	assert.Nil(t, billing.Description)
	assert.Equal(t, []string{"finance"}, billing.Metadata["vhost_tags"])
	assert.NotContains(t, billing.Metadata, "protected_from_deletion", "a broker before 4.0 does not report it")
	assert.Equal(t, []map[string]any{}, billing.Metadata["shovels"], "a 404 on the parameters endpoint is no shovels")

	orders := assets["mrn://asset/exchange/rabbitmq/-.orders"]
	assert.Equal(t, map[string]any{
		"vhost": "/", "exchange_type": "topic", "durable": true, "auto_delete": false, "internal": false,
		"arguments": map[string]any{"alternate-exchange": "unrouted"}, "policy": "",
	}, orders.Metadata)

	q := assets[`mrn://asset/queue/rabbitmq/-."orders.created"`]
	assert.Equal(t, "orders.created", *q.Name)
	assert.Equal(t, map[string]any{
		"vhost": "/", "queue_type": "quorum", "durable": true, "auto_delete": false, "exclusive": false,
		"arguments": map[string]any{"x-queue-type": "quorum"}, "policy": "orders-ttl", "operator_policy": "",
		"effective_policy": map[string]any{"dead-letter-exchange": "dlx", "message-ttl": float64(60000)},
	}, q.Metadata)

	stream := assets["mrn://asset/stream/rabbitmq/-.events"]
	assert.Equal(t, streamType, stream.Type)
	assert.Equal(t, "cap", assets["mrn://asset/queue/rabbitmq/billing.invoices"].Metadata["operator_policy"])

	require.Len(t, result.ZoneBindings, 1)
	host := strings.TrimPrefix(f.srv.URL, "http://")
	assert.Equal(t, pluginsdk.ZoneBinding{Provider: "RabbitMQ", Host: strings.Split(host, ":")[0] + ":5672"}, result.ZoneBindings[0])
	assert.Empty(t, f.writes(), "discovery only reads")
}

func TestDiscoverLineage(t *testing.T) {
	f := newFake(t)
	got := edgeStrings(discover(t, f, nil))

	root := "mrn://asset/virtual-host/rabbitmq/-"
	ex := func(n string) string { return "mrn://asset/exchange/rabbitmq/-." + n }
	q := func(n string) string { return "mrn://asset/queue/rabbitmq/-." + n }
	want := []string{
		root + " -CONTAINS-> " + ex("orders"),
		root + " -CONTAINS-> " + ex(`"orders.audit"`),
		root + " -CONTAINS-> " + ex("dlx"),
		root + " -CONTAINS-> " + ex("partners"),
		root + " -CONTAINS-> " + ex("unrouted"),
		root + " -CONTAINS-> " + q(`"orders.created"`),
		root + " -CONTAINS-> " + q("audit"),
		root + " -CONTAINS-> " + q(`"orders.dead"`),
		root + " -CONTAINS-> mrn://asset/stream/rabbitmq/-.events",
		"mrn://asset/virtual-host/rabbitmq/billing -CONTAINS-> mrn://asset/queue/rabbitmq/billing.invoices",
		// Two routing keys between the same pair are one edge.
		ex("orders") + " -FEEDS-> " + q(`"orders.created"`),
		ex("orders") + " -FEEDS-> " + ex(`"orders.audit"`),
		ex(`"orders.audit"`) + " -FEEDS-> " + q("audit"),
		ex("dlx") + " -FEEDS-> " + q(`"orders.dead"`),
		// The alternate exchange takes what orders cannot route.
		ex("orders") + " -FEEDS-> " + ex("unrouted"),
		// The dead letter exchange comes from the queue's policy.
		q(`"orders.created"`) + " -DLQ-> " + ex("dlx"),
		// A shovel inside the broker links two catalogued queues.
		q(`"orders.dead"`) + " -FEEDS-> mrn://asset/queue/rabbitmq/billing.invoices",
		// A shovel naming brokers by host carries host hints.
		"mrn://asset/exchange/rabbitmq@host=localhost:5672/-.orders -FEEDS-> mrn://asset/exchange/rabbitmq@host=partner.example.com:5671/partners.inbound",
		// Federation: the upstream's exchange on the other broker feeds the local exchange the policy matches.
		`mrn://asset/exchange/rabbitmq@host=eu.partner.example.com:5673/shared."partner.events" -FEEDS-> ` + ex("partners"),
	}
	sort.Strings(want)
	assert.Equal(t, want, got)
}

func TestDiscoverWithoutLineageKeepsContains(t *testing.T) {
	f := newFake(t)
	for _, e := range discover(t, f, map[string]any{"discover_lineage": false}).Lineage {
		assert.Equal(t, "CONTAINS", e.Type)
	}
}

func TestDiscoverIncludesBuiltinsAndExclusiveOnRequest(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, map[string]any{"include_builtin_exchanges": true, "include_exclusive_queues": true})
	assets := byMRN(result)
	assert.Contains(t, assets, "mrn://asset/exchange/rabbitmq/-.\"amq.topic\"")
	assert.Contains(t, assets, "mrn://asset/queue/rabbitmq/-.\"amq.gen-abc\"")
	assert.NotContains(t, assets, "mrn://asset/exchange/rabbitmq/-", "the default exchange is never catalogued")
	assert.Contains(t, edgeStrings(result), `mrn://asset/exchange/rabbitmq/-."amq.topic" -FEEDS-> mrn://asset/queue/rabbitmq/-.audit`)
}

func TestDiscoverZoneAndVHostFilter(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, map[string]any{"vhosts": []any{"billing"}, "zone": "prod", "amqp_address": "rabbit.internal:5671"})
	assets := byMRN(result)
	assert.Len(t, assets, 2)
	assert.Contains(t, assets, "mrn://asset/queue/rabbitmq@prod/billing.invoices")
	assert.Equal(t, pluginsdk.ZoneBinding{Provider: "RabbitMQ", Host: "rabbit.internal:5671", Zone: "prod"}, result.ZoneBindings[0])
	assert.Zero(t, f.calls("GET /api/queues/%2F"), "only the named virtual host is read")
}

func TestDiscoverFailsOnUnknownVHost(t *testing.T) {
	f := newFake(t)
	_, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"vhosts": []any{"biling"}}))
	assert.ErrorContains(t, err, `virtual host "biling"`)
}

// A failed read of one virtual host's objects fails the run rather than sending its assets without them (R-PLUGIN-8).
func TestDiscoverFailsOnPartialRead(t *testing.T) {
	for _, key := range []string{"GET /api/exchanges/billing", "GET /api/queues/billing", "GET /api/bindings/billing", "GET /api/policies/billing"} {
		t.Run(key, func(t *testing.T) {
			f := newFake(t)
			f.set(key, http.StatusForbidden, map[string]any{"error": "not_authorised", "reason": "Access refused."})
			_, err := (&Source{}).Discover(context.Background(), f.config(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403")
		})
	}
	f := newFake(t)
	f.set("GET /api/parameters/shovel/%2F", http.StatusInternalServerError, map[string]any{"error": "boom"})
	_, err := (&Source{}).Discover(context.Background(), f.config(nil))
	assert.Error(t, err, "only a 404 on parameters reads as none")
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	a, b := discover(t, f, nil), discover(t, f, nil)
	assert.Equal(t, edgeStrings(a), edgeStrings(b))
	for m, asset := range byMRN(a) {
		assert.Equal(t, asset.Metadata, byMRN(b)[m].Metadata, m)
	}
}

func TestBearerToken(t *testing.T) {
	f := newFake(t)
	_, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"url": f.srv.URL + "/api/", "token": "tok"})
	require.NoError(t, err)
	assert.Equal(t, "Bearer tok", f.auth[0], "the URL may be given with its /api suffix")
}

func TestValidate(t *testing.T) {
	cases := map[string]pluginsdk.RawConfig{
		"no url":            {"username": "u", "password": "p"},
		"no credentials":    {"url": "http://rabbit.example.com:15672"},
		"password only":     {"url": "http://rabbit.example.com:15672", "password": "p"},
		"bad scheme":        {"url": "amqp://rabbit.example.com", "username": "u", "password": "p"},
		"userinfo":          {"url": "http://u:p@rabbit.example.com:15672", "username": "u", "password": "p"},
		"page size":         {"url": "http://rabbit.example.com:15672", "username": "u", "password": "p", "page_size": 501},
		"amqp address":      {"url": "http://rabbit.example.com:15672", "username": "u", "password": "p", "amqp_address": "rabbit"},
		"tools queue empty": {"url": "http://rabbit.example.com:15672", "username": "u", "password": "p", "tools": map[string]any{"queues": []any{map[string]any{"vhost": "/"}}}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := (&Source{}).Validate(c)
			assert.Error(t, err)
		})
	}

	config, err := loadConfig(pluginsdk.RawConfig{"url": "https://rabbit.example.com:15672", "username": "u", "password": "p", "tools": map[string]any{"queues": []any{map[string]any{"queue": "orders"}}}})
	require.NoError(t, err)
	assert.True(t, config.DiscoverLineage, "discover_lineage defaults to true")
	assert.False(t, config.IncludeBuiltinExchanges)
	assert.Equal(t, 500, config.PageSize)
	assert.Equal(t, "rabbit.example.com:5672", config.AMQPAddress)
	assert.Equal(t, []QueueRef{{VHost: "/", Queue: "orders"}}, config.Tools.Queues, "a queue without a virtual host is in /")
}

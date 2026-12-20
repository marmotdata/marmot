package servicebus

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestParseEntity(t *testing.T) {
	e, ok := parseEntity("orders")
	assert.True(t, ok)
	assert.Equal(t, entityRef{Queue: "orders"}, e)
	e, ok = parseEntity("sales/orders")
	assert.True(t, ok)
	assert.Equal(t, entityRef{Queue: "sales/orders"}, e, "a queue name may hold slashes")
	e, ok = parseEntity("events/subscriptions/billing")
	assert.True(t, ok)
	assert.Equal(t, entityRef{Topic: "events", Subscription: "billing"}, e)
	assert.Equal(t, "events/Subscriptions/billing", e.path())
	e, _ = parseEntity("a/b/Subscriptions/c")
	assert.Equal(t, entityRef{Topic: "a/b", Subscription: "c"}, e)
	_, ok = parseEntity("/")
	assert.False(t, ok)
	_, ok = parseEntity("/Subscriptions/x")
	assert.False(t, ok)
}

func TestForwardTarget(t *testing.T) {
	for in, want := range map[string]string{
		"orders": "orders", "": "", "https://ns.servicebus.windows.net/orders": "orders",
		"sb://sbemulatorns/orders-dlq": "orders-dlq", "http://host:5300/a/b": "a/b",
	} {
		assert.Equal(t, want, forwardTarget(in), in)
	}
}

func TestMRNs(t *testing.T) {
	b := newBuilder(&Config{BaseConfig: pluginsdk.BaseConfig{Zone: "prod"}}, testNow)
	assert.Equal(t, "mrn://asset/namespace/azure-service-bus@prod/sales-sb", b.namespaceMRN("Sales-SB"))
	assert.Equal(t, "mrn://asset/queue/azure-service-bus@prod/sales-sb.orders", b.queueMRN("Sales-SB", "orders"))
	assert.Equal(t, `mrn://asset/queue/azure-service-bus@prod/sales-sb."orders.v1"`, b.queueMRN("sales-sb", "orders.v1"))
	assert.Equal(t, "mrn://asset/topic/azure-service-bus@prod/sales-sb.events", b.topicMRN("sales-sb", "events"))
	assert.Equal(t, "mrn://asset/subscription/azure-service-bus@prod/sales-sb.events.billing", b.subscriptionMRN("sales-sb", "events", "billing"))
}

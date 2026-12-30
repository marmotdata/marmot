package rabbitmq

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAssetMRNs(t *testing.T) {
	c := &Config{}
	assert.Equal(t, "mrn://asset/virtual-host/rabbitmq/-", vhostMRN(c, "/"), "the default virtual host's slash becomes a dash")
	assert.Equal(t, "mrn://asset/virtual-host/rabbitmq/billing", vhostMRN(c, "billing"))
	assert.Equal(t, "mrn://asset/exchange/rabbitmq/-.orders", exchangeMRN(c, "/", "orders"))
	assert.Equal(t, `mrn://asset/exchange/rabbitmq/billing."orders.v1"`, exchangeMRN(c, "billing", "orders.v1"), "a name with a dot is quoted")
	assert.Equal(t, "mrn://asset/queue/rabbitmq/-.invoices", assetMRN(c, queueAssetType(queue{Type: "quorum"}), "/", "invoices"))
	assert.Equal(t, "mrn://asset/stream/rabbitmq/-.events", assetMRN(c, queueAssetType(queue{Type: "stream"}), "/", "events"))

	c.Zone = "prod-eu"
	assert.Equal(t, "mrn://asset/queue/rabbitmq@prod-eu/-.invoices", assetMRN(c, queueType, "/", "invoices"))
}

func TestRemoteMRN(t *testing.T) {
	assert.Equal(t, "mrn://asset/queue/rabbitmq@host=rabbit.example.com:5672/-.orders",
		remoteMRN(endpoint{Host: "rabbit.example.com:5672", VHost: "/", Type: queueType, Name: "orders"}))
	assert.Equal(t, "mrn://asset/exchange/rabbitmq/-.orders",
		remoteMRN(endpoint{VHost: "/", Type: exchangeType, Name: "orders"}), "no host is no zone")
}

func TestAMQPTarget(t *testing.T) {
	cases := []struct {
		uri, host, vhost string
		ok               bool
	}{
		{"amqp://", "", "/", true},
		{"amqp:///billing", "", "billing", true},
		{"amqp://user:pw@Rabbit.Example.com", "rabbit.example.com:5672", "/", true},
		{"amqps://rabbit.example.com/%2F", "rabbit.example.com:5671", "/", true},
		{"amqp://rabbit.example.com:5673/shared", "rabbit.example.com:5673", "shared", true},
		{"amqp://[2001:db8::1]:5672/x", "[2001:db8::1]:5672", "x", true},
		{"http://rabbit.example.com", "", "", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		host, vh, ok := amqpTarget(c.uri)
		assert.Equal(t, c.ok, ok, c.uri)
		if c.ok {
			assert.Equal(t, c.host, host, c.uri)
			assert.Equal(t, c.vhost, vh, c.uri)
		}
	}
}

func TestRedactURI(t *testing.T) {
	assert.Equal(t, "amqps://partner.example.com/partners", redactURI("amqps://u:p@partner.example.com/partners?cacertfile=/x"))
	assert.Equal(t, "amqp://", redactURI("amqp://"))
	assert.Equal(t, "amqp:///billing", redactURI("amqp:///billing"))
	assert.Empty(t, redactURI("amqp://u:44/p4ss@partner.example.com/partners"))
}

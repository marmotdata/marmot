package asyncapi

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const defaultsSpec = `asyncapi: 3.0.0
info:
  title: Orders
  version: 1.0.0
servers:
  production:
    host: kafka.example.test:9092
    protocol: kafka
channels:
  orderCreated:
    address: orders.created
    messages:
      OrderCreated:
        payload:
          type: object
          properties:
            orderId:
              type: string
    bindings:
      kafka:
        topic: orders-created
operations:
  publishOrderCreated:
    action: send
    channel:
      $ref: '#/channels/orderCreated'
`

// TestDiscoverAppliesDefaults checks Discover applies the documented defaults when their keys are absent, so a minimal config finds the service, the topic and its message schema in the production environment, and that explicit values are kept.
func TestDiscoverAppliesDefaults(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "orders.yaml"), []byte(defaultsSpec), 0o600))

	discover := func(raw pluginsdk.RawConfig) map[string]pluginsdk.Asset {
		result, err := (&Source{}).Discover(context.Background(), raw)
		require.NoError(t, err)
		byType := map[string]pluginsdk.Asset{}
		for _, a := range result.Assets {
			byType[a.Type] = a
		}
		return byType
	}

	assets := discover(pluginsdk.RawConfig{"spec_path": dir})
	require.Contains(t, assets, "Service", "discover_services should default to true")
	require.Contains(t, assets, "Topic", "discover_channels should default to true")
	assert.Equal(t, "production", assets["Service"].Metadata["environment"], "environment should default to production")
	assert.NotEmpty(t, assets["Topic"].Schema, "discover_messages should default to true")

	assets = discover(pluginsdk.RawConfig{
		"spec_path": dir, "environment": "staging",
		"discover_services": false, "discover_channels": false, "discover_messages": false,
	})
	assert.Empty(t, assets, "explicit false should discover nothing")
}

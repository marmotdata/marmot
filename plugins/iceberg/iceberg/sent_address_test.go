package iceberg

import (
	"context"
	"testing"

	iceberggo "github.com/apache/iceberg-go"
	"github.com/apache/iceberg-go/catalog"
	"github.com/apache/iceberg-go/table"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type propertiesCatalog struct {
	catalog.Catalog
	properties iceberggo.Properties
}

func (c propertiesCatalog) LoadNamespaceProperties(context.Context, table.Identifier) (iceberggo.Properties, error) {
	return c.properties, nil
}

func TestPropertiesAreSentWithoutSecrets(t *testing.T) {
	s := &Source{config: &Config{}, cat: propertiesCatalog{properties: iceberggo.Properties{"uri": "https://u:p4ss@h.example.com:8443/x?t=p4ss", "broken": "http://u:p4 ss@h", "team": "shop"}}}
	asset, err := s.createNamespaceAsset(t.Context(), table.Identifier{"shop"})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"namespace": "shop", "property.uri": "https://h.example.com:8443/x", "property.team": "shop"}, asset.Metadata)
}

func TestLocationsAreSentWithoutSecrets(t *testing.T) {
	for in, want := range map[string]any{
		"s3n://KEY:p4ss@raw/orders": "s3n://raw/orders",
		"s3://raw/ana@home/a b#1":   "s3://raw/ana@home/a b#1",
	} {
		s := &Source{config: &Config{}, cat: propertiesCatalog{properties: iceberggo.Properties{"location": in}}}
		asset, err := s.createNamespaceAsset(t.Context(), table.Identifier{"shop"})
		require.NoError(t, err)
		assert.Equal(t, want, asset.Metadata["location"], in)
		assert.Equal(t, s.config.AssetMRN("Namespace", "Iceberg", "shop"), *asset.MRN)
	}
}

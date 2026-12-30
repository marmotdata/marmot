package unitycatalog

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPropertiesAreSentWithoutSecrets(t *testing.T) {
	metadata := map[string]any{}
	setProperties(metadata, map[string]string{"url": "https://u:p4ss@h.example.com:8443/x?t=p4ss", "broken": "http://u:p4 ss@h", "empty": "", "team": "shop"})
	assert.Equal(t, map[string]any{"properties": map[string]string{"url": "https://h.example.com:8443/x", "empty": "", "team": "shop"}}, metadata)
}

func TestLocationsAreSentWithoutSecrets(t *testing.T) {
	for in, want := range map[string]any{
		"s3n://KEY:p4ss@raw/orders": "s3n://raw/orders",
		"s3://raw/ana@home/a b#1":   "s3://raw/ana@home/a b#1",
	} {
		d := &discovery{config: &Config{}}
		assert.Equal(t, want, d.tableAsset(tableInfo{StorageLocation: in}).Metadata["storage_location"], in)
		assert.Equal(t, want, d.volumeAsset(volumeInfo{StorageLocation: in}).Metadata["storage_location"], in)
		assert.Equal(t, want, d.modelAsset(registeredModelInfo{StorageLocation: in}, nil).Metadata["storage_location"], in)
	}
}

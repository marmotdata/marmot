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

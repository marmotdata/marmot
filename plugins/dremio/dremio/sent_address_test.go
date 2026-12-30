package dremio

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSourceConfigIsSentWithoutSecrets(t *testing.T) {
	assert.Equal(t, map[string]any{"nessieEndpoint": "https://h.example.com:8443/x"}, sourceConfigMetadata(map[string]any{"nessieEndpoint": "https://u:p4ss@h.example.com:8443/x?t=p4ss", "restEndpointUri": "http://u:p4 ss@h"}))
}

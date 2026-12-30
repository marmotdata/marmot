package datahub

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCustomPropertiesAreSentWithoutSecrets(t *testing.T) {
	var p entityProperties
	require.NoError(t, json.Unmarshal([]byte(`{"customProperties":[{"key":"url","value":"https://u:p4ss@h.example.com:8443/x?t=p4ss"},{"key":"broken","value":"http://u:p4 ss@h"},{"key":"empty","value":""}]}`), &p))
	assert.Equal(t, map[string]string{"url": "https://h.example.com:8443/x", "empty": ""}, customProps(&p))
}

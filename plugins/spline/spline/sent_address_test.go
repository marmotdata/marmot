package spline

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDataSourceNamesNoSecret(t *testing.T) {
	ref, ok := parseDataSourceURI("s3://u:p4ss@bucket/x")
	assert.True(t, ok)
	assert.Equal(t, []string{"bucket"}, ref.Path)
	ref, ok = parseDataSourceURI("abfss://raw@store.dfs.core.windows.net/x")
	assert.True(t, ok)
	assert.Equal(t, []string{"raw"}, ref.Path)
	uri := "https://u:p4ss@h.example.com:8443/x?t=p4ss"
	history := buildRunHistory("mrn", application{Events: []ExecutionEvent{{DataSourceURI: uri}}})
	sent, err := json.Marshal(history)
	require.NoError(t, err)
	assert.NotContains(t, string(sent), "p4ss")
}

package grafana

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDataSourceIsSentWithoutSecrets(t *testing.T) {
	for in, want := range map[string]any{
		"http://u:p4ss@Loki.example.com:3100/p4ss?t=p4ss": "http://Loki.example.com:3100",
		"u:p4ss@loki.example.com:3100":                    "loki.example.com:3100",
		"http://u:p4 ss@loki.example.com":                 nil,
		"http://u:p4/ss@loki.example.com":                 nil,
	} {
		d := &discovery{config: &Config{}}
		asset := d.datasourceAsset(datasource{Name: "Logs", URL: in})
		assert.Equal(t, want, asset.Metadata["url"], "%q", in)
		sent, err := json.Marshal(asset)
		require.NoError(t, err)
		assert.NotContains(t, string(sent), "p4", "%q", in)
		if want == nil {
			assert.Empty(t, hostFromURL(in, "3100"), "%q", in)
		} else {
			assert.Equal(t, "loki.example.com:3100", hostFromURL(in, "3100"), "%q", in)
		}
	}
}

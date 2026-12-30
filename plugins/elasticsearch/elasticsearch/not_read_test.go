package elasticsearch

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestARefusedKindIsNamedAsUnread(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/":
			_, _ = w.Write([]byte(`{"cluster_name":"search","version":{"number":"9.0.0"}}`))
		case strings.HasPrefix(r.URL.Path, "/_data_stream"), strings.Contains(r.URL.Path, "alias"):
			http.Error(w, `{"status":403}`, http.StatusForbidden)
		case strings.Contains(r.URL.Path, "_cat"):
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(server.Close)

	raw := pluginsdk.RawConfig{"addresses": []string{server.URL}}
	source := &Source{}
	_, err := source.Validate(raw)
	require.NoError(t, err)
	result, err := source.Discover(t.Context(), raw)
	require.NoError(t, err)
	kinds := map[string]bool{}
	for _, n := range result.NotRead {
		kinds[n.Type] = true
	}
	assert.Equal(t, map[string]bool{"Data Stream": true, "Alias": true}, kinds)
}

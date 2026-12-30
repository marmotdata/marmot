package iceberg

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The SQL of a view says nothing of a table whose columns are not known, so the table is named and Marmot keeps the links it had.
func TestATableThatCannotBeLoadedKeepsItsLinks(t *testing.T) {
	answers := map[string]string{
		"/v1/config":                       `{"defaults": {}, "overrides": {}, "endpoints": ["GET /v1/{prefix}/namespaces", "GET /v1/{prefix}/namespaces/{namespace}", "GET /v1/{prefix}/namespaces/{namespace}/tables", "GET /v1/{prefix}/namespaces/{namespace}/tables/{table}", "GET /v1/{prefix}/namespaces/{namespace}/views", "GET /v1/{prefix}/namespaces/{namespace}/views/{view}"]}`,
		"/v1/namespaces":                   `{"namespaces": [["shop"]]}`,
		"/v1/namespaces/shop":              `{"namespace": ["shop"], "properties": {}}`,
		"/v1/namespaces/shop/tables":       `{"identifiers": [{"namespace": ["shop"], "name": "orders"}]}`,
		"/v1/namespaces/shop/views":        `{"identifiers": [{"namespace": ["shop"], "name": "recent"}]}`,
		"/v1/namespaces/shop/views/recent": `{"metadata-location": "s3://lake/v1.json", "metadata": ` + viewMetadataJSON("", [2]string{"trino", "SELECT id FROM orders"}) + `}`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		answer, ok := answers[r.URL.Path]
		if r.URL.Query().Get("parent") != "" {
			answer = `{"namespaces": []}`
		}
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			answer = `{"error": {"message": "busy", "type": "ServiceUnavailableException", "code": 503}}`
		}
		_, _ = io.WriteString(w, answer)
	}))
	defer server.Close()

	result, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"uri": server.URL})
	require.NoError(t, err)
	require.Len(t, result.Assets, 3, "the namespace, the table by its name and the view")
	assert.Equal(t, []pluginsdk.NotRead{{Under: "mrn://asset/table/iceberg/shop.orders", Reason: "Some tables could not be loaded, so the links they had stay as they were."}}, result.NotRead)
}

package marquez

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func marquezWith(t *testing.T, namespaces ...string) *pluginsdk.DiscoveryResult {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		out := map[string]any{"totalCount": 0, "datasets": []any{}, "jobs": []any{}}
		if strings.HasSuffix(r.URL.Path, "/namespaces") {
			list := make([]any, 0, len(namespaces))
			for _, ns := range namespaces {
				list = append(list, map[string]any{"name": ns})
			}
			out = map[string]any{"totalCount": len(list), "namespaces": list}
		}
		for _, ns := range namespaces {
			if strings.HasSuffix(r.URL.Path, "/namespaces/"+ns+"/datasets") {
				out = map[string]any{"totalCount": 1, "datasets": []any{map[string]any{"namespace": ns, "name": "shop.public.orders"}}}
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	result, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"url": srv.URL})
	require.NoError(t, err)
	return result
}

func TestHonestNamespacesKeepTheirMRNs(t *testing.T) {
	for _, ns := range []string{"default", "postgres://db:5432", "s3://raw", "kafka://broker", "food_delivery@prod", "team:orders", "https://h/x?page=1#daily"} {
		result := marquezWith(t, ns)
		require.Len(t, result.Assets, 2, ns)
		assert.Equal(t, ns, *result.Assets[0].Name)
		assert.Equal(t, ns, result.Assets[1].Metadata["namespace"])
		assert.Equal(t, identifyDataset(&Dataset{Namespace: ns, Name: "shop.public.orders"}, "").MRN, *result.Assets[1].MRN, ns)
	}
}

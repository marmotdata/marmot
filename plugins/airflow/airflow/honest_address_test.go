package airflow

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An asset takes its name from the URI as Airflow has it, or the one catalogued before would be removed as gone.
func TestHonestURIsKeepTheirMRNs(t *testing.T) {
	uris := []string{
		"s3://raw/orders", "s3://raw/orders@v1.csv", "s3://raw/ana@home/orders", "s3://raw/orders#daily", "s3://raw/a b/c", "gs://raw/orders;v=1",
		"https://h.example.com/x", "https://h.example.com/x?page=1", "https://h.example.com/x?page=2", "https://h.example.com/x#daily", "https://h.example.com/x;v=1",
		"https://h.example.com:8443/ana@home", "https://h.example.com/x?code=US&key=orders", "http://nexus:8081/app@main",
		"dataset://team:orders", "dataset://team:orders/x@prod", "x-team://orders/a:b?q=50%25", "file:///srv/ana@home/x", "abfss://raw@store.dfs.core.windows.net/x",
		"postgres://db:5432/shop/public/orders", "mysql://db/shop/orders?charset=utf8", "kafka://broker/orders", "bigquery://project/set/orders",
		"orders", "team:orders", "team:orders/daily", "orders@v1", "ana@example.com", "with a blank",
	}
	datasets := make([]map[string]any, 0, len(uris))
	for i, uri := range uris {
		datasets = append(datasets, map[string]any{"id": i, "uri": uri, "consuming_dags": []any{}, "producing_tasks": []any{}})
	}
	body, err := json.Marshal(map[string]any{"datasets": datasets, "total_entries": len(uris)})
	require.NoError(t, err)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/datasets" {
			_, _ = w.Write([]byte(`{"dags":[],"total_entries":0}`))
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	s := &Source{}
	result, err := s.Discover(t.Context(), pluginsdk.RawConfig{"host": srv.URL, "username": "admin", "password": "admin"})
	require.NoError(t, err)
	require.Len(t, result.Assets, len(uris))
	for i, uri := range uris {
		ref := parseDatasetURI(uri)
		provider, assetType, name := legacyDatasetURI(uri)
		asset := result.Assets[i]
		assert.Equal(t, s.datasetMRN(ref), *asset.MRN, uri)
		assert.Equal(t, ref.Name(), *asset.Name, uri)
		assert.Equal(t, uri, asset.Metadata["uri"])
		if old := mrn.New(assetType, provider, name); old != *asset.MRN {
			assert.Equal(t, []string{old}, asset.PreviousMRNs, uri)
		}
	}
}

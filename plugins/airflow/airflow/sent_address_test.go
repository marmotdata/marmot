package airflow

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDatasetsAreSentWithoutSecrets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/datasets" {
			_, _ = w.Write([]byte(`{"dags":[],"total_entries":0}`))
			return
		}
		_, _ = w.Write([]byte(`{"datasets":[` +
			`{"id":1,"uri":"postgres://u:p4ss@db:5432/shop/public/orders?t=p4ss","extra":{"site":"https://p4ss@h/x","n":["u:p4ss@h"]},"consuming_dags":[{"dag_id":"gone"}],"producing_tasks":[]},` +
			`{"id":2,"uri":"custom://u:p4ss@h/x","consuming_dags":[],"producing_tasks":[]},` +
			`{"id":3,"uri":"custom://u:p4 ss@h/x","consuming_dags":[],"producing_tasks":[]}],"total_entries":3}`))
	}))
	t.Cleanup(srv.Close)
	result, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"host": srv.URL, "username": "admin", "password": "admin"})
	require.NoError(t, err)
	require.Len(t, result.Assets, 2)
	assert.Equal(t, "postgres://db:5432/shop/public/orders", result.Assets[0].Metadata["uri"])
	assert.Equal(t, "https://h/x", result.Assets[0].Metadata["extra_site"])
	sent, err := json.Marshal(result)
	require.NoError(t, err)
	assert.NotContains(t, string(sent), "p4")
}

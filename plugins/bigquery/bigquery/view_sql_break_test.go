package bigquery

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The SQL is in the view_query metadata whatever it holds, so leaving it out of the query alone would hide nothing.
func TestAddViewSQL_SendsWhatTheMetadataHolds(t *testing.T) {
	for name, definition := range map[string]string{
		"keyset in the SQL": `SELECT AEAD.DECRYPT_STRING(KEYS.KEYSET_FROM_JSON('{"key":[{"keyData":{"value":"HUNTER2"}}]}'), c.card, '') AS card FROM sales.customers c`,
		"URL":               `SELECT 'https://u:HUNTER2@h/x' AS t`,
		"connection string": `SELECT * FROM EXTERNAL_QUERY('c', "SELECT * FROM dblink('host=h password=HUNTER2', 'select 1') AS t(i int)")`,
	} {
		t.Run(name, func(t *testing.T) {
			a := pluginsdk.Asset{Type: "View", Metadata: map[string]any{"view_query": definition}}
			addViewSQL(&a)
			require.NotNil(t, a.Query)
			assert.Equal(t, a.Metadata["view_query"], *a.Query)
		})
	}
}

func TestAddViewSQL_NothingWithoutSQL(t *testing.T) {
	for _, metadata := range []map[string]any{nil, {}, {"view_query": ""}, {"view_query": 7}, {"use_legacy_sql": true}} {
		a := pluginsdk.Asset{Type: "Table", Metadata: metadata}
		addViewSQL(&a)
		assert.Nil(t, a.Query)
		assert.Nil(t, a.QueryLanguage)
	}
}

package trino

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cluster answers statements by the first part of them that it knows, and refuses the others.
func cluster(t *testing.T, answers map[string][][]any) pluginsdk.RawConfig {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A statement is answered with where to fetch its rows, which here holds the statement.
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "1", "nextUri": "http://" + r.Host + "/v1/statement/1?q=" + url.QueryEscape(string(body)), "stats": map[string]any{"state": "QUEUED"}})
			return
		}
		statement := r.URL.Query().Get("q")
		reply := map[string]any{"id": "1", "stats": map[string]any{"state": "FAILED"}, "error": map[string]any{"message": "Access Denied", "errorType": "USER_ERROR", "errorName": "PERMISSION_DENIED"}}
		for part, rows := range answers {
			if !strings.Contains(statement, part) {
				continue
			}
			var columns []map[string]any
			for i := range rows[0] {
				columns = append(columns, map[string]any{"name": "c" + strconv.Itoa(i), "type": "varchar", "typeSignature": map[string]any{"rawType": "varchar", "arguments": []any{}}})
			}
			reply = map[string]any{"id": "1", "stats": map[string]any{"state": "FINISHED"}, "columns": columns, "data": rows}
		}
		_ = json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(server.Close)
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	require.NoError(t, err)
	number, err := strconv.Atoi(port)
	require.NoError(t, err)
	return pluginsdk.RawConfig{"host": host, "port": number, "user": "marmot", "secure": false, "include_columns": false, "include_stats": false}
}

func TestACatalogOrSchemaThatCannotBeReadIsNamed(t *testing.T) {
	config := cluster(t, map[string][][]any{
		"SELECT 1":                           {{"1"}},
		"system.metadata.catalogs":           {{"lake", "hive"}, {"secret", "hive"}},
		`"lake".information_schema.schemata`: {{"sales"}, {"hr"}},
		`"lake".information_schema.tables WHERE table_schema = 'sales'`: {{"orders", "BASE TABLE"}},
	})
	s := &Source{}
	result, err := s.Discover(t.Context(), config)
	require.NoError(t, err)
	require.Len(t, result.Assets, 3)
	require.Len(t, result.NotRead, 2)
	reason := "The tables of the schema lake.hr and the catalog secret could not be read: USER_ERROR: Access Denied. Leave out a catalog that isn't meant to be read with Exclude Catalogs."
	assert.Equal(t, pluginsdk.NotRead{Under: s.config.catalogMRN("lake"), Reason: reason}, result.NotRead[0])
	assert.Equal(t, pluginsdk.NotRead{Under: s.config.catalogMRN("secret"), Reason: reason}, result.NotRead[1])

	config["include_catalogs"] = false
	result, err = s.Discover(t.Context(), config)
	require.NoError(t, err)
	require.Len(t, result.NotRead, 4)
	assert.Equal(t, pluginsdk.NotRead{Type: "Table", Reason: reason}, result.NotRead[0])
	assert.Equal(t, pluginsdk.NotRead{Type: "View", Reason: reason}, result.NotRead[1])
}

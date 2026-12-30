package schedules

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Clients that know nothing of the query settings, such as the Go SDK and the Terraform provider, change a pipeline without naming them, which must not take its source away from everyone who queries it.
func TestUpdateSchedule_QuerySettings(t *testing.T) {
	registerTestPlugin(t, "schedtest-a")
	if _, err := plugin.GetRegistry().Get("schedtest-queryable"); err != nil {
		require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: "schedtest-queryable", SupportsQuery: true, ConfigSpec: []pluginsdk.ConfigField{{Name: "host"}}}, nil))
	}

	for _, tc := range []struct {
		name          string
		plugin        string
		manage        bool
		send          map[string]any
		status        int
		queryable     bool
		ingestOnQuery bool
	}{
		{name: "left out", status: http.StatusOK, queryable: true, ingestOnQuery: true},
		{name: "left out by someone who may change them", manage: true, status: http.StatusOK, queryable: true, ingestOnQuery: true},
		{name: "null", send: map[string]any{"queryable": nil, "ingest_on_query": nil}, status: http.StatusOK, queryable: true, ingestOnQuery: true},
		{name: "sent unchanged", send: map[string]any{"queryable": true, "ingest_on_query": true}, status: http.StatusOK, queryable: true, ingestOnQuery: true},
		{name: "one changed, without permission", send: map[string]any{"ingest_on_query": false}, status: http.StatusForbidden, queryable: true, ingestOnQuery: true},
		{name: "one changed", manage: true, send: map[string]any{"ingest_on_query": false}, status: http.StatusOK, queryable: true},
		{name: "switched off, without permission", send: map[string]any{"queryable": false}, status: http.StatusForbidden, queryable: true, ingestOnQuery: true},
		{name: "switched off", manage: true, send: map[string]any{"queryable": false, "ingest_on_query": false}, status: http.StatusOK},
		{name: "a plugin that cannot answer queries, without permission", plugin: "schedtest-a", status: http.StatusForbidden, queryable: true, ingestOnQuery: true},
		{name: "a plugin that cannot answer queries", plugin: "schedtest-a", manage: true, status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := storedSchedule("schedtest-queryable")
			stored.Config = map[string]interface{}{"host": "db.internal"}
			stored.Queryable, stored.IngestOnQuery = true, true
			h, repo, _ := newTestHandler(t, stored)

			body := map[string]any{"name": "warehouse", "plugin_id": "schedtest-queryable", "config": map[string]any{"host": "db.internal"}, "cron_expression": "0 5 * * *", "enabled": true}
			if tc.plugin != "" {
				body["plugin_id"] = tc.plugin
			}
			for k, v := range tc.send {
				body[k] = v
			}
			data, err := json.Marshal(body)
			require.NoError(t, err)
			perms := []string{"ingestion:manage"}
			if tc.manage {
				perms = append(perms, "access:manage")
			}
			p := auth.NewServiceAccountPrincipal("sa-1", "terraform", nil, perms)
			req := httptest.NewRequest(http.MethodPut, "/api/v1/ingestion/schedules/sched-1", strings.NewReader(string(data))).
				WithContext(context.WithValue(context.Background(), common.PrincipalContextKey, p))
			req.SetPathValue("id", "sched-1")
			rec := httptest.NewRecorder()
			h.updateSchedule(rec, req)

			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			got := repo.schedules["sched-1"]
			assert.Equal(t, tc.queryable, got.Queryable, "queryable")
			assert.Equal(t, tc.ingestOnQuery, got.IngestOnQuery, "ingest_on_query")
			if tc.status == http.StatusOK {
				assert.Equal(t, "0 5 * * *", got.CronExpression)
			}
		})
	}
}

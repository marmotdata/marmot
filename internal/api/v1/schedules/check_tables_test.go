package schedules

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/plugin"
)

func TestWhoMayHaveMarmotCheckTables(t *testing.T) {
	registerTestPlugin(t, "schedtest-a")
	if _, err := plugin.GetRegistry().Get("cockroachdb"); err != nil {
		require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: "cockroachdb", SupportsQuery: true, ConfigSpec: []pluginsdk.ConfigField{{Name: "host"}}}, nil))
	}
	on, off := true, false
	for name, c := range map[string]struct {
		plugin string
		manage bool
		stored *bool
		send   any
		status int
		want   *bool
	}{
		"on, without permission":  {stored: &off, send: true, status: http.StatusForbidden, want: &off},
		"on":                      {manage: true, stored: &off, send: true, status: http.StatusOK, want: &on},
		"on, as nobody chose":     {send: true, status: http.StatusOK},
		"off, without permission": {stored: &on, send: false, status: http.StatusOK, want: &off},
		"off, as nobody chose":    {send: false, status: http.StatusOK, want: &off},
		"off":                     {manage: true, stored: &on, send: false, status: http.StatusOK, want: &off},
		"left out":                {stored: &on, status: http.StatusOK, want: &on},
		"sent unchanged":          {stored: &on, send: true, status: http.StatusOK, want: &on},
		"a plugin it cannot":      {plugin: "schedtest-a", manage: true, send: true, status: http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			id := "cockroachdb"
			if c.plugin != "" {
				id = c.plugin
			}
			stored := storedSchedule(id)
			stored.Config, stored.Queryable, stored.CheckTables = map[string]interface{}{"host": "db.internal"}, id == "cockroachdb", c.stored
			h, repo, _ := newTestHandler(t, stored)
			body := map[string]any{"name": "warehouse", "plugin_id": id, "config": map[string]any{"host": "db.internal"}, "cron_expression": "0 5 * * *", "enabled": true}
			if c.send != nil {
				body["check_tables"] = c.send
			}
			data, err := json.Marshal(body)
			require.NoError(t, err)
			perms := []string{"ingestion:manage"}
			if c.manage {
				perms = append(perms, "access:manage")
			}
			req := httptest.NewRequest(http.MethodPut, "/api/v1/ingestion/schedules/sched-1", strings.NewReader(string(data))).
				WithContext(context.WithValue(context.Background(), common.PrincipalContextKey, auth.NewServiceAccountPrincipal("sa-1", "terraform", nil, perms)))
			req.SetPathValue("id", "sched-1")
			rec := httptest.NewRecorder()
			h.updateSchedule(rec, req)
			require.Equal(t, c.status, rec.Code, rec.Body.String())
			assert.Equal(t, c.want, repo.schedules["sched-1"].CheckTables)
		})
	}
}

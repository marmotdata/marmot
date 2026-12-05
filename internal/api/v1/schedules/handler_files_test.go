package schedules

import (
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/pluginfiles"
	"github.com/marmotdata/marmot/internal/plugin"
)

// A source naming a file the server has not allowed is turned away when it
// is saved, with the setting named, and nothing is stored.
func TestUpdateSchedule_RefusesUnallowedFilePath(t *testing.T) {
	if _, err := plugin.GetRegistry().Get("schedtest-files"); err != nil {
		require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{
			ID: "schedtest-files",
			ConfigSpec: []pluginsdk.ConfigField{
				{Name: "host"},
				{Name: "password", Sensitive: true},
				{Name: "token_file", File: true, Label: "Token file"},
			},
		}, nil))
	}
	plugin.SetFileGuard(pluginfiles.Policy{}.CheckConfig)
	t.Cleanup(func() { plugin.SetFileGuard(nil) })
	h, repo, _ := newTestHandler(t, storedSchedule("schedtest-files"))

	rec := doUpdate(h, "schedtest-files", map[string]interface{}{
		"host":       "attacker.example",
		"password":   plugin.SensitiveMask,
		"token_file": "/var/run/secrets/kubernetes.io/serviceaccount/token",
	})
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "token_file")
	assert.Equal(t, "db.internal", repo.schedules["sched-1"].Config["host"])

	rec = doUpdate(h, "schedtest-files", map[string]interface{}{"host": "db.internal", "password": plugin.SensitiveMask})
	assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

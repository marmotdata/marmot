package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// quotingSource is a plugin whose discovery error quotes the password it was given.
type quotingSource struct{}

func (quotingSource) Validate(config plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return config, nil
}

func (quotingSource) Discover(_ context.Context, config plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	return nil, fmt.Errorf("login refused for password %v", config["password"])
}

// The server stores the error a CLI run reports and shows it to everyone who can see the run, so the CLI sweeps the secrets it holds out of the error before sending it.
func TestExecuteRun_SweepsSecretsOutOfTheErrorItReports(t *testing.T) {
	const id = "cli-quoting-source"
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: id, ConfigSpec: []pluginsdk.ConfigField{{Name: "host"}, {Name: "password", Sensitive: true}}}, quotingSource{})

	var mu sync.Mutex
	var reported []CompleteRunRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case apiRunsStart:
			_ = json.NewEncoder(w).Encode(plugin.Run{ID: "11111111-1111-1111-1111-111111111111", RunID: "run-1"})
		case apiRunsComplete:
			var req CompleteRunRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			reported = append(reported, req)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "completed"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := newAPIClient(server.URL, "token", true)
	require.NoError(t, err)

	run := plugin.SourceRun{id: plugin.RawPluginConfig{"host": "db", "password": "correct-horse-battery"}}
	err = executeRun(context.Background(), run, client, &Summary{}, plugin.Config{Name: "quoting"})

	require.Error(t, err)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, reported, 1)
	assert.Equal(t, "login refused for password [redacted]", reported[0].Error)
}

package cmd

import (
	"context"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

func TestTakeQueryableRunsStripsFlagFromEveryRun(t *testing.T) {
	runs := []plugin.SourceRun{
		{"postgresql": plugin.RawPluginConfig{"host": "db", "queryable": true}},
		{"kafka": plugin.RawPluginConfig{"brokers": "k:9092", "queryable": false}},
		{"s3": plugin.RawPluginConfig{"bucket": "b"}},
	}

	queryable, err := takeQueryableRuns(runs)
	require.NoError(t, err)

	assert.Equal(t, map[string]plugin.RawPluginConfig{"postgresql": {"host": "db"}}, queryable)
	for _, run := range runs {
		for _, cfg := range run {
			assert.NotContains(t, cfg, queryableKey, "Marmot's own setting never reaches the plugin")
		}
	}
}

func TestTakeQueryableRunsRejectsNonBoolean(t *testing.T) {
	_, err := takeQueryableRuns([]plugin.SourceRun{{"postgresql": plugin.RawPluginConfig{"queryable": "yes"}}})
	assert.Error(t, err)
}

func TestServedSourcesNeedsExactlyOneQueryableRun(t *testing.T) {
	_, err := servedSources("pipeline", map[string]plugin.RawPluginConfig{})
	assert.Error(t, err)

	_, err = servedSources("pipeline", map[string]plugin.RawPluginConfig{"a": {}, "b": {}})
	assert.Error(t, err)

	_, err = servedSources("pipeline", map[string]plugin.RawPluginConfig{"not-a-plugin": {}})
	assert.Error(t, err)
}

// The enrolment carries the process's credential and returns what it will trust, so it is only ever made over HTTPS, not even to localhost, where another user on the machine could be listening first.
func TestEnrolmentURLRequiresHTTPS(t *testing.T) {
	_, err := enrolmentURL("https://marmot.example.com")
	assert.NoError(t, err)

	for _, bad := range []string{"http://localhost:8080", "http://127.0.0.1:8080", "http://[::1]:8080", "http://marmot.example.com", "ftp://marmot", "marmot.example.com", ""} {
		_, err := enrolmentURL(bad)
		assert.Error(t, err, bad)
	}
}

// A plugin with tools and no queries, such as Kubernetes, is served only by a process that may run tools. Found by running a real runner against kind.
func TestServedSourcesTakesToolPluginsOnlyWithAllowTools(t *testing.T) {
	require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: "servetest-tools-only", SupportsTools: true}, acceptingSource{}))
	runs := map[string]plugin.RawPluginConfig{"servetest-tools-only": {}}

	serveAllowTools = false
	_, err := servedSources("pipeline", runs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--allow-tools")

	serveAllowTools = true
	t.Cleanup(func() { serveAllowTools = false })
	sources, err := servedSources("pipeline", runs)
	require.NoError(t, err)
	require.Len(t, sources, 1)
	assert.Equal(t, "pipeline", sources[0].Name)
}

// acceptingSource stands in for a plugin whose config is always valid.
type acceptingSource struct{}

func (acceptingSource) Validate(c plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return c, nil
}
func (acceptingSource) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	return nil, nil
}

func TestVerifyAuditLogNamesAMissingPath(t *testing.T) {
	verifyWithDatabase = true
	t.Cleanup(func() { verifyWithDatabase = false })
	path := filepath.Join(t.TempDir(), "audit")
	err := verifyAuditLogCmd.RunE(verifyAuditLogCmd, []string{path})
	require.ErrorIs(t, err, os.ErrNotExist)
	require.ErrorContains(t, err, path)
}

package main_test

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/plugins/airflow/airflow"
)

// TestBinary runs the built plugin over the wire protocol Marmot uses: Serve must accept the tool and trigger manifests, Validate must refuse a bad tools allow-list, and a tool request outside the manifest's bounds must be refused before the plugin sees it.
func TestBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	bin := plugintest.Build(t, ".")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "airflow", meta.ID)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, len(airflow.ToolSpecs()))
	assert.Len(t, meta.Triggers, len(airflow.TriggerSpecs()))
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)

	cfg := pluginsdk.RawConfig{"host": "http://airflow:8080", "username": "admin", "password": "admin"}
	_, err = bin.Validate(ctx, cfg)
	assert.NoError(t, err)
	bad := pluginsdk.RawConfig{"host": "http://airflow:8080", "username": "admin", "tools": map[string]any{"dags": []any{"etl_["}}}
	_, err = bin.Validate(ctx, bad)
	assert.Error(t, err)

	_, err = bin.PlanTool(ctx, cfg, pluginsdk.ToolRequest{Tool: "pause_dag", Params: map[string]any{"dag_id": "../x"}, Identity: "user:a@example.com", Origin: "task_run:1"})
	assert.Error(t, err)
}

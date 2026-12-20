package azuredevops

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParsePipeline(t *testing.T) {
	p, err := parsePipeline(ordersYAML)
	require.NoError(t, err)
	assert.Equal(t, []repoResource{
		{Alias: "templates", Type: "git", Name: "Platform/pipeline-templates"},
		{Alias: "upstream", Type: "github", Name: "marmotdata/marmot"},
		{Alias: "self-again", Type: "git", Name: "orders-service"},
	}, p.Resources.Repositories)
	require.Len(t, p.Parameters, 3)
	assert.Equal(t, "boolean", p.Parameters[1].Type)
	assert.Equal(t, []any{"staging", "production"}, p.Parameters[0].Values)

	p, err = parsePipeline("- just\n- a list\n")
	require.NoError(t, err)
	assert.Empty(t, p.Resources.Repositories)

	_, err = parsePipeline("resources: [unclosed")
	assert.Error(t, err)
}

func TestLooksLikePipeline(t *testing.T) {
	for path, want := range map[string]bool{
		"azure-pipelines.yml": true,
		"templates/build.yml": true,
		"models/orders.yml":   false,
		"README.md":           false,
		"broken.yaml":         true,
	} {
		text := map[string]string{
			"azure-pipelines.yml": "trigger: [main]\nsteps: []\n",
			"templates/build.yml": "parameters: []\njobs: []\n",
			"models/orders.yml":   "version: 2\nmodels: []\n",
			"README.md":           "steps:\n",
			"broken.yaml":         "steps: [unclosed",
		}[path]
		assert.Equal(t, want, looksLikePipeline(path, text), path)
	}
}

func TestCheckRunParams(t *testing.T) {
	declared := []pipelineParam{
		{Name: "count", Type: "number", Default: 1},
		{Name: "region", Default: "eu"},
		{Name: "required"},
	}
	out, err := checkRunParams(declared, map[string]string{"count": "3", "required": "x"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"count": "3", "required": "x"}, out)
	_, err = checkRunParams(declared, map[string]string{"count": "three", "required": "x"})
	assert.ErrorContains(t, err, "number")
	_, err = checkRunParams(declared, map[string]string{})
	assert.ErrorContains(t, err, `"required" has no default`)
}

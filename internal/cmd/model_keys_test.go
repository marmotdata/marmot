package cmd

import (
	"bytes"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestKeepingModelKeysFromPluginsNamesOnlyVariablesThatAreSet(t *testing.T) {
	var out bytes.Buffer
	was := log.Logger
	log.Logger = zerolog.New(&out)
	t.Cleanup(func() { log.Logger = was; plugin.KeepFromPlugins(nil) })
	t.Setenv("GITHUB_TOKEN", "the-value")
	t.Setenv("MARMOT_MODEL_KEY", "x")

	keepKeysFromPlugins(config.ModelsConfig{Connections: []config.ModelConfig{{APIKeyEnv: "sk-a-key-in-the-wrong-place"}, {APIKeyEnv: "MARMOT_MODEL_KEY"}}}.APIKeyEnvNames())
	assert.Empty(t, out.String(), "nothing changes for a plugin")

	keepKeysFromPlugins(config.ModelsConfig{Connections: []config.ModelConfig{{APIKeyEnv: "GITHUB_TOKEN"}, {APIKeyEnv: "sk-a-key-in-the-wrong-place"}}}.APIKeyEnvNames())
	assert.Equal(t, 1, bytes.Count(out.Bytes(), []byte("\n")))
	assert.Contains(t, out.String(), "GITHUB_TOKEN")
	assert.NotContains(t, out.String(), "the-value")
	assert.NotContains(t, out.String(), "sk-a-key")
	assert.Equal(t, []string{"A=1"}, plugin.EnvForPlugins([]string{"GITHUB_TOKEN=x", "A=1"}))
}

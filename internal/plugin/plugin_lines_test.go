package plugin

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/go-hclog"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// servesLines makes the test binary a plugin that logs.
const servesLines = "PLUGIN_LINES_TEST"

func init() {
	if os.Getenv(servesLines) != "" {
		pluginsdk.Serve(&pluginsdk.ServeConfig{Meta: pluginsdk.Meta{ID: "talker", Name: "Talker"}, Source: talker{}})
		os.Exit(0)
	}
}

type talker struct{}

func (talker) Validate(c pluginsdk.RawConfig) (pluginsdk.RawConfig, error) { return c, nil }

func (talker) Discover(context.Context, pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	log.Debug().Msg("a debug line")
	log.Info().Msg("an info line")
	log.Warn().Int("tables", 3).Msg("a warning")
	log.Error().Msg("an error line")
	for range 500 {
		log.Warn().Msg("a repeated warning")
	}
	log.Warn().Msg("the last warning")
	return &pluginsdk.DiscoveryResult{}, nil
}

type lines struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func TestAPluginsWarningsReachTheLogAtTheirOwnLevel(t *testing.T) {
	t.Setenv(servesLines, "1")
	self, err := os.Executable()
	require.NoError(t, err)
	sum, err := pluginsdk.HashBinary(self)
	require.NoError(t, err)
	var out lines
	p, err := pluginsdk.Open(self, sum, &pluginLines{Logger: hclog.New(&hclog.LoggerOptions{Name: "plugin", Level: hclog.Warn, Output: &out})})
	require.NoError(t, err)
	defer p.Kill()
	_, err = p.Source.Discover(t.Context(), pluginsdk.RawConfig{})
	require.NoError(t, err)
	p.Kill()

	out.mu.Lock()
	defer out.mu.Unlock()
	levels := map[string]string{}
	for line := range strings.Lines(out.b.String()) {
		for _, said := range []string{"a debug line", "an info line", "a warning", "an error line", "the last warning"} {
			if strings.Contains(line, said) {
				levels[said] = line[strings.Index(line, "[") : strings.Index(line, "]")+1]
			}
		}
	}
	assert.Equal(t, map[string]string{"a warning": "[WARN]", "an error line": "[ERROR]", "the last warning": "[WARN]"}, levels)
	assert.Equal(t, sameLines+1, strings.Count(out.b.String(), "a repeated warning"), "and one line that says there are more")
}

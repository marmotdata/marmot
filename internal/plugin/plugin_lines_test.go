package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

// talkerLines is made before the plugin serves, as os.Stderr is another one from then on.
var talkerLines = hclog.New(&hclog.LoggerOptions{Output: os.Stderr, JSONFormat: true})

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
	log.Warn().Err(errors.New(`Get "https://store.test/c?comp=list&sig=SECRET\u0026x\\y": EOF`)).Msg("a failed request")
	talkerLines.Warn("an hclog warning\nof https://store.test/c?sig=SECRET", "url", "https://store.test/c?sig=SECRET", "more", []string{"https://store.test/c?sig=SECRET"})
	for range 500 {
		talkerLines.Warn("a repeated hclog warning")
	}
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
	assert.NotContains(t, out.b.String(), "SECRET")
	assert.Contains(t, out.b.String(), `https://store.test/c\": EOF`)
	assert.Contains(t, out.b.String(), `an hclog warning\nof https://store.test/c: `)
	assert.Equal(t, sameLines+1, strings.Count(out.b.String(), "a repeated hclog warning"))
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

func newLines(out *lines) hclog.Logger {
	return (&pluginLines{Logger: hclog.New(&hclog.LoggerOptions{Level: hclog.Warn, Output: out})}).Named("one")
}

func TestDifferentLinesOfAPluginEndToo(t *testing.T) {
	var out lines
	l := newLines(&out)
	for i := range 5000 {
		l.Debug(fmt.Sprintf(`{"level":"warn","message":"table %d is not readable"}`, i))
		l.Warn(fmt.Sprintf("view %d is not readable", i))
	}
	assert.Equal(t, differentLines, strings.Count(out.b.String(), "is not readable"))
	assert.Equal(t, 1, strings.Count(out.b.String(), "The plugin says more than is shown"))
	assert.Len(t, l.(*pluginLines).seen, differentLines)

	// A panic is what somebody looks for in the log.
	l.Error("panic: boom")
	l.Error("goroutine 1 [running]:")
	assert.Contains(t, out.b.String(), "goroutine 1 [running]:")
}

func TestLongLinesOfAPluginAreCountedByTheirStart(t *testing.T) {
	var out lines
	l := newLines(&out)
	long := strings.Repeat("x", messageStart)
	for i := range 100 {
		l.Debug(fmt.Sprintf(`{"level":"error","message":"%s %d"}`, long, i))
		l.Warn(fmt.Sprintf("Get https://store.test/c?sig=%d", i))
	}
	assert.Equal(t, sameLines+1, strings.Count(out.b.String(), long))
	assert.Equal(t, sameLines+1, strings.Count(out.b.String(), "https://store.test/c"))
}

func TestShownText(t *testing.T) {
	for in, want := range map[string]string{
		"no address? none":                               "no address? none",
		"see https://a.test/x?sig=S, then go":            "see https://a.test/x then go",
		`{"u":"https://a.test/?sig=S\u0026t=S","n":"b"}`: `{"u":"https://a.test/","n":"b"}`,
		`{"e":"Get \"amqp://a.test?k=S\\\\S\": EOF"}`:    `{"e":"Get \"amqp://a.test\": EOF"}`,
		"https://a.test?x=S https://b.test/#f?y=S":       "https://a.test https://b.test/#f",
		"two\nlines \x1b[31mred\u202e":                   `two\nlines \x1b[31mred\u202e`,
		"Grüße\tан":                                      "Grüße\tан",
	} {
		assert.Equal(t, want, shownText(in))
	}
}

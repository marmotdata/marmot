package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/go-hclog"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog"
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

// logged sends Marmot's own log to what it returns for one test.
func logged(t *testing.T, console bool) *lines {
	t.Helper()
	out, was := &lines{}, log.Logger
	log.Logger = zerolog.New(out).With().Timestamp().Logger()
	if console {
		log.Logger = log.Output(zerolog.ConsoleWriter{Out: out, NoColor: true})
	}
	t.Cleanup(func() { log.Logger = was })
	return out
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

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// parsed reads each line as JSON.
func (l *lines) parsed(t *testing.T) []map[string]any {
	t.Helper()
	var all []map[string]any
	for line := range strings.Lines(l.String()) {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &m), line)
		all = append(all, m)
	}
	return all
}

// talks runs the talker and waits until its last line was read.
func talks(t *testing.T) {
	t.Helper()
	t.Setenv(servesLines, "1")
	self, err := os.Executable()
	require.NoError(t, err)
	sum, err := pluginsdk.HashBinary(self)
	require.NoError(t, err)
	ctx := WithRun(t.Context(), "nightly", "run-7")
	p, err := Binary{Path: self, SHA256: sum}.open(ctx, "talker")
	require.NoError(t, err)
	defer p.Kill()
	_, err = p.Source.Discover(ctx, pluginsdk.RawConfig{})
	require.NoError(t, err)
	p.Kill()
}

func TestAPluginsWarningsReachTheLogAtTheirOwnLevel(t *testing.T) {
	out := logged(t, false)
	talks(t)
	assert.NotContains(t, out.String(), "SECRET")
	levels, times := map[any]any{}, map[any]int{}
	for _, m := range out.parsed(t) {
		assert.Equal(t, "talker", m["plugin"])
		assert.Equal(t, "nightly", m["pipeline"])
		assert.Equal(t, "run-7", m["run"])
		levels[m["message"]] = m["level"]
		times[m["message"]]++
		switch m["message"] {
		case "a warning":
			assert.InDelta(t, 3, m["tables"], 0)
		case "a failed request":
			assert.Equal(t, `Get "https://store.test/c": EOF`, m["error"])
		case `an hclog warning\nof https://store.test/c`:
			assert.Equal(t, "https://store.test/c", m["url"])
			assert.Equal(t, []any{"https://store.test/c"}, m["more"])
		}
	}
	assert.Equal(t, sameLines, times["a repeated warning"])
	assert.Equal(t, sameLines, times["a repeated hclog warning"])
	assert.Equal(t, map[any]any{
		"a warning": "warn", "an error line": "error", "a repeated warning": "warn", "the last warning": "warn", "a failed request": "warn",
		`an hclog warning\nof https://store.test/c`: "warn", "a repeated hclog warning": "warn",
		"The plugin says this more often than is shown, so it is left out for the next hour": "warn",
	}, levels)
}

func TestAPluginsLineIsOneLineOfText(t *testing.T) {
	out := logged(t, true)
	talks(t)
	assert.Regexp(t, `(?m)^\S+ WRN a warning pipeline=nightly plugin=talker run=run-7 tables=3$`, out.String())
}

func TestAFieldOfAPluginIsCutAndCannotPassForMarmots(t *testing.T) {
	out := logged(t, false)
	l := pluginLogger.of(t.Context(), "one").Named("")
	long := strings.Repeat("x", 5*fieldLength)
	l.Debug(`{"level":"warn","plugin":"two","run":"r","rows":12345678901234567890,"long":"` + long + `","list":["https://a.test/?sig=S",1],"longer":["` + long + `"],"plugin":"three","message":"` + long + `"}`)
	all := out.parsed(t)
	require.Len(t, all, 1)
	m := all[0]
	assert.Equal(t, "one", m["plugin"])
	assert.Equal(t, "two", m["plugin_plugin"])
	assert.Equal(t, "r", m["plugin_run"])
	assert.NotContains(t, m, "run")
	assert.Equal(t, []any{"https://a.test/", 1.0}, m["list"])
	assert.Contains(t, out.String(), `"rows":12345678901234567890`)
	for _, name := range []string{"message", "long", "longer"} {
		assert.Len(t, m[name], fieldLength+len("..."), name)
	}
	assert.Less(t, strings.Index(out.String(), `"message"`), strings.Index(out.String(), `"rows"`))
}

func TestALineOfAPluginHasOnlySoManyFields(t *testing.T) {
	out, l := newLines(t)
	line := `{"level":"warn","message":"wide"`
	for i := range 10 * maxFields {
		line += fmt.Sprintf(`,"field_%d":%d`, i, i)
	}
	l.Debug(line + "}")
	all := out.parsed(t)
	require.Len(t, all, 1)
	assert.Contains(t, all[0], fmt.Sprintf("field_%d", maxFields-1))
	assert.NotContains(t, all[0], fmt.Sprintf("field_%d", maxFields))
	assert.EqualValues(t, 9*maxFields, all[0]["fields_left_out"])
}

func TestWhatGoPluginSaysOfItsProcessesIsNotCounted(t *testing.T) {
	out := logged(t, false)
	l := pluginLogger.of(t.Context(), "one")
	for range 5 * sameLines {
		l.Error("plugin process exited", "plugin", "/plugins/one", "error", "signal: killed")
	}
	assert.Equal(t, 5*sameLines, strings.Count(out.String(), "plugin process exited"))
	assert.Contains(t, out.String(), `"plugin_plugin":"/plugins/one"`)
}

func newLines(t *testing.T) (*lines, *pluginLines) {
	return logged(t, false), pluginLogger.of(t.Context(), "one").Named("").(*pluginLines)
}

func TestDifferentLinesOfAPluginEndToo(t *testing.T) {
	out, l := newLines(t)
	for i := range 5000 {
		l.Debug(fmt.Sprintf(`{"level":"warn","message":"table %d is not readable"}`, i))
		l.Warn(fmt.Sprintf("view %d is not readable", i))
	}
	assert.Equal(t, differentLines, strings.Count(out.String(), "is not readable"))
	assert.Equal(t, 1, strings.Count(out.String(), "The plugin says more than is shown"))
	assert.Len(t, l.seen, differentLines)

	// A panic is what somebody looks for in the log.
	l.Error("panic: boom")
	l.Error("goroutine 1 [running]:")
	assert.Contains(t, out.String(), "goroutine 1 [running]:")
}

func TestLongLinesOfAPluginAreCountedByTheirStart(t *testing.T) {
	out, l := newLines(t)
	long := strings.Repeat("x", messageStart)
	for i := range 100 {
		l.Debug(fmt.Sprintf(`{"level":"error","message":"%s %d"}`, long, i))
		l.Warn(fmt.Sprintf("Get https://store.test/c?sig=%d", i))
	}
	assert.Equal(t, sameLines+1, strings.Count(out.String(), long))
	assert.Equal(t, sameLines+1, strings.Count(out.String(), "https://store.test/c"))
}

func TestShownText(t *testing.T) {
	for in, want := range map[string]string{
		"no address? none":                               "no address? none",
		"see https://a.test/x?sig=S, then go":            "see https://a.test/x then go",
		`{"u":"https://a.test/?sig=S\u0026t=S","n":"b"}`: `{"u":"https://a.test/","n":"b"}`,
		`{"e":"Get \"amqp://a.test?k=S\\\\S\": EOF"}`:    `{"e":"Get \"amqp://a.test\": EOF"}`,
		`https://a.test/?sig=S\S and more`:               "https://a.test/ and more",
		"https://a.test?x=S https://b.test/#f?y=S":       "https://a.test https://b.test/#f",
		"two\nlines \x1b[31mred\u202e":                   `two\nlines \x1b[31mred\u202e`,
		"Grüße\tан":                                      "Grüße\tан",
	} {
		assert.Equal(t, want, shownText(in))
	}
}

package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

type runKey struct{}

type runNames struct{ pipeline, run string }

// WithRun names the pipeline and the run that a plugin is started for, which its lines in the log then carry.
func WithRun(ctx context.Context, pipeline, run string) context.Context {
	return context.WithValue(ctx, runKey{}, runNames{pipeline, run})
}

const (
	// sameLines is how often one message of a plugin is shown within sameLinesFor, since one that warns of each table it may not read can say so a hundred thousand times.
	sameLines    = 20
	sameLinesFor = time.Hour
	// differentLines is how many messages of one process are told apart within sameLinesFor, and messageStart how many bytes of each, so that names in a message fill neither the log nor the memory.
	differentLines = 200
	messageStart   = 200
	// fieldLength is how many bytes of a message or a field are shown.
	fieldLength = 1000
	// maxFields is how many fields of a line are shown.
	maxFields = 30
)

// ownFields are the names Marmot gives a line itself, so that a plugin's field of the same name can't pass for one.
var ownFields = []string{zerolog.LevelFieldName, zerolog.MessageFieldName, zerolog.TimestampFieldName, "plugin", "pipeline", "run", "fields_left_out"}

// addressQuery matches what follows the "?" of an address, which in a signed link holds the signature. In JSON within a text a quote ends it as \".
var addressQuery = regexp.MustCompile(`(://[^\s"?]*)\?(?:[^\s"\\]|\\[^\s"])*`)

// pluginLogger is what the SDK logs with for a plugin process. Its lines go to Marmot's own log, and only its level is hclog's.
var pluginLogger = &pluginLines{Logger: hclog.New(&hclog.LoggerOptions{Level: hclog.Warn, Output: io.Discard})}

// pluginLines writes the lines of a plugin process to Marmot's log at the level the plugin wrote them at. Plugins log with zerolog, whose lines go-plugin does not know and hands on as debug.
type pluginLines struct {
	hclog.Logger
	plugin string
	names  runNames
	// counts is set for what the plugin says. What go-plugin says of its process is always shown.
	counts bool

	mu    sync.Mutex
	since time.Time
	seen  map[string]int
	// more is set once a message found no room in seen.
	more bool
	// ended is set once the plugin panicked, whose trace is shown whatever it said before.
	ended bool
}

// of is the logger for one process of a plugin.
func (l *pluginLines) of(ctx context.Context, plugin string) *pluginLines {
	names, _ := ctx.Value(runKey{}).(runNames)
	return &pluginLines{Logger: l.Logger, plugin: plugin, names: names}
}

// nameOfBinary is the plugin's name by its file, for one whose metadata has not been read.
func nameOfBinary(path string) string {
	return strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "marmot-plugin-"), ".exe")
}

// Named is called by go-plugin once for each plugin process, for what the plugin itself says.
func (l *pluginLines) Named(string) hclog.Logger {
	return &pluginLines{Logger: l.Logger, plugin: l.plugin, names: l.names, counts: true}
}

func (l *pluginLines) Debug(msg string, _ ...any) {
	if !strings.HasPrefix(msg, "{") {
		return
	}
	said, fields, ok := parseLine(msg)
	if !ok {
		return
	}
	switch said[zerolog.LevelFieldName] {
	case "warn":
		l.show(hclog.Warn, said[zerolog.MessageFieldName], fields)
	case "error", "fatal", "panic":
		l.show(hclog.Error, said[zerolog.MessageFieldName], fields)
	}
}

// Warn and Error are called for a plugin that logs with hclog, for the trace of a panic and for what go-plugin itself has to say.
func (l *pluginLines) Warn(msg string, args ...any) { l.show(hclog.Warn, msg, argFields(args)) }

func (l *pluginLines) Error(msg string, args ...any) { l.show(hclog.Error, msg, argFields(args)) }

type lineField struct {
	name  string
	value any
}

// parseLine reads a line of zerolog's and keeps its fields in the order they were written.
func parseLine(line string) (map[string]string, []lineField, bool) {
	d := json.NewDecoder(strings.NewReader(line))
	d.UseNumber()
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, nil, false
	}
	said := map[string]string{}
	var fields []lineField
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return nil, nil, false
		}
		name, _ := t.(string)
		var value any
		if d.Decode(&value) != nil {
			return nil, nil, false
		}
		switch name {
		case zerolog.LevelFieldName, zerolog.MessageFieldName:
			said[name] = fmt.Sprint(value)
		case zerolog.TimestampFieldName:
		default:
			fields = append(fields, lineField{name, value})
		}
	}
	return said, fields, true
}

func argFields(args []any) []lineField {
	var fields []lineField
	for i := 0; i+1 < len(args); i += 2 {
		// go-plugin adds when the plugin wrote the line, which is now.
		if name := fmt.Sprint(args[i]); name != "timestamp" {
			fields = append(fields, lineField{name, args[i+1]})
		}
	}
	return fields
}

// show logs a message with its fields, unless the plugin has said too much.
func (l *pluginLines) show(level hclog.Level, message string, fields []lineField) {
	message = shownText(message)
	if !l.counts {
		l.write(level, message, fields)
		return
	}
	start := cut(message, messageStart)
	switch n, more := l.count(start); {
	case more:
		l.write(level, "The plugin says more than is shown, so nothing new it says is shown for the next hour", nil)
	case n > 0 && n <= sameLines:
		l.write(level, message, fields)
	case n == sameLines+1:
		l.write(level, "The plugin says this more often than is shown, so it is left out for the next hour", []lineField{{"said", start}})
	}
}

// write puts one line in Marmot's log: whose it is, the message and then the plugin's own fields.
func (l *pluginLines) write(level hclog.Level, message string, fields []lineField) {
	var e *zerolog.Event
	switch {
	case level == hclog.Error && l.IsError():
		e = log.Error()
	case level == hclog.Warn && l.IsWarn():
		e = log.Warn()
	default:
		return
	}
	e = e.Str("plugin", l.plugin)
	if l.names.pipeline != "" {
		e = e.Str("pipeline", l.names.pipeline)
	}
	if l.names.run != "" {
		e = e.Str("run", l.names.run)
	}
	e = e.Str(zerolog.MessageFieldName, shorten(message))
	if more := len(fields) - maxFields; more > 0 {
		e = e.Int("fields_left_out", more)
		fields = fields[:maxFields]
	}
	written := map[string]bool{}
	for _, f := range fields {
		name := cut(shownText(f.name), messageStart)
		if slices.Contains(ownFields, name) {
			name = "plugin_" + name
		}
		if !written[name] {
			written[name] = true
			e = e.Interface(name, shownValue(f.value))
		}
	}
	e.Send()
}

// count returns how often the message has come within sameLinesFor, or 0 for one there was no room for, and whether that is the first such.
func (l *pluginLines) count(message string) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil || time.Since(l.since) > sameLinesFor {
		l.since, l.seen, l.more = time.Now(), map[string]int{}, false
	}
	if !l.ended && (strings.HasPrefix(message, "panic: ") || strings.HasPrefix(message, "fatal error: ")) {
		l.ended, l.seen, l.more = true, map[string]int{}, false
	}
	if _, known := l.seen[message]; !known && len(l.seen) >= differentLines {
		first := !l.more
		l.more = true
		return 0, first
	}
	l.seen[message]++
	return l.seen[message], false
}

// shownText is a plugin's text without the queries of addresses, on one line and with nothing a terminal would act on.
func shownText(s string) string {
	s = addressQuery.ReplaceAllString(s, "$1")
	if !strings.ContainsFunc(s, unshown) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if unshown(r) {
			b.WriteString(strings.Trim(strconv.QuoteRuneToASCII(r), "'"))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func unshown(r rune) bool { return r != '\t' && !strconv.IsPrint(r) }

// cut is the start of a text, of at most n bytes.
func cut(s string, n int) string {
	return strings.ToValidUTF8(strings.Clone(s[:min(len(s), n)]), "")
}

func shorten(s string) string {
	if len(s) <= fieldLength {
		return s
	}
	return cut(s, fieldLength) + "..."
}

// shownValue is a field's value as the log shows it: numbers and the like as they are, texts through shownText, and what is long in all as a text that is cut.
func shownValue(v any) any {
	switch v := v.(type) {
	case nil, bool, int, int64, float64, json.Number:
		return v
	case string:
		return shorten(shownText(v))
	case []any, map[string]any:
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		shown := shownParts(v)
		if enc.Encode(shown) != nil {
			return ""
		}
		if text := strings.TrimSuffix(b.String(), "\n"); len(text) > fieldLength {
			return shorten(shownText(text))
		}
		return shown
	default:
		return shorten(shownText(fmt.Sprint(v)))
	}
}

func shownParts(v any) any {
	switch v := v.(type) {
	case string:
		return shownText(v)
	case []any:
		out := make([]any, len(v))
		for i, p := range v {
			out[i] = shownParts(p)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for name, p := range v {
			out[shownText(name)] = shownParts(p)
		}
		return out
	}
	return v
}

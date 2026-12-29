package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
)

// External plugins are standalone marmot-plugin-* binaries built on
// github.com/marmotdata/plugin-sdk. Marmot launches them on demand via
// go-plugin and talks to them over gRPC: once at load time to read
// their metadata, then once per Validate or Discover call.

// PluginsDirEnvVar overrides the directory scanned for locally
// installed plugins.
const PluginsDirEnvVar = "MARMOT_PLUGINS_DIR"

// CacheDirEnvVar overrides the directory downloaded plugins are cached in.
const CacheDirEnvVar = "MARMOT_PLUGIN_CACHE_DIR"

// DefaultPluginsDir returns ~/.marmot/plugins, the default directory
// for locally installed plugins.
func DefaultPluginsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".marmot", "plugins")
}

// dirs are what UseDirs named.
var dirs atomic.Pointer[pluginDirs]

type pluginDirs struct{ plugins, cache string }

// UseDirs names the plugins and cache directories for a process that is not handed the variables they come from. The local runner is told where the server's are, since how far up a binary's ownership is checked depends on them.
func UseDirs(plugins, cache string) { dirs.Store(&pluginDirs{plugins, cache}) }

// PluginsDir resolves the local plugins directory from the environment,
// falling back to the default.
func PluginsDir() string {
	if d := dirs.Load(); d != nil {
		return d.plugins
	}
	if dir := os.Getenv(PluginsDirEnvVar); dir != "" {
		return dir
	}
	return DefaultPluginsDir()
}

// CacheDir resolves the plugin cache directory. Downloaded plugins are
// stored under <registry>/<name>/<version>/<os>_<arch>/ inside it.
func CacheDir() string {
	if d := dirs.Load(); d != nil {
		return d.cache
	}
	if dir := os.Getenv(CacheDirEnvVar); dir != "" {
		return dir
	}
	return filepath.Join(PluginsDir(), "cache")
}

// LoadBinary registers the external plugin binary at path in the
// global registry. The first registration of an ID wins; a binary
// whose ID is already registered is skipped. Load failures are logged,
// not returned: one broken plugin must not take down the rest.
func LoadBinary(path string) {
	var registered bool
	err := fault.Try(fault.About{"plugin": path}, "Loading a plugin failed", func() (err error) {
		registered, err = registerExternalPlugin(path)
		return err
	})
	if err != nil {
		// Until it runs, its file name is all that says which plugin it is.
		GetRegistry().refuse(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "marmot-plugin-"), ".exe"), err)
		log.Error().Err(err).Str("plugin", path).Msg("Failed to load external plugin")
		return
	}
	if registered {
		log.Info().Str("plugin", path).Msg("Loaded external plugin")
	}
}

// ReplaceBinary registers the plugin binary at path under id, replacing whatever is registered there, so a plugin can move to another version without a restart. The binary must report id as its own: a cached binary never gets to stand in for a different plugin.
func ReplaceBinary(id, path string) error {
	meta, source, err := openExternalPlugin(path)
	if err == nil && meta.ID != id {
		err = fmt.Errorf("plugin binary %s reports id %q, want %q", path, meta.ID, id)
	}
	if err != nil {
		GetRegistry().refuse(id, err)
		return err
	}
	GetRegistry().Replace(*meta, source)
	log.Info().Str("plugin", path).Str("id", id).Msg("Replaced external plugin")
	return nil
}

// registerExternalPlugin launches the plugin binary just long enough
// to read its metadata, then registers it as an ExternalSource. It
// reports whether the plugin was registered: a plugin whose ID is
// already taken is skipped, because the first registration wins and a
// plugin cannot shadow a built-in or another plugin that loaded
// earlier.
func registerExternalPlugin(path string) (bool, error) {
	meta, source, err := openExternalPlugin(path)
	if err != nil {
		return false, err
	}

	if _, err := GetRegistry().Get(meta.ID); err == nil {
		log.Debug().Str("plugin", path).Str("id", meta.ID).Msg("Plugin already registered, skipping")
		return false, nil
	}

	if err := GetRegistry().Register(*meta, source); err != nil {
		// Lost a race with a concurrent loader; the first registration
		// wins, same as the check above.
		log.Debug().Str("plugin", path).Str("id", meta.ID).Msg("Plugin already registered, skipping")
		return false, nil
	}
	return true, nil
}

// openExternalPlugin checks a plugin binary can be trusted, launches it just long enough to read its metadata and refuses it if it says it does not work with this Marmot.
func openExternalPlugin(path string) (*pluginsdk.Meta, Source, error) {
	if err := checkBinaryTrust(path); err != nil {
		return nil, nil, err
	}
	sum, err := pluginsdk.HashBinary(path)
	if err != nil {
		return nil, nil, err
	}
	return openPinnedPlugin(Binary{Path: path, SHA256: sum})
}

// LoadPinnedBinary registers the plugin binary under id only if it still has the checksum it was chosen with and reports that id. The local runner uses it to run exactly the plugins the server registered.
func LoadPinnedBinary(id string, binary Binary) error {
	if err := checkBinaryTrust(binary.Path); err != nil {
		return err
	}
	meta, source, err := openPinnedPlugin(binary)
	if err != nil {
		return err
	}
	if meta.ID != id {
		return fmt.Errorf("plugin binary %s reports id %q, want %q", binary.Path, meta.ID, id)
	}
	GetRegistry().Replace(*meta, source)
	return nil
}

func openPinnedPlugin(binary Binary) (*pluginsdk.Meta, Source, error) {
	process, err := binary.open()
	if err != nil {
		return nil, nil, err
	}
	defer process.Kill()

	sdkMeta, err := process.Source.GetMeta(context.Background())
	if err != nil {
		return nil, nil, fmt.Errorf("fetching plugin metadata: %w", err)
	}
	if sdkMeta.ID == "" {
		return nil, nil, fmt.Errorf("plugin metadata has no id")
	}
	// A binary loaded this way runs with Marmot's own rights, so it only ever gets a core ID: one that claims a namespaced ID, or anything a path or a key could be confused by, is refused before it is registered.
	if err := ValidateCoreID(sdkMeta.ID); err != nil {
		return nil, nil, err
	}
	if err := checkCompatibility(sdkMeta); err != nil {
		return nil, nil, err
	}

	return sdkMeta, &ExternalSource{binary: binary, meta: *sdkMeta}, nil
}

// Binary is a plugin binary Marmot has decided to trust, pinned to the sha256 it had at that moment so every later launch runs exactly those bytes.
type Binary struct {
	Path   string
	SHA256 []byte
}

func (b Binary) open() (*pluginsdk.PluginProcess, error) {
	cmd, err := b.tiedCommand()
	if err != nil {
		return nil, err
	}
	starting.Add(1)
	defer starting.Add(-1)
	process, err := pluginsdk.OpenWithOptions(b.Path, nil, pluginLogger, pluginsdk.OpenOptions{Cmd: cmd})
	if err != nil {
		return nil, err
	}
	started.Range(func(p, _ any) bool {
		if p.(*pluginsdk.PluginProcess).Exited() {
			started.Delete(p)
		}
		return true
	})
	started.Store(process, nil)
	return process, nil
}

// ExternalSource adapts an external plugin binary to the internal
// Source interface. Each call spawns the plugin process, performs the
// call over gRPC, and kills the process again.
type ExternalSource struct {
	binary Binary
	meta   pluginsdk.Meta
}

// Meta returns the metadata the binary reported when it was registered.
func (s *ExternalSource) Meta() pluginsdk.Meta {
	return s.meta
}

// Binary returns the pinned plugin binary so the instance manager can
// keep a long-running process of the same plugin for data queries.
func (s *ExternalSource) Binary() Binary {
	return s.binary
}

func (s *ExternalSource) Validate(config RawPluginConfig) (RawPluginConfig, error) {
	config, err := settle(s.meta, config)
	if err != nil {
		return nil, err
	}
	process, err := s.binary.open()
	if err != nil {
		return nil, err
	}
	defer process.Kill()

	validated, err := process.Source.Validate(context.Background(), pluginsdk.RawConfig(config))
	if err != nil {
		return nil, err
	}
	return RawPluginConfig(validated), nil
}

func (s *ExternalSource) Discover(ctx context.Context, config RawPluginConfig) (*DiscoveryResult, error) {
	config, err := settle(s.meta, config)
	if err != nil {
		return nil, err
	}
	process, err := s.binary.open()
	if err != nil {
		return nil, err
	}
	defer process.Kill()

	sdkResult, err := process.Source.Discover(ctx, pluginsdk.RawConfig(config))
	if err != nil {
		return nil, err
	}

	return convertDiscoveryResult(sdkResult)
}

// convertDiscoveryResult converts the SDK result into the internal
// DiscoveryResult via a JSON round trip.
func convertDiscoveryResult(sdkResult *pluginsdk.DiscoveryResult) (*DiscoveryResult, error) {
	data, err := json.Marshal(sdkResult)
	if err != nil {
		return nil, fmt.Errorf("marshaling discovery result: %w", err)
	}

	var result DiscoveryResult
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("unmarshaling discovery result: %w", err)
	}
	return &result, nil
}

var pluginLogger hclog.Logger = &pluginLines{Logger: hclog.New(&hclog.LoggerOptions{
	Name:   "plugin",
	Level:  hclog.Warn,
	Output: os.Stderr,
})}

const (
	// sameLines is how often one message of a plugin is shown within sameLinesFor, since one that warns of each table it may not read can say so a hundred thousand times.
	sameLines    = 20
	sameLinesFor = time.Hour
	// differentLines is how many messages of one process are told apart within sameLinesFor, and messageStart how many bytes of each, so that names in a message fill neither the log nor the memory.
	differentLines = 200
	messageStart   = 200
)

// addressQuery matches what follows the "?" of an address, which in a signed link holds the signature. In a line of JSON a quote ends it as \" and a backslash in it is written twice.
var addressQuery = regexp.MustCompile(`(://[^\s"?]*)\?(?:[^\s"\\]|\\\\|\\u[0-9a-fA-F]{4})*`)

// pluginLines gives a plugin's lines the level it wrote them at. Plugins log with zerolog, whose lines go-plugin does not know and hands on as debug.
type pluginLines struct {
	hclog.Logger
	mu    sync.Mutex
	since time.Time
	seen  map[string]int
	// more is set once a message found no room in seen.
	more bool
	// ended is set once the plugin panicked, whose trace is shown whatever it said before.
	ended bool
}

// Named is called by go-plugin once for each plugin process.
func (l *pluginLines) Named(name string) hclog.Logger {
	return &pluginLines{Logger: l.Logger.Named(name)}
}

func (l *pluginLines) Debug(msg string, args ...any) {
	var line struct {
		Level   string `json:"level"`
		Message string `json:"message"`
	}
	if !strings.HasPrefix(msg, "{") || json.Unmarshal([]byte(msg), &line) != nil {
		l.Logger.Debug(msg, args...)
		return
	}
	switch line.Level {
	case "warn":
		l.show(hclog.Warn, line.Message, msg, args)
	case "error", "fatal", "panic":
		l.show(hclog.Error, line.Message, msg, args)
	default:
		l.Logger.Debug(msg, args...)
	}
}

// Warn and Error are called for a plugin that logs with hclog, for the trace of a panic and for what go-plugin itself has to say.
func (l *pluginLines) Warn(msg string, args ...any) { l.show(hclog.Warn, msg, msg, args) }

func (l *pluginLines) Error(msg string, args ...any) { l.show(hclog.Error, msg, msg, args) }

// show logs a line, of which message is the part that lines are told apart by, unless there have been too many.
func (l *pluginLines) show(level hclog.Level, message, line string, args []any) {
	message = shownText(message)
	message = strings.ToValidUTF8(strings.Clone(message[:min(len(message), messageStart)]), "")
	switch n, more := l.count(message); {
	case more:
		l.Log(level, "The plugin says more than is shown")
	case n > 0 && n <= sameLines:
		shown := make([]any, len(args))
		for i, a := range args {
			shown[i] = shownArg(a)
		}
		l.Log(level, shownText(line), shown...)
	case n == sameLines+1:
		l.Log(level, "The plugin says this more often than is shown", "message", message)
	}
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

func shownArg(a any) any {
	switch v := a.(type) {
	case nil, bool, int, int64, float64, time.Duration:
		return v
	case string:
		return shownText(v)
	default:
		return shownText(fmt.Sprint(v))
	}
}

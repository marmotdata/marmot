package githubconnect

import (
	"slices"
	"strings"
)

// The GitHub plugin decodes its config through sigs.k8s.io/yaml into
// encoding/json, which matches a key to a struct field case-insensitively
// with Unicode simple folding, identical to strings.EqualFold (the v1
// default MatchCaseSensitiveDelimiter in encoding/json/v2_options.go; the
// pre-v2 decoder's foldName is the same), and when several keys match one
// field the last decoded wins. So "TOKEN", "toKen" (Kelvin sign) and "token" all set the plugin's
// token, and a key Marmot reserves must be matched the same way, or a
// spelling it does not see could override the value it sets.

// configKeys returns every key of config that encoding/json would decode
// into a field named name, sorted.
func configKeys(config map[string]any, name string) []string {
	var keys []string
	for k := range config {
		if strings.EqualFold(k, name) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// DeleteConfigKey removes name from config in every spelling the plugin
// would read as name.
func DeleteConfigKey(config map[string]any, name string) {
	for _, k := range configKeys(config, name) {
		delete(config, k)
	}
}

// SetConfigKey sets name in config to value and removes every other
// spelling of it, so the plugin reads value and nothing else.
func SetConfigKey(config map[string]any, name string, value any) {
	DeleteConfigKey(config, name)
	config[name] = value
}

// UsesConnection reports whether a run of the plugin on this config would be given a token for its connection. A token of the config's own wins over a connection, as it does in Inject.
func UsesConnection(pluginID string, config map[string]any) bool {
	if pluginID != PluginID {
		return false
	}
	if token, _ := config[TokenKey].(string); token != "" {
		return false
	}
	for _, k := range configKeys(config, ConnectionKey) {
		if v := config[k]; v != nil && v != "" {
			return true
		}
	}
	return false
}

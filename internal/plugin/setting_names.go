package plugin

import (
	"slices"
	"strings"
)

// SameSetting reports whether a plugin takes two names, or two dotted paths, for the same setting. A plugin reads its config as JSON, where a name matches in any letter case. Whatever looks a setting up to guard, mask, encrypt or restore it goes by this, so that none of them passes over a name another one knows.
func SameSetting(a, b string) bool {
	return strings.EqualFold(a, b)
}

// SettingKeys lists the keys of config that a plugin takes for the setting called name, in order.
func SettingKeys(config map[string]interface{}, name string) []string {
	var keys []string
	for key := range config {
		if SameSetting(key, name) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// settingValue is what config holds for the setting called name: under that very name if it is there, otherwise under the spelling a plugin would read last.
func settingValue(config map[string]interface{}, name string) (interface{}, bool) {
	if value, ok := config[name]; ok {
		return value, true
	}
	keys := SettingKeys(config, name)
	if len(keys) == 0 {
		return nil, false
	}
	return config[keys[len(keys)-1]], true
}

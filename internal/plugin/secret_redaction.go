package plugin

import (
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// RedactedText stands in for whatever is taken out of a message.
const RedactedText = "[redacted]"

// minSubstringSecretLength is the length below which a secret is replaced only where it stands as a word of its own: replacing a short value inside other words mangles the message and spells the value out to whoever reads it.
const minSubstringSecretLength = 8

// SecretValues lists the values config holds in the fields configSpec marks sensitive, including each value of a sensitive map or list, found by comparing config with its masked copy.
func SecretValues(config map[string]interface{}, configSpec []pluginsdk.ConfigField) []string {
	if config == nil {
		return nil
	}
	masked := MaskSensitiveFieldsFromSpec(config, configSpec)
	return appendMaskedValues(nil, config, map[string]interface{}(masked))
}

// SecretValuesForPlugin is SecretValues for the plugin with this ID, or nothing when the plugin is not loaded.
func SecretValuesForPlugin(pluginID string, config map[string]interface{}) []string {
	entry, err := GetRegistry().Get(pluginID)
	if err != nil {
		return nil
	}
	return SecretValues(config, entry.Meta.ConfigSpec)
}

func appendMaskedValues(values []string, original, masked interface{}) []string {
	if m, ok := masked.(string); ok && m == SensitiveMask {
		if o, ok := original.(string); ok && o == SensitiveMask {
			return values
		}
		return append(values, StringLeaves(original)...)
	}
	switch o := original.(type) {
	case map[string]interface{}:
		if m, ok := masked.(map[string]interface{}); ok {
			for key, nested := range o {
				shown, ok := m[key]
				if !ok {
					// Left out of what is shown.
					values = append(values, StringLeaves(nested)...)
					continue
				}
				values = appendMaskedValues(values, nested, shown)
			}
		}
	case []interface{}:
		if m, ok := masked.([]interface{}); ok && len(m) == len(o) {
			for i := range o {
				values = appendMaskedValues(values, o[i], m[i])
			}
		}
	}
	return values
}

// StringLeaves lists every non-empty string held in value, however deeply it is nested in maps and lists.
func StringLeaves(value interface{}) []string {
	var values []string
	var walk func(interface{})
	walk = func(value interface{}) {
		switch v := value.(type) {
		case string:
			if v != "" {
				values = append(values, v)
			}
		case map[string]interface{}:
			for _, nested := range v {
				walk(nested)
			}
		case []interface{}:
			for _, nested := range v {
				walk(nested)
			}
		}
	}
	walk(value)
	return values
}

var whitespace = regexp.MustCompile(`\s+`)

// SecretRedactor returns a function that replaces each of values in a message, longest first so a value that contains a shorter one is replaced whole; a value shorter than minSubstringSecretLength is replaced only where it stands as a word of its own.
func SecretRedactor(values []string) func(string) string {
	values = slices.Clone(values)
	slices.SortStableFunc(values, func(a, b string) int { return len(b) - len(a) })
	patterns := make([]*regexp.Regexp, 0, len(values))
	for _, v := range values {
		if strings.TrimSpace(v) == "" || v == SensitiveMask {
			continue
		}
		if len(v) < minSubstringSecretLength {
			patterns = append(patterns, WholeWordPattern(v))
		} else {
			// A driver may indent the lines of what it quotes
			patterns = append(patterns, regexp.MustCompile(whitespace.ReplaceAllString(regexp.QuoteMeta(v), `\s+`)))
		}
	}
	return func(msg string) string {
		for _, p := range patterns {
			msg = p.ReplaceAllLiteralString(msg, RedactedText)
		}
		return msg
	}
}

// WholeWordPattern matches v only where it is not part of a longer word, so a database called "orders" leaves "reorders" alone.
func WholeWordPattern(v string) *regexp.Regexp {
	pattern := regexp.QuoteMeta(v)
	if isWordByte(v[0]) {
		pattern = `\b` + pattern
	}
	if isWordByte(v[len(v)-1]) {
		pattern += `\b`
	}
	return regexp.MustCompile(pattern)
}

func isWordByte(b byte) bool {
	return b == '_' || ('0' <= b && b <= '9') || ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z')
}

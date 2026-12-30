package runs

import (
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// LessSafeSetting is the one setting that would let a test get past what it stopped at, by giving up some protection. Marmot never changes it itself: a client says what is given up and the person decides.
type LessSafeSetting struct {
	// Reason is plaintext when the server doesn't use TLS, and certificate when nobody Marmot trusts vouches for the one it shows.
	Reason string `json:"reason" enums:"plaintext,certificate"`
	// Setting takes Value to go on, which is true or false for a switch and text for a choice.
	// A setting in a group is named with its group, such as tls.enabled.
	Setting string `json:"setting" example:"ssl_mode"`
	Value   any    `json:"value"`
} // @name LessSafeSetting

// What Go's TLS client and the drivers for SQL Server, PostgreSQL, MySQL and NATS say, which reaches Marmot as text. A closed connection or no answer is no sign of either.
var (
	speaksPlainText = regexp.MustCompile(`first record does not look like a TLS handshake|server gave HTTP response to HTTPS client|server does not support encryption|server refused TLS connection|server does not support TLS|nats: secure connection not available`)
	// A certificate for another name or out of date is left out: that is a server to look at and not one to trust.
	unknownIssuer = regexp.MustCompile(`x509: (certificate signed by unknown authority|cannot validate certificate for \S+ because it doesn't contain any IP SANs|certificate relies on legacy Common Name field)`)
)

// The names plugins give the switches, and the value that weakens each.
var (
	encrypts = []string{"tls", "ssl", "secure", "encrypt"}
	trusts   = map[string]bool{
		"tls_insecure": true, "tls_skip_verify": true, "ssl_skip_verify": true, "insecure_skip_verify": true, "trust_server_certificate": true,
		"verify_ssl": false,
	}
)

// The choices that PostgreSQL, MySQL and what speaks their protocols have in place of a switch, and the one that gives up what stopped the test.
var choices = map[string]map[string]string{
	"plaintext":   {"ssl_mode": "disable", "tls": "false"},
	"certificate": {"tls": "skip-verify"},
}

// FindLessSafeSetting returns the setting for what a failed test says, or nil when the test says neither thing clearly, the plugin has no such switch or it is set already.
func FindLessSafeSetting(message string, spec []pluginsdk.ConfigField, config plugin.RawPluginConfig) *LessSafeSetting {
	reason := ""
	switch {
	case unknownIssuer.MatchString(message):
		reason = "certificate"
	case speaksPlainText.MatchString(message):
		reason = "plaintext"
	default:
		return nil
	}
	for _, f := range spec {
		if f.Hidden {
			continue
		}
		if weaker, ok := choices[reason][f.Name]; ok && offers(f, weaker) && valueOf(f, config) != weaker {
			return &LessSafeSetting{Reason: reason, Setting: f.Name, Value: weaker}
		}
		if on, found := groupSwitch(f); found && reason == "plaintext" && slices.Contains(encrypts, f.Name) {
			group, _ := config[f.Name].(map[string]any)
			if isOn(on, group) {
				return &LessSafeSetting{Reason: reason, Setting: f.Name + "." + on.Name, Value: false}
			}
		}
		if f.Type != pluginsdk.FieldTypeBool {
			continue
		}
		weak, known := trusts[f.Name]
		if reason == "plaintext" {
			weak, known = false, slices.Contains(encrypts, f.Name)
		}
		if known && isOn(f, config) != weak {
			return &LessSafeSetting{Reason: reason, Setting: f.Name, Value: weak}
		}
	}
	return nil
}

// groupSwitch is the switch of a group of settings that is turned on and off as a whole, as Kafka's TLS is.
func groupSwitch(f pluginsdk.ConfigField) (pluginsdk.ConfigField, bool) {
	if f.Type != pluginsdk.FieldTypeObject || f.IsArray {
		return pluginsdk.ConfigField{}, false
	}
	i := slices.IndexFunc(f.Fields, func(s pluginsdk.ConfigField) bool { return s.Name == "enabled" && s.Type == pluginsdk.FieldTypeBool && !s.Hidden })
	if i < 0 {
		return pluginsdk.ConfigField{}, false
	}
	return f.Fields[i], true
}

func offers(f pluginsdk.ConfigField, value string) bool {
	return slices.ContainsFunc(f.Options, func(o pluginsdk.FieldOption) bool { return o.Value == value })
}

// valueOf is what a setting has now. An empty one gets the plugin's default.
func valueOf(f pluginsdk.ConfigField, config plugin.RawPluginConfig) any {
	if value, set := config[f.Name]; set && value != "" {
		return value
	}
	return f.Default
}

func isOn(f pluginsdk.ConfigField, config plugin.RawPluginConfig) bool {
	switch v := valueOf(f, config).(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(v, "true")
	}
	return false
}

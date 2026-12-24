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
	// Setting takes Value to go on.
	Setting string `json:"setting" example:"tls"`
	Value   bool   `json:"value"`
} // @name LessSafeSetting

// What Go's TLS client and the SQL Server driver say, which reaches Marmot as text. A closed connection or no answer is no sign of either.
var (
	speaksPlainText = regexp.MustCompile(`first record does not look like a TLS handshake|server gave HTTP response to HTTPS client|server does not support encryption`)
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
		if f.Type != pluginsdk.FieldTypeBool || f.Hidden {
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

func isOn(f pluginsdk.ConfigField, config plugin.RawPluginConfig) bool {
	value, set := config[f.Name]
	if !set {
		value = f.Default
	}
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(v, "true")
	}
	return false
}

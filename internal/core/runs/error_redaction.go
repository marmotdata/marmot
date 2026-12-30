package runs

import (
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/marmotdata/marmot/internal/plugin"
)

// minRedactedValueLength keeps very short settings, such as a two letter region, from blanking out ordinary words in an error.
const minRedactedValueLength = 3

// networkAddress matches the ways an error names a place on the network: a URL, a bracketed IPv6 address with its zone, an IPv4 address and a host name followed by a port, so an address the host name resolved to is caught even though it is not in the config.
var networkAddress = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>]+|\[[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*(?:%[\w.-]+)?\](?::\d{1,5})?|\b(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?\b|\b[A-Za-z][A-Za-z0-9_-]*(?:\.[A-Za-z0-9_-]+)*:\d{1,5}\b`)

// ipv6Candidate finds text that may be an unbracketed IPv6 address, with its zone; redactIPv6 keeps only what parses as one.
var ipv6Candidate = regexp.MustCompile(`[0-9A-Fa-f:]*:[0-9A-Fa-f:]*:[0-9A-Fa-f:.]*(?:%[\w.-]+)?`)

// lookupName matches the name in a failed DNS lookup, which is a host whatever it resolved from.
var lookupName = regexp.MustCompile(`\blookup [^\s:]+`)

// portNumber matches a port named on its own, as in "listening on port 5433".
var portNumber = regexp.MustCompile(`(?i)\b(ports?\s+)\d{1,5}\b`)

// connectionStringPair matches one setting of a key and value connection string, such as "user=etl" or "Server=sql01;".
var connectionStringPair = regexp.MustCompile(`([A-Za-z][A-Za-z ]*?)\s*=\s*([^;\s]+)`)

// RedactRunForViewer keeps only the settings every plugin shares and takes the connection detail out of the run's error and warnings, for callers who may view ingestion but not manage it
func RedactRunForViewer(run *plugin.Run) {
	run.ErrorMessage = redactConnectionDetail(run.ErrorMessage, run.Config)
	if run.Summary != nil {
		summary := *run.Summary
		summary.Warnings = redactWarnings(summary.Warnings, run.Config)
		summary.Missing = redactMissing(summary.Missing, run.Config)
		run.Summary = &summary
	}
	run.Config = plugin.SharedConfigFields(run.Config)
}

// redactConnectionDetailPtr is redactConnectionDetail for the optional text fields of a job run.
func redactConnectionDetailPtr(message *string, config map[string]interface{}) *string {
	if message == nil {
		return nil
	}
	redacted := redactConnectionDetail(*message, config)
	return &redacted
}

// redactConnectionDetail takes out of message every network address and every value of the config's own settings, the ones SharedConfigFields leaves out, including the host, user and database inside a connection string, since a caller shown only the shared settings must not read the rest in an error.
func redactConnectionDetail(message string, config map[string]interface{}) string {
	if message == "" {
		return message
	}
	message = networkAddress.ReplaceAllString(message, plugin.RedactedText)
	message = redactIPv6(message)
	message = lookupName.ReplaceAllString(message, "lookup "+plugin.RedactedText)
	message = portNumber.ReplaceAllString(message, "${1}"+plugin.RedactedText)
	for _, p := range connectionPatterns(config) {
		message = p.ReplaceAllLiteralString(message, plugin.RedactedText)
	}
	return message
}

// redactIPv6 replaces each unbracketed IPv6 address that stands on its own, leaving times such as 11:37:51 and names such as std::string alone.
func redactIPv6(message string) string {
	var b strings.Builder
	last := 0
	for _, loc := range ipv6Candidate.FindAllStringIndex(message, -1) {
		start, end := loc[0], loc[1]
		if start > 0 && isWordOrColon(message[start-1]) || end < len(message) && isWordOrColon(message[end]) {
			continue
		}
		address, _, _ := strings.Cut(message[start:end], "%")
		if net.ParseIP(strings.TrimRight(address, ".")) == nil {
			continue
		}
		b.WriteString(message[last:start])
		b.WriteString(plugin.RedactedText)
		last = end
	}
	if last == 0 {
		return message
	}
	b.WriteString(message[last:])
	return b.String()
}

func isWordOrColon(c byte) bool {
	return c == ':' || c == '_' || ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

// connectionPatterns matches each value of the config's own settings as a whole word, longest first, with the parts of any connection string among them, and a host name also when a resolver puts a further label in front of it.
func connectionPatterns(config map[string]interface{}) []*regexp.Regexp {
	shared := plugin.SharedConfigFields(config)
	var values []string
	for key, value := range config {
		if _, ok := shared[key]; ok {
			continue
		}
		for _, v := range append(plugin.StringLeaves(value), numberLeaves(value)...) {
			values = append(values, v)
			values = append(values, connectionStringParts(v)...)
		}
	}
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })

	patterns := make([]*regexp.Regexp, 0, len(values))
	seen := map[string]bool{}
	for _, v := range values {
		if len(v) < minRedactedValueLength || v == plugin.SensitiveMask || seen[v] {
			continue
		}
		seen[v] = true
		if looksLikeHostName(v) {
			patterns = append(patterns, regexp.MustCompile(`\b(?:[A-Za-z0-9-]+\.)*`+regexp.QuoteMeta(v)+`\b`))
			continue
		}
		patterns = append(patterns, plugin.WholeWordPattern(v))
	}
	return patterns
}

// connectionStringParts lists the host, port, user and database of a URL, or the values of a key and value connection string, leaving out the password, which a config holds as a secret anyway.
func connectionStringParts(v string) []string {
	if strings.Contains(v, "://") {
		u, err := url.Parse(v)
		if err != nil {
			return nil
		}
		parts := []string{u.Hostname(), u.Port(), u.User.Username()}
		for _, segment := range strings.Split(strings.Trim(u.Path, "/"), "/") {
			parts = append(parts, segment)
		}
		return parts
	}
	if !strings.Contains(v, "=") {
		return nil
	}
	var parts []string
	for _, m := range connectionStringPair.FindAllStringSubmatch(v, -1) {
		if key := strings.ToLower(strings.TrimSpace(m[1])); key == "password" || key == "pwd" {
			continue
		}
		parts = append(parts, m[2])
	}
	return parts
}

// numberLeaves lists the whole numbers held in value, such as a port, however deeply nested.
func numberLeaves(value interface{}) []string {
	var values []string
	switch v := value.(type) {
	case float64:
		if v == float64(int64(v)) {
			values = append(values, strconv.FormatInt(int64(v), 10))
		}
	case int:
		values = append(values, strconv.Itoa(v))
	case map[string]interface{}:
		for _, nested := range v {
			values = append(values, numberLeaves(nested)...)
		}
	case []interface{}:
		for _, nested := range v {
			values = append(values, numberLeaves(nested)...)
		}
	}
	return values
}

// looksLikeHostName reports whether v is a dotted name made only of the characters a host name uses.
func looksLikeHostName(v string) bool {
	if !strings.Contains(v, ".") || strings.HasPrefix(v, ".") || strings.HasSuffix(v, ".") {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if !(c == '.' || c == '-' || ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')) {
			return false
		}
	}
	return true
}

// secretValues lists the values of config the plugin's spec marks sensitive, so the worker can sweep them out of any error it stores.
func secretValues(pluginID string, config map[string]interface{}) []string {
	return plugin.SecretValuesForPlugin(pluginID, config)
}

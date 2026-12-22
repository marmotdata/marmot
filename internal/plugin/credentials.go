package plugin

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// CredentialsForPlugin lists the credentials in config for the plugin with this ID: every field its spec marks sensitive, what is a credential inside a map or list the spec marks sensitive as a whole, and the password in any URL or connection string. A map such as Kafka's consumer_config is sensitive because it may hold a credential, not because all of it is one, so an entry counts only when its key names a credential or its value looks like one. ordinary names the keys of those that do not, with the setting they are in.
//
// It is narrower than SecretValuesForPlugin, which is for text nobody has to read a decision out of.
func CredentialsForPlugin(pluginID string, config map[string]any) (values, ordinary []string) {
	var spec []pluginsdk.ConfigField
	if entry, err := GetRegistry().Get(pluginID); err == nil {
		spec = entry.Meta.ConfigSpec
	}
	return credentials(config, spec)
}

func credentials(config map[string]any, spec []pluginsdk.ConfigField) (values, ordinary []string) {
	sensitive := map[string]bool{}
	for _, path := range extractSensitiveFieldsFromSpec(spec, "") {
		sensitive[path] = true
	}
	add := func(v ...string) {
		for _, s := range v {
			if s != "" && s != SensitiveMask {
				values = append(values, s)
			}
		}
	}
	// entry is something within a setting that is sensitive as a whole. named is whether a key on the way to it names a credential.
	var entry func(v any, path string, named bool)
	entry = func(v any, path string, named bool) {
		switch v := v.(type) {
		case string:
			inside := passwordsWithin(v)
			switch {
			case harmless(v):
				ordinary = append(ordinary, path)
			case len(inside) > 0:
				add(inside...)
			case named || looksLikeCredential(v):
				add(v)
			default:
				ordinary = append(ordinary, path)
			}
		case map[string]any:
			for k, e := range v {
				if namesUserInfo(k) {
					if s, ok := e.(string); ok {
						_, password, _ := strings.Cut(s, ":")
						add(s, password)
						continue
					}
				}
				entry(e, path+"."+k, named || NamesCredential(k))
			}
		case []any:
			for _, e := range v {
				entry(e, path, named)
			}
		}
	}
	var walk func(v any, path string)
	walk = func(v any, path string) {
		s, isText := v.(string)
		if isText {
			add(passwordsWithin(s)...)
		}
		if sensitive[path] {
			if isText {
				add(s)
			} else {
				name := path[strings.LastIndexByte(path, '.')+1:]
				entry(v, path, NamesCredential(name))
			}
			return
		}
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				walk(e, strings.TrimPrefix(path+"."+k, "."))
			}
		case []any:
			for _, e := range v {
				walk(e, path)
			}
		}
	}
	walk(config, "")
	slices.Sort(ordinary)
	return values, slices.Compact(ordinary)
}

// credentialParts are the parts of a setting's name that say it holds a credential.
var credentialParts = []string{"password", "passwords", "passwd", "pwd", "pass", "passphrase", "secret", "secrets", "token", "tokens", "key", "keys", "apikey", "jaas", "credential", "credentials", "authorization", "cookie"}

// describingParts end a name that says something about a credential rather than what it is, such as ssl.key.location or key.deserializer.
var describingParts = []string{"location", "file", "path", "deserializer", "serializer", "algorithm", "type", "timeout", "ttl", "ms", "seconds", "endpoint", "url", "uri", "name", "mechanism", "enabled", "source", "provider"}

// NamesCredential reports whether a setting called name holds a credential, going by the words the name is made of.
func NamesCredential(name string) bool {
	parts := nameParts(name)
	return len(parts) > 0 && !slices.Contains(describingParts, parts[len(parts)-1]) && slices.ContainsFunc(parts, func(p string) bool { return slices.Contains(credentialParts, p) })
}

// namesUserInfo reports whether name holds a user and password joined by a colon, as basic.auth.user.info does.
func namesUserInfo(name string) bool {
	parts := nameParts(name)
	return len(parts) > 1 && parts[len(parts)-1] == "info" && parts[len(parts)-2] == "user" || slices.Contains(parts, "userinfo")
}

// nameParts splits sasl.password, sasl_password and saslPassword alike.
func nameParts(name string) []string {
	var b strings.Builder
	lower := false
	for _, r := range name {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			r = ' '
		case unicode.IsUpper(r) && lower:
			b.WriteByte(' ')
		}
		lower = unicode.IsLower(r)
		b.WriteRune(unicode.ToLower(r))
	}
	return strings.Fields(b.String())
}

// harmless is a value that is no credential whatever its key is called.
func harmless(v string) bool {
	return len(v) < 3 || slices.Contains([]string{"true", "false", "none", "null", "api", "earliest", "latest"}, strings.ToLower(v))
}

var (
	assignedPassword = regexp.MustCompile(`(?i)(?:password|passwd|pwd|passphrase|secret|token|(?:access|account|api|private|shared)[ _.-]?key)\s*=\s*(?:"((?:[^"\\]|\\.)*)"|'([^']*)'|([^\s;&,"']+))`)
	uuidPattern      = regexp.MustCompile(`(?i)^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

// passwordsWithin lists the passwords in a URL, a JAAS line or a connection string, each as it is written there and as it reads.
func passwordsWithin(v string) []string {
	var out []string
	add := func(password string, unescape func(string) (string, error)) {
		if password == "" {
			return
		}
		out = append(out, password)
		if plain, err := unescape(password); err == nil && plain != password {
			out = append(out, plain)
		}
	}
	// It does not use url.Parse, which refuses a password that should have been escaped.
	if _, rest, ok := strings.Cut(v, "://"); ok {
		if at := strings.LastIndexByte(rest, '@'); at >= 0 {
			_, password, _ := strings.Cut(rest[:at], ":")
			add(password, url.PathUnescape)
		}
	}
	for _, m := range assignedPassword.FindAllStringSubmatch(v, -1) {
		if password := m[1] + m[2] + m[3]; !harmless(password) {
			add(password, func(s string) (string, error) { return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(s), nil })
		}
	}
	return out
}

// minRandomLength is how long an unbroken run of letters and digits has to be to look random.
const minRandomLength = 16

// looksLikeCredential reports whether v is a private key, a UUID or holds a long random string. A host name, class name or path is made of shorter words.
func looksLikeCredential(v string) bool {
	if strings.Contains(v, "PRIVATE KEY") || uuidPattern.MatchString(v) {
		return true
	}
	return slices.ContainsFunc(strings.FieldsFunc(v, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), func(run string) bool {
		digits, turns, last := 0, 0, false
		for i, r := range run {
			digit := unicode.IsDigit(r)
			if digit {
				digits++
			}
			if i > 0 && digit != last {
				turns++
			}
			last = digit
		}
		return len(run) >= minRandomLength && digits > 0 && digits < len(run) && turns >= 3
	})
}

// IsOrdinaryWord reports whether v reads as one or two everyday words or a small number, as in payments, dev-team or 2024. As a password it cannot be told from the same word said about something else.
func IsOrdinaryWord(v string) bool {
	runs := strings.FieldsFunc(v, func(r rune) bool { return strings.ContainsRune("-_./: ", r) })
	if len(v) > 24 || len(runs) == 0 || len(runs) > 2 {
		return false
	}
	return !slices.ContainsFunc(runs, func(run string) bool { return !isSmallNumber(run) && !isWord(run) })
}

func isSmallNumber(s string) bool {
	return len(s) <= 4 && strings.Trim(s, "0123456789") == ""
}

// isWord goes by letters alone, in the case a word is written in, with vowels often enough to be said.
func isWord(s string) bool {
	rest := s[1:]
	if len(s) > 14 || strings.ToLower(s) != s && strings.ToUpper(s) != s && strings.ToLower(rest) != rest {
		return false
	}
	consonants := 0
	for _, r := range strings.ToLower(s) {
		switch {
		case r < 'a' || r > 'z':
			return false
		case strings.ContainsRune("aeiouy", r):
			consonants = 0
		default:
			if consonants++; consonants > 4 {
				return false
			}
		}
	}
	return true
}

package openmetadata

import (
	"net/url"
	"regexp"
	"strings"
)

// This file is the same in every plugin that keeps the settings of an address.

var (
	// secretName is what a setting is called when nearly any value of it may let somebody in.
	secretName = regexp.MustCompile(`(?i)token([^s]|$)|secret|passw|passphrase|pwd|signature|credential|jwt|^authorization$|(api|access|private|shared|signing|account|subscription|license)[_.-]?key|(^|[_.-])pass$`)
	// perhapsSecretName is what a setting is called that may as well say which page: a key is one only by its value.
	perhapsSecretName = regexp.MustCompile(`(?i)^(key|code|sid)$|(^|[_.-])(sig|auth)$|auth[_.-]?(code|key)|session_?id`)
	pinName           = regexp.MustCompile(`(?i)(^|[_.-])(otp|pin)$`)

	plainValue  = regexp.MustCompile(`(?i)^(true|false|yes|no|on|off|none|null|bearer|basic|[0-9]{1,3}|)$`)
	pinValue    = regexp.MustCompile(`^[0-9]{4,8}$`)
	valueWord   = regexp.MustCompile(`[A-Za-z0-9]+`)
	countedWord = regexp.MustCompile(`^([A-Za-z]*[0-9]*|[0-9]+[A-Za-z])$`)
)

// withoutSecretSettings drops the settings of an address that are secrets, from its path, its query and what follows its #, and leaves the rest as it is written.
func withoutSecretSettings(raw string) string {
	link, fragment, hasFragment := strings.Cut(raw, "#")
	page, query, hasQuery := strings.Cut(link, "?")
	path := strings.Split(page, ";")
	page = path[0]
	for _, setting := range path[1:] {
		if !hasSecret(setting) {
			page += ";" + setting
		}
	}
	if hasQuery {
		var kept []string
		for setting := range strings.SplitSeq(query, "&") {
			if !hasSecret(setting) {
				kept = append(kept, setting)
			}
		}
		if len(kept) > 0 {
			page += "?" + strings.Join(kept, "&")
		}
	}
	// A page may keep its own settings after the #, with a path before them or not
	if hasFragment && !hasSecret(fragment) {
		page += "#" + fragment
	}
	return page
}

// hasSecret reports whether settings hold one that is a secret by its name and value, also in an address that is itself a value. What can't be decoded as it is written counts as one.
func hasSecret(settings string) bool {
	for round := range 4 {
		for tail := settings; ; {
			var ok bool
			if _, tail, ok = strings.Cut(tail, "://"); !ok {
				break
			}
			if strings.Contains(tail[:cutAt(tail, "/?#&;")], "@") {
				return true
			}
		}
		for _, setting := range strings.FieldsFunc(settings, func(r rune) bool { return strings.ContainsRune("&;?#", r) }) {
			for name, rest, ok := strings.Cut(setting, "="); ok; name, rest, ok = strings.Cut(rest, "=") {
				if isSecret(name, rest) {
					return true
				}
			}
		}
		decoded, err := url.QueryUnescape(settings)
		if err != nil {
			return round == 0
		}
		if decoded == settings {
			return false
		}
		settings = decoded
	}
	return true
}

func isSecret(name, value string) bool {
	if plainValue.MatchString(value) {
		return false
	}
	return secretName.MatchString(name) || pinName.MatchString(name) && (pinValue.MatchString(value) || looksRandom(value)) || perhapsSecretName.MatchString(name) && looksRandom(value)
}

// looksRandom reports whether a value has a word that nobody would choose: digits among its letters, or many letters without a blank. Words such as orders2 or 2024 are names.
func looksRandom(value string) bool {
	if strings.HasSuffix(value, "==") {
		return true
	}
	for _, word := range valueWord.FindAllString(value, -1) {
		if len(word) >= 4 && !countedWord.MatchString(word) || len(word) >= 24 {
			return true
		}
	}
	return false
}

package openmetadata

import (
	"net/url"
	"regexp"
	"strings"
)

// This file is the same in every plugin that stores links to a source's pages.

// secretName is what a setting of a link is called when its value may let somebody in. A key is one only where its name says so, as projectKey says which page.
var secretName = regexp.MustCompile(`(?i)token|secret|passw|passphrase|pwd|signature|credential|jwt|session_?id|(api|access|private|shared|signing|account|subscription|auth|license)[_.-]?key|^(key|sig|code|pass|auth|authorization|sid|otp|pin)$|(^|[_.-])(sig|pass|auth|otp)$|auth[_.-]?code`)

// webLink is the address of a page for people to open. It keeps its query, which often says which page, but nothing in it that is named like a secret. An address with a user, or one that can't be read, is cleaned like any other.
func webLink(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return cleanAddress(raw, true)
	}
	link, fragment, hasFragment := strings.Cut(raw, "#")
	page, query, hasQuery := strings.Cut(link, "?")
	if hasQuery {
		if query = withoutSecrets(query); query != "" {
			page += "?" + query
		}
	}
	// A page may keep its own settings after the #, with a path before them or not
	if hasFragment && !hasSecret(fragment) {
		page += "#" + fragment
	}
	return page
}

func withoutSecrets(query string) string {
	var kept []string
	for _, setting := range strings.Split(query, "&") {
		if !hasSecret(setting) {
			kept = append(kept, setting)
		}
	}
	return strings.Join(kept, "&")
}

// hasSecret reports whether settings hold one that is named like a secret, also in an address that is itself a value. What can't be decoded counts as one.
func hasSecret(settings string) bool {
	for range 3 {
		if strings.Contains(settings, "://") && strings.Contains(settings, "@") {
			return true
		}
		for _, setting := range strings.FieldsFunc(settings, func(r rune) bool { return strings.ContainsRune("&;?#", r) }) {
			for name, rest, ok := strings.Cut(setting, "="); ok; name, rest, ok = strings.Cut(rest, "=") {
				if secretName.MatchString(name) {
					return true
				}
			}
		}
		decoded, err := url.QueryUnescape(settings)
		if err != nil {
			return true
		}
		if decoded == settings {
			return false
		}
		settings = decoded
	}
	return true
}

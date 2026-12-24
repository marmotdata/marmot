package assistant

import (
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/plugin/install"
)

const (
	encryptionOn     = 2 // the connection is encrypted
	encryptionProven = 4 // and the server proves who it is
)

// strengths are how much each value of a setting for encryption, or of an address that asks for it, protects a connection. The page for a new pipeline has the same list, as it takes nothing weaker than it opens with either.
var strengths = map[string]int{
	"disable": 0, "false": 0,
	"preferred": 1, "prefer": 1,
	"require": encryptionOn, "required": encryptionOn, "skip-verify": encryptionOn, "on": encryptionOn, "yes": encryptionOn, "1": encryptionOn, "enabled": encryptionOn, "mandatory": encryptionOn,
	"verify-ca":   3,
	"verify-full": encryptionProven, "verify-identity": encryptionProven, "strict": encryptionProven, "true": encryptionProven,
}

var (
	anyAddress = regexp.MustCompile(`\S+://\S+`)
	// asksByName is a setting for encryption with its value, as in ?sslmode=require, ;encrypt=true or --ssl-mode=REQUIRED
	asksByName = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:ssl[_-]?mode|sslaccept|tls|ssl|use[_-]?(?:ssl|tls)|encrypt(?:ed|ion)?|secure)["']?\s*[=:]\s*["']?([\w-]+)`)
	// asksInWords is a flag or a few words for it
	asksInWords = regexp.MustCompile(`(?i)(?:\s--(?:tls|ssl)(?:\s|$)|\b(?:with|over|via|using|use|requires?|needs?|mit|über)\s+(?:an?\s+)?(?:tls|ssl|encryption|encrypted)\b)`)
	// saysHTTPS is the word by itself, not the start of an address
	saysHTTPS = regexp.MustCompile(`(?i)(?:\b(no|not|without|ohne|kein)\s+)?\bhttps(?:$|[^:\w])`)
)

// encryptionAsked is how strongly a person asked for an encrypted connection to a source, and the value they gave. An address on its host speaks for itself, and otherwise all that is not another address counts: asking for too much fails a test, and asking for too little sends a password readable.
func encryptionAsked(words string, at place) (level int, value string) {
	rest := anyAddress.ReplaceAllStringFunc(words, func(address string) string {
		if at.host == "" || !wrote(address, at.host) {
			return " "
		}
		if l, v := asksIn(address); l > level {
			level, value = l, v
		}
		return " "
	})
	if level == 0 {
		level, value = asksIn(rest)
	}
	if at.scheme == "https" {
		level = max(level, encryptionOn)
	}
	return level, value
}

func asksIn(text string) (level int, value string) {
	if asksInWords.MatchString(text) {
		level = encryptionOn
	}
	for _, m := range asksByName.FindAllStringSubmatch(text, -1) {
		v := strings.ReplaceAll(strings.ToLower(m[1]), "_", "-")
		strength := strengths[v]
		if v == "true" {
			strength = encryptionOn // most programs mean no more by it, and a plugin that does has the very word
		}
		if strength > level || strength == level && value == "" && strength > 0 {
			level, value = strength, v
		}
	}
	return level, value
}

// webEncrypted reports whether a web address nobody gave a scheme is an https one, by its port or the person's words.
func webEncrypted(words string, port int) bool {
	return port == 443 || port == 8443 || slices.ContainsFunc(saysHTTPS.FindAllStringSubmatch(words, -1), func(m []string) bool { return m[1] == "" })
}

// stricterFor is the value that gives a plugin's connection the encryption asked for, empty when its page opens with as much, and what the model hears when the page cannot give it.
func stricterFor(e *install.Encryption, level int, value string) (stricter, note string) {
	const tell = "The person asked for an encrypted connection, and "
	if e == nil {
		if level < encryptionOn {
			return "", ""
		}
		return "", tell + "the page has no setting for that filled in: tell them to look for it there."
	}
	if len(e.Values) == 0 {
		if level < encryptionOn || strengths[e.Opens] > 0 {
			return "", ""
		}
		return "true", ""
	}
	offered := slices.Clone(e.Values)
	slices.SortStableFunc(offered, func(a, b string) int { return strengths[a] - strengths[b] })
	if !slices.Contains(offered, value) {
		value = offered[len(offered)-1]
		if at := slices.IndexFunc(offered, func(v string) bool { return strengths[v] >= level }); at >= 0 {
			value = offered[at]
		} else {
			note = tell + "this plugin cannot check the server's certificate as they asked: tell them."
		}
		if level < encryptionOn && strengths[value] > level {
			return "", "" // encrypted only if the server can is no reason to insist
		}
	}
	if strengths[value] <= strengths[e.Opens] {
		return "", note
	}
	return value, note
}

package databricks

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// This file is the same in every plugin that sends the words of a failed run's error.

const (
	// maxRunError is how many characters of an error are kept.
	maxRunError = 500
	// maxErrorRead is how much of an error is looked at.
	maxErrorRead = 16 << 10
)

var (
	terminalCode = regexp.MustCompile("\x1b\\[[0-9;?]*[A-Za-z]")
	// secretSetting is a setting whose value lets somebody in: password=x, "secret": "x" or --password x. The value is a text in quotes or a word.
	secretSetting = regexp.MustCompile(`(?i)([\w.-]*(?:passw(?:or)?d|passphrase|pwd|secret|credential)s?[\w.-]*["']?\s?[=:]\s*|--?[\w-]*(?:password|passwd|passphrase|secret|token|api-?key)["']?[\s,]+)("[^"]*"?|'[^']*'?|[^\s,;&"')\]}]+)`)
	// keySetting is a setting that is a secret after a =, and after a : only when its value has a digit, as in "Invalid token: unexpected end".
	keySetting = regexp.MustCompile(`(?i)([\w.-]*(?:token|signature|jwt|(?:api|access|private|shared|signing|account|storage)[_.-]?key(?:[_.-]?id)?)["']?\s?)([=:]\s*)("[^"]*"?|'[^']*'?|[^\s,;&"')\]}]+)`)
	// signIn is what a request signs in with.
	signIn = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9+/._~=-]{8,}`)
	// knownToken is a token that shows what it is by how it begins.
	knownToken = regexp.MustCompile(`\b(?:gh[opsur]_|github_pat_|glpat-|xox[a-z]-|xapp-|sk-|sk_live_|rk_live_|dapi|dop_v1_|pnu_|pnb_|hvs\.|AKIA|ASIA|AIza|eyJ)[A-Za-z0-9_.-]{12,}`)
	// userAndPassword is what stands before the host in user:password@host without a scheme.
	userAndPassword = regexp.MustCompile(`[^\s:/@"'(]+:[^\s@"']+@([A-Za-z0-9\[])`)
	hasDigit        = regexp.MustCompile(`[0-9]`)
)

// withRunError adds what an error says to a failed run's facets, as OpenLineage writes it.
func withRunError(facets map[string]any, text string) {
	if message := runError(text); message != "" {
		facets["errorMessage"] = map[string]any{"message": message}
	}
}

// runError is the first line of an error without the secrets it may hold, cut to maxRunError. A line that ends in a colon only announces the next one, so both are kept.
func runError(text string) string {
	if len(text) > maxErrorRead {
		text = strings.ToValidUTF8(text[:maxErrorRead], "")
	}
	text = terminalCode.ReplaceAllString(text, "")
	line := ""
	for next := range strings.FieldsFuncSeq(text, func(r rune) bool { return r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029' }) {
		next = strings.Join(strings.FieldsFunc(next, unicode.IsSpace), " ")
		next = strings.Map(func(r rune) rune {
			if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) {
				return -1
			}
			return r
		}, next)
		if next == "" {
			continue
		}
		line = strings.TrimSpace(line + " " + next)
		if !strings.HasSuffix(line, ":") {
			break
		}
	}
	line = withoutSecrets(line)
	if utf8.RuneCountInString(line) > maxRunError {
		line = strings.TrimSpace(string([]rune(line)[:maxRunError])) + "…"
	}
	return line
}

// withoutSecrets cleans the addresses of a line and takes out the values that let somebody in.
func withoutSecrets(line string) string {
	line = cleanAddressesIn(line)
	line = signIn.ReplaceAllString(line, "$1 ***")
	line = secretSetting.ReplaceAllString(line, "$1***")
	line = keySetting.ReplaceAllStringFunc(line, func(setting string) string {
		part := keySetting.FindStringSubmatch(setting)
		if strings.HasPrefix(part[2], ":") && !hasDigit.MatchString(part[3]) {
			return setting
		}
		return part[1] + part[2] + "***"
	})
	line = knownToken.ReplaceAllString(line, "***")
	return userAndPassword.ReplaceAllString(line, "***@$1")
}

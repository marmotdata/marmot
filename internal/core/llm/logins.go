package llm

import "regexp"

// A person who pastes a connection into a chat pastes its password. The model never needs it, so it is taken out before anything is stored or sent, by where it stands and whatever word it is. The web app does the same before a message leaves the browser, by the same rules: web/marmot/src/lib/connect/logins.ts. testdata/pasted_logins.json holds what both must do.

// loginPatterns find the password of a connection, as what stands before it, itself and what follows.
var loginPatterns = []*regexp.Regexp{
	// scheme://user:password@host
	regexp.MustCompile(`(\b[a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@"]*:)([^/\s@]+(?:@[^/\s@?]+)*)(@)`),
	// Among the settings of an address
	regexp.MustCompile(`(?i)(://[^\s"'<>]*?[?&;](?:password|pwd)=)([^\s&;"']+)()`),
	// Go's MySQL driver
	regexp.MustCompile(`([^\s:@/"']+:)([^\s@/]+)(@(?:tcp|unix)\()`),
	// The clients that take it behind a flag
	regexp.MustCompile(`(\b(?:redis-cli\b[^\n]*?\s(?:-a|--pass)|clickhouse[- ]client\b[^\n]*?\s--password|sqlcmd\b[^\n]*?\s-P|mongosh\b[^\n]*?\s(?:-p|--password))[ =]["']?)([^\s"']+)()`),
	regexp.MustCompile(`(\b(?:mysql|mysqldump|mariadb)\b[^\n]*?\s(?:--password=["']?|-p["']?))([a-z]*[^a-z\s"'=][^\s"']*)()`),
}

// loginSetting is a password among settings written as name=value, which are a connection's when connectionSetting is there too.
var (
	loginSetting      = regexp.MustCompile(`(?i)((?:^|[\s;,"'])(?:(?:[a-z]+_)*(?:PG)?(?:password|passwd|pwd)|REDISCLI_AUTH)=["']?)([^\s;,"'&]+)()`)
	connectionSetting = regexp.MustCompile(`(?i)(?:^|[\s;,"'(])(?:(?:[a-z]+_)*|PG)(?:host|hostaddr|server|data source|dbname|database|user id|uid|ssl)=|\b(?:psql|mysql|mariadb|redis-cli)\s+-`)
)

// WithoutPasswords is a message without the passwords of the connections pasted into it. It goes by the forms people paste and does not find every password.
func WithoutPasswords(text string) string {
	for _, p := range loginPatterns {
		text = withoutPassword(p, text)
	}
	if connectionSetting.MatchString(text) {
		text = withoutPassword(loginSetting, text)
	}
	return text
}

func withoutPassword(p *regexp.Regexp, text string) string {
	return p.ReplaceAllStringFunc(text, func(s string) string {
		m := p.FindStringSubmatch(s)
		if m == nil || addressMark.MatchString(m[2]) {
			return s
		}
		return m[1] + "…" + m[3]
	})
}

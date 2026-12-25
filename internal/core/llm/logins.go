package llm

import (
	"regexp"
	"strings"
)

// A person who pastes a connection into a chat pastes its password. The model never needs it, so it is taken out before anything is stored or sent, by where it stands and whatever word it is. The web app does the same before a message leaves the browser, by the same rules: web/marmot/src/lib/connect/logins.ts. testdata/pasted_logins.json holds what both must do.

// pasted is a pattern in which a blank is any that JavaScript takes for one too, as text copied from a page has others than ASCII's.
func pasted(pattern string) *regexp.Regexp {
	return regexp.MustCompile(strings.ReplaceAll(pattern, `\s`, `\s\v\p{Z}\x{FEFF}`))
}

// loginAddresses find the password of an address, as what stands before it, itself and what follows. So do the patterns below, by other ways to write a connection.
var loginAddresses = []*regexp.Regexp{
	// scheme://user:password@host
	pasted(`(\b[a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@"]*:)([^/\s@]+(?:@[^/\s@?]+)*)(@)`),
	// Among the settings of an address
	pasted(`(?i)(://[^\s"'<>]*?[?&;](?:password|pwd)=)([^\s&;"']+)()`),
	// Go's MySQL driver
	pasted(`([^\s:@/"']+:)([^\s@/]+)(@(?:tcp|unix)\()`),
}

// loginFlags are the clients that take it behind a flag.
var loginFlags = []*regexp.Regexp{
	pasted(`(\b(?:redis-cli(?:\.exe)?["']?:?[\s]+(?:[^\s-][^\s]*[\s]+)?(?:-[^\n|;&]*?[\s])??(?:-a|--pass)|clickhouse[- ]client[\s]+(?:[^\s-][^\s]*[\s]+)?(?:-[^\n|;&]*?[\s])??--password|sqlcmd(?:\.exe)?["']?:?[\s]+(?:-[^\n|;&]*?[\s])??-P|mongosh(?:\.exe)?["']?:?[\s]+(?:[^\s-][^\s]*[\s]+)?(?:-[^\n|;&]*?[\s])??(?:-p|--password))[ =])("[^"\n]+"|'[^'\n]+'|["']?[^\s"']+)()`),
	pasted(`(\b(?:(?:mysql|mariadb)(?:\.exe)?["']?:?[\s]+(?:[^\s-][^\s]*[\s]+)?|(?:mysqldump|mariadb-dump)(?:\.exe)?["']?:?[\s]+(?:[^\s-][^\s]*[\s]+){0,4})(?:-[^\n|;&]*?[\s])??(?:--password=|-p))("[^"\n]+"|'[^'\n]+'|["']?[^\s"'=][^\s"']*)()`),
}

// loginNames are the names that only a connection's password has.
var loginNames = pasted(`(?i)((?:^|[\s;,"'])(?:PGPASSWORD|MYSQL_PWD|REDISCLI_AUTH|(?:POSTGRES|MYSQL|MYSQL_ROOT|MARIADB|MARIADB_ROOT)_PASSWORD)=)("[^"\n]+"|'[^'\n]+'|["']?[^\s;,"'&]+)()`)

// loginSetting is a password among settings written as name=value, which are a connection's when connectionSetting is there too. The same goes for loginVariable and connectionVariable, written as NAME: value.
var (
	loginSetting       = pasted(`(?i)((?:^|[\s;,"'])(?:(?:[a-z0-9]+[_.])*(?:password|passwd|pwd)|(?:[a-z0-9]+_)+pass)=)("[^"\n]+"|'[^'\n]+'|["']?[^\s;,"'&]+)()`)
	connectionSetting  = pasted(`(?i)(?:^|[\s;,"'(])(?:(?:[a-z0-9]+[_.])*|PG)(?:host|hostaddr|server|data source|dbname|database|db|user id|uid|ssl|url)=|\b(?:psql|mysql|mariadb|redis-cli)[\s]+-`)
	loginVariable      = pasted(`((?:^|[\s])(?:[A-Z0-9]+_)+(?:PASSWORD|PASS|PWD): +)("[^"\n]+"|'[^'\n]+'|["']?[^\s;,"'&]+)()`)
	connectionVariable = pasted(`(?:^|[\s])(?:[A-Z0-9]+_)+HOST: `)
)

// loginCode is a value among settings that program text or SQL works out, and no password: a call, a variable or another column. A digit in it speaks for a password.
var loginCode = regexp.MustCompile(`(?i)^(?:[a-z_][a-z_.]*(?:[(\[]|\(\)[):]*)|n?(?:var)?char\w*\(\w*\)|[a-z_][a-z_.]*\.[a-z_]*(?:password|passwd|pwd|pass|pw|secret)\)*:?|[a-z_]*(?:password|passwd|pwd|pass|pw)\)+:?|none\)+:?|\$\(.*|\x60.*|\$?\{\{)$`)

// loginFlag is what stands behind a flag for a password and is none: what a shell works out, the ports of another command, -password and -port.
var loginFlag = regexp.MustCompile(`(?i)^(?:\$\(.*|\x60.*|\$?\{\{|\d+:\d+|assword|ort)$`)

// WithoutPasswords is a message without the passwords of the connections pasted into it. It goes by the forms people paste and does not find every password.
func WithoutPasswords(text string) string {
	for _, p := range loginAddresses {
		text = withoutPassword(p, text, nil)
	}
	for _, p := range loginFlags {
		text = withoutPassword(p, text, loginFlag)
	}
	text = withoutPassword(loginNames, text, loginCode)
	if connectionSetting.MatchString(text) {
		text = withoutPassword(loginSetting, text, loginCode)
	}
	if connectionVariable.MatchString(text) {
		text = withoutPassword(loginVariable, text, loginCode)
	}
	return text
}

// withoutPassword takes out what p finds, unless it is a mark for a password or matches none.
func withoutPassword(p *regexp.Regexp, text string, none *regexp.Regexp) string {
	return p.ReplaceAllStringFunc(text, func(s string) string {
		m := p.FindStringSubmatch(s)
		if m == nil {
			return s
		}
		// In an address, where something follows, a quote is the password's own
		before, password, after := m[1], m[2], m[3]
		if quote := password[:1]; after == "" && (quote == `"` || quote == "'") {
			before, password = before+quote, password[1:]
			if left, ok := strings.CutSuffix(password, quote); ok {
				password, after = left, quote
			}
		}
		if addressMark.MatchString(password) || none != nil && none.MatchString(password) {
			return s
		}
		return before + "…" + after
	})
}

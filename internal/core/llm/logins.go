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

// loginPatterns find the password of a connection, as what stands before it, itself and what follows.
var loginPatterns = []*regexp.Regexp{
	// scheme://user:password@host
	pasted(`(\b[a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@"]*:)([^/\s@]+(?:@[^/\s@?]+)*)(@)`),
	// Among the settings of an address
	pasted(`(?i)(://[^\s"'<>]*?[?&;](?:password|pwd)=)([^\s&;"']+)()`),
	// Go's MySQL driver
	pasted(`([^\s:@/"']+:)([^\s@/]+)(@(?:tcp|unix)\()`),
	// The clients that take it behind a flag
	pasted(`(\b(?:redis-cli[\s]+(?:[^\s-][^\s]*[\s]+)?(?:-[^\n|;&]*?[\s])??(?:-a|--pass)|clickhouse[- ]client[\s]+(?:-[^\n|;&]*?[\s])??--password|sqlcmd[\s]+(?:-[^\n|;&]*?[\s])??-P|mongosh[\s]+(?:[^\s-][^\s]*[\s]+)?(?:-[^\n|;&]*?[\s])??(?:-p|--password))[ =])("[^"\n]+"|'[^'\n]+'|["']?[^\s"']+)()`),
	pasted(`(\b(?:mysql|mysqldump|mariadb)[\s]+(?:[^\s-][^\s]*[\s]+)?(?:-[^\n|;&]*?[\s])??(?:--password=|-p))("[^"\n]+"|'[^'\n]+'|["']?[^\s"'=][^\s"']*)()`),
	// The names that only a connection's password has
	pasted(`((?:^|[\s;,"'])(?:PGPASSWORD|MYSQL_PWD|REDISCLI_AUTH|(?:POSTGRES|MYSQL|MYSQL_ROOT|MARIADB|MARIADB_ROOT)_PASSWORD)=)("[^"\n]+"|'[^'\n]+'|["']?[^\s;,"'&]+)()`),
}

// loginSetting is a password among settings written as name=value, which are a connection's when connectionSetting is there too. The same goes for loginVariable and connectionVariable, written as NAME: value.
var (
	loginSetting       = pasted(`(?i)((?:^|[\s;,"'])(?:(?:[a-z0-9]+[_.])*(?:password|passwd|pwd)|(?:[a-z0-9]+_)+pass)=)("[^"\n]+"|'[^'\n]+'|["']?[^\s;,"'&]+)()`)
	connectionSetting  = pasted(`(?i)(?:^|[\s;,"'(])(?:(?:[a-z0-9]+[_.])*|PG)(?:host|hostaddr|server|data source|dbname|database|db|user id|uid|ssl|url)=|\b(?:psql|mysql|mariadb|redis-cli)[\s]+-`)
	loginVariable      = pasted(`((?:^|[\s])(?:[A-Z0-9]+_)+(?:PASSWORD|PASS|PWD): +)("[^"\n]+"|'[^'\n]+'|["']?[^\s;,"'&]+)()`)
	connectionVariable = pasted(`(?:^|[\s])(?:[A-Z0-9]+_)+HOST: `)
)

// loginCode is a value that program text or SQL works out, and no password: a call, a variable, another column. The last three follow a -p that is none: ports, -password and -port.
var loginCode = regexp.MustCompile(`(?i)^(?:[a-z_][\w.]*(?:[(\[]|\(\)[):]*)|n?(?:var)?char\w*\(\w*\)|[a-z_][\w.]*\.\w*(?:pass|pwd|pw|secret)\w*[):]*|\w*(?:pass|pwd|pw)\w*\)+:?|none\)+:?|\$\(.*|\x60.*|\$?\{\{.*|\d+:\d+|assword|ort)$`)

// WithoutPasswords is a message without the passwords of the connections pasted into it. It goes by the forms people paste and does not find every password.
func WithoutPasswords(text string) string {
	for _, p := range loginPatterns {
		text = withoutPassword(p, text)
	}
	if connectionSetting.MatchString(text) {
		text = withoutPassword(loginSetting, text)
	}
	if connectionVariable.MatchString(text) {
		text = withoutPassword(loginVariable, text)
	}
	return text
}

func withoutPassword(p *regexp.Regexp, text string) string {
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
		if addressMark.MatchString(password) || m[3] == "" && loginCode.MatchString(password) {
			return s
		}
		return before + "…" + after
	})
}

package assistant

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/llm"
)

var (
	writtenSite = regexp.MustCompile("(?i)https?://[^\\s\"'<>()|,`]+")
	// webLogin is a web address with an @ in it, which is behind a login or in the path or the query
	webLogin = regexp.MustCompile(`(?i)\b(https?://)([^\s/?#]*)(\S*@)?\S*`)
	aHost    = regexp.MustCompile(`(?i)^(?:localhost|[^:]*\.[^:]*)(?::\d{1,5})?$`)
	// brokenLogin is a login whose password holds a sign that ends one, up to the last @ of the address, and plainLogin is any other
	brokenLogin = regexp.MustCompile(`://\S*[/?#]\S*@`)
	plainLogin  = regexp.MustCompile(`(://[^\s:@/]*):[^\s/]*@`)
	// bareLogin is a login without a scheme before it, as in user:password@host and Oracle's user/password@host
	bareLogin = regexp.MustCompile(`([\w.%+-]+)[:/]\S*@`)
	// tokenLogin is a login without a password at a service that takes a token there
	tokenLogin = regexp.MustCompile(`(?i)\b(https?|rediss?|nats)://[^\s/]+@`)
	// colonLogin is a line of PostgreSQL's file of passwords, host:port:database:user:password
	colonLogin = regexp.MustCompile(`([^\s:"'` + "`" + `]+:(?:\d+|\*):[^\s:]+:[^\s:]+:)\S+`)
	onlyHex    = regexp.MustCompile(`(?i)^[0-9a-f:.\[\]]+$`)
	// flagLogin is a password given to a client by a letter. Only these mean one by it, as -p is a port elsewhere
	flagLogin = regexp.MustCompile(`(?i)(\b(?:(?:mysql|mariadb)\w*\b` + goesOn + `\s(?-i:-p)|redis-cli\b` + goesOn + `\s-a\s*|mongo\w*\b` + goesOn + `\s(?-i:-p)\s*|sqlcmd\b` + goesOn + `\s(?-i:-P)\s*|sshpass\s+-p\s*|curl\b` + goesOn + `\s(?:-[a-z]*u|--(?:proxy-)?user)[\s=]*[^\s:]+:|https?\b` + goesOn + `\s(?:-a|--auth)[\s=]*[^\s:]+:))` + oneValue)
	// longFlag is one given by a name, whichever the client
	longFlag = regexp.MustCompile(`(?i)(\s--[\w-]*` + secretEnd + `(?:\s+|=))` + oneValue)
	// headerLogin is one in a header of a request
	headerLogin = regexp.MustCompile(`(?i)(\b(?:authorization["']?\s*[:=]\s*["']?(?:\w+\s+)?|bearer\s+))[^\s"']+`)
	// slashLogin is a login with its password behind a slash
	slashLogin = regexp.MustCompile(`(?i)(\b(?:user|username|login|credentials?|creds)\W+[\w@.-]+)\s*/\s*\S+`)
	// saidLogin is a login in a few words, "log in as marmot with ..."
	saidLogin = regexp.MustCompile(`(?i)(\b(?:log ?in|login|sign ?in|connect)\s+(?:as|with)\s+(?:user\s+)?\S+\s+(?:with|and|using|/)\s+)\S+`)
	// beforePassword is one named after it, "... is the password"
	beforePassword = regexp.MustCompile(`(?i)\S+(\s+(?:is|ist|es|est)\s+(?:the|my|our|its|das|la|le)\s+` + secretWord + `)`)
	// assigned is a value given to a name that ends in a word for a secret, such as DB_PASSWORD, also on the next line as in YAML
	assigned = regexp.MustCompile(`(?i)([\w-]*` + secretEnd + `["']?(?:\s*=\s*|[ \t]*:[ \t]*(?:[>|][+-]?[ \t]*\n[ \t]*)?|["']?[ \t]*\n[ \t]*-?[ \t]*["']?value["']?[ \t]*[:=][ \t]*))` + oneValue)
	// inQuery is one among the parameters of an address, which go on to the next blank as a password may have their signs in it
	inQuery = regexp.MustCompile(`(?i)([?&;][\w-]*` + secretEnd + `=)\S+`)
	// inElement is one between the tags of XML
	inElement = regexp.MustCompile(`(?i)(<[\w:.-]*` + secretEnd + `(?:\s[^<>]*)?>\s*)\S+`)
	// besidePassword is a word for a secret, not the start of a longer name, and what stands right behind it
	besidePassword = regexp.MustCompile(`(?i)(^|[^\w.-])` + secretWord + `((?:[ \t]+(?:for|of|für)[ \t]+\S+)?)(?:[ \t]*(?:\b(?:is|ist|es|est)\b|:|=|->)+[ \t]*|[ \t]+)\S+`)
)

const (
	secretWord = `(?:pass(?:word|wort|phrase|wd|code)?|pwd|pw|secret|token|kennwort|contraseña|mot de passe|key)\b["'` + "`" + `*]*`
	// secretEnd is how the name of a setting for a secret ends
	secretEnd = `(?:password|passwd|pass|pwd|pw|secret|token|key)`
	oneValue  = `(?:"[^"\n]*"|'[^'\n]*'|\S+)`
	// goesOn is the rest of a command, which a backslash carries on to the next line
	goesOn = `(?:\\\n|[^\n])*?`
)

// withoutPasswords is what a person wrote without what looks like a password in it, so that a model which takes one for a name or a host fills in nothing.
func withoutPasswords(words string) string {
	words = inQuery.ReplaceAllString(withoutPasswordColumn(words), "$1 … ")
	for _, login := range []*regexp.Regexp{flagLogin, longFlag, headerLogin, inElement} {
		words = login.ReplaceAllString(words, "$1 … ")
	}
	words = webLogin.ReplaceAllStringFunc(words, withoutWebLogin)
	words = plainLogin.ReplaceAllString(brokenLogin.ReplaceAllString(words, "://"), "$1@")
	words = tokenLogin.ReplaceAllString(words, "$1://")
	words = colonLogin.ReplaceAllStringFunc(words, func(line string) string {
		if onlyHex.MatchString(line) {
			return line // an IPv6 address
		}
		return colonLogin.ReplaceAllString(line, "$1 … ")
	})
	words = bareLogin.ReplaceAllStringFunc(words, func(login string) string {
		if strings.Contains(login, "://") {
			return login // seen to above
		}
		return bareLogin.ReplaceAllString(login, "$1@")
	})
	words = assigned.ReplaceAllString(llm.RedactMessage(words), "$1 … ")
	words = besidePassword.ReplaceAllString(words, "$1$2 … ")
	words = beforePassword.ReplaceAllString(words, " … $1")
	return saidLogin.ReplaceAllString(slashLogin.ReplaceAllString(words, "$1 … "), "$1 … ")
}

var aSecretColumn = regexp.MustCompile(`(?i)^[\s*]*(?:` + secretWord + `|[\w-]*` + secretEnd + `)[\s*]*$`)

// withoutPasswordColumn empties the columns of a table whose heading is a word for a secret.
func withoutPasswordColumn(words string) string {
	if !strings.Contains(words, "|") {
		return words
	}
	lines := strings.Split(words, "\n")
	var secret []int
	for i, line := range lines {
		cells := strings.Split(line, "|")
		if len(cells) < 3 {
			secret = nil
			continue
		}
		if len(secret) == 0 {
			for at, cell := range cells {
				if aSecretColumn.MatchString(cell) {
					secret = append(secret, at)
				}
			}
			continue
		}
		// A password may hold the very sign between the columns, so nothing from the first of them on stays
		lines[i] = strings.Join(cells[:min(secret[0], len(cells))], "|")
	}
	return strings.Join(lines, "\n")
}

// withoutWebLogin is a web address up to an @ behind its host, which is no login when a host or a host and a port stand before it. Anything else there may be a password cut in two, and then nothing of the address stays.
func withoutWebLogin(address string) string {
	m := webLogin.FindStringSubmatch(address)
	scheme, host, behind := m[1], m[2], m[3]
	if behind == "" {
		return address
	}
	if !aHost.MatchString(host) {
		return " "
	}
	path, _, _ := strings.Cut(behind, "@")
	if end := strings.IndexAny(path, "?#"); end >= 0 {
		return scheme + host + path[:end]
	}
	return scheme + host + path[:strings.LastIndex(path, "/")+1]
}

// accountSite is the web address of a service with accounts, which says whose account it is and not where a source is.
var accountSite = regexp.MustCompile(`(?i)^(?:(?:www\.)?(?:github|gitlab)\.com|.+\.snowflakecomputing\.com)$`)

// isAccountSite reports whether what a model gives as a host is such an address, or that of something in it.
func isAccountSite(s string) bool {
	s = strings.TrimSpace(s)
	if _, rest, ok := strings.Cut(s, "://"); ok {
		s = rest
	}
	site, _, _ := strings.Cut(s, "/")
	return accountSite.MatchString(site)
}

// accountIn is the account in what a model gives as one, which may be its web address or that of something in it, such as https://github.com/acme/warehouse.
func accountIn(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if _, rest, ok := strings.Cut(s, "://"); ok {
		s = rest
	}
	site, rest, _ := strings.Cut(strings.Trim(s, "/"), "/")
	if account, ok := strings.CutSuffix(site, ".snowflakecomputing.com"); ok {
		return account
	}
	if accountSite.MatchString(site) {
		site, _, _ = strings.Cut(rest, "/")
	}
	return site
}

// place is where a source is, as a model gave it.
type place struct {
	host, scheme string
	port         int
	// site is the web address it was given as, if any
	site string
}

// splitAddress takes the host and port out of what a model gives as a host, which may be a whole address. A login in it is left behind. False when it is no address.
func splitAddress(given string, givenPort any) (at place, ok bool) {
	given = strings.TrimPrefix(strings.TrimSpace(given), "jdbc:")
	port, beside := "", given
	if strings.Contains(given, "://") {
		u, err := url.Parse(given)
		if err != nil {
			return place{}, false
		}
		beside = u.Path + u.RawQuery + u.Fragment
		at.scheme, _, _ = strings.Cut(strings.ToLower(u.Scheme), "+")
		at.host, port = u.Hostname(), u.Port()
		if at.scheme == "http" || at.scheme == "https" {
			at.site = siteOf(u)
		}
	} else if h, p, err := net.SplitHostPort(given); err == nil {
		at.host, port = h, p
	} else {
		at.host = strings.Trim(given, "[]")
	}
	// An @ besides the one of a login means that a password was cut in two, and its parts stand where the host and the port do
	if strings.Contains(beside, "@") || given != "" && !hostName.MatchString(at.host) {
		return place{}, false
	}
	if port == "" {
		port = strings.TrimSuffix(fmt.Sprint(givenPort), ".0")
	}
	if n, err := strconv.ParseUint(port, 10, 16); err == nil {
		at.port = int(n)
	}
	if u, err := url.Parse(at.site); err == nil && at.site != "" && u.Port() == "" && at.port != 0 && at.port != 80 && at.port != 443 {
		u.Host += ":" + port
		at.site = u.String()
	}
	return at, true
}

// mention is how a person wrote where a host is: the web address in full, without a login, a query or a fragment, and the port behind the host.
type mention struct {
	site string
	port int
}

func siteOf(u *url.URL) string {
	return (&url.URL{Scheme: strings.ToLower(u.Scheme), Host: strings.ToLower(u.Host), Path: strings.TrimRight(u.Path, "/")}).String()
}

// writtenAddress finds how the person wrote the address a model means. Not ok when they wrote several on that host and the model's says not which.
func (s *Sources) writtenAddress(words, plugin string, at place) (mention, bool) {
	// A web address is where another product is, unless this one is reached by such an address or the model gave it as one
	web, d := at.site != "" || s.connects(plugin).URL != "", s.Declarations[plugin]
	var all []mention
	add := func(m mention) {
		if !slices.Contains(all, m) {
			all = append(all, m)
		}
	}
	rest := writtenSite.ReplaceAllStringFunc(words, func(raw string) string {
		scheme, rest, _ := strings.Cut(strings.TrimRight(raw, ".!?;:*_"), "://")
		// A login goes before what is parsed, as one cut short is no address any more
		authority, _, _ := strings.Cut(rest, "/")
		if at := strings.LastIndex(authority, "@"); at >= 0 {
			rest = rest[at+1:]
		}
		u, err := url.Parse(strings.ToLower(scheme) + "://" + rest)
		if web && err == nil && strings.EqualFold(u.Hostname(), at.host) {
			port, _ := strconv.ParseUint(u.Port(), 10, 16) //nolint:errcheck // no number is no port
			add(mention{siteOf(u), int(port)})
		}
		return " "
	})
	name := regexp.QuoteMeta(at.host)
	if strings.Contains(at.host, ":") {
		name = `\[` + name + `\]`
	}
	for _, m := range regexp.MustCompile(`(?i)(?:^|[^\w.-])`+name+`:(\d{1,5})\b`).FindAllStringSubmatch(rest, -1) {
		if n, err := strconv.ParseUint(m[1], 10, 16); err == nil && n > 0 {
			add(mention{port: int(n)})
		}
	}
	if i := slices.IndexFunc(all, func(m mention) bool { return at.site != "" && m.site == at.site }); i >= 0 {
		return all[i], true
	}
	// A port may stand by itself, "db.internal, port 5439", or as Docker and psql write it
	portWritten := at.port != 0 && (slices.ContainsFunc(all, func(m mention) bool { return m.port == at.port }) ||
		regexp.MustCompile(`(?i)(?:^|[^:\w.-]|\bport:|\b0\.0\.0\.0:|\s-p)`+strconv.Itoa(at.port)+`(?:$|->|:\d|[^\w.:-]|[.:](?:\s|$))`).MatchString(rest))
	var sites []mention
	secure := false
	for _, m := range all {
		if m.site != "" {
			sites = append(sites, m)
			secure = secure || strings.HasPrefix(m.site, "https:")
		}
	}
	if at.scheme == "http" && !slices.ContainsFunc(sites, func(m mention) bool { return strings.HasPrefix(m.site, "http:") }) &&
		(d == nil || d.Settings.URL == "" || webEncrypted(words, at.port)) {
		// Only the person, or a plugin known to answer so, has a password go out readable
		at.scheme, at.site = "https", "https"+strings.TrimPrefix(at.site, "http")
	}
	onlySite := ""
	if len(sites) == 1 {
		onlySite = sites[0].site
	}
	if u, err := url.Parse(at.site); err == nil && at.site != "" && (len(sites) > 0 || u.Path != "") {
		// The web address a model gives may correct one or be that of a page in it. Its parts have to be theirs too, the path behind that very host or by itself, and it is not less encrypted
		pathWritten := len(all) == 1
		if u.Path != "" {
			host := `(?i:` + name + `)`
			if u.Port() != "" {
				host += ":" + u.Port()
			}
			pathWritten = regexp.MustCompile(`(?:(?:^|[^\w.-])` + host + `|^|[\s"'(])` + regexp.QuoteMeta(u.Path) + `(?:$|[^\w-])`).MatchString(words)
			if first, err := url.Parse(onlySite); err == nil && first.Path == u.Path {
				pathWritten = true // only the port was corrected
			}
		}
		if pathWritten && (portWritten || u.Port() == "" && (len(sites) == 0 || slices.ContainsFunc(sites, func(m mention) bool { return m.port == 0 }))) && (at.scheme == "https" || !secure) {
			port, _ := strconv.Atoi(u.Port()) //nolint:errcheck // no number is no port
			return mention{at.site, port}, true
		}
		if len(all) > 0 {
			return all[0], len(all) == 1
		}
	}
	if portWritten {
		at := slices.IndexFunc(sites, func(m mention) bool { return m.port == at.port })
		if at >= 0 {
			// The same port with several paths says not which
			return sites[at], !slices.ContainsFunc(sites[at+1:], func(m mention) bool { return m.port == sites[at].port })
		}
	}
	if portWritten && len(sites) > 0 {
		// Only the port is another: what else they wrote stays
		u, err := url.Parse(sites[0].site)
		if err != nil || len(sites) > 1 {
			return mention{}, false
		}
		u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(at.port))
		return mention{u.String(), at.port}, true
	}
	if portWritten {
		return mention{port: at.port}, true
	}
	if len(all) == 1 {
		return all[0], true
	}
	return mention{}, len(all) == 0
}

// wrote reports whether words hold a value whole: db.internal is not in db.internal.example, nor in a longer word.
func wrote(words, value string) bool {
	words, value = strings.ToLower(words), strings.ToLower(value)
	if value == "" {
		return false
	}
	parts := strings.Contains(value, ":")
	for from := 0; ; {
		at := strings.Index(words[from:], value)
		if at < 0 {
			return false
		}
		start, end := from+at, from+at+len(value)
		// An IPv6 address goes on behind a colon as well
		longer := parts && (strings.HasSuffix(words[:start], ":") || strings.HasPrefix(words[end:], ":"))
		if !longer && !joins(words[max(0, start-besides):start], true) && !joins(words[end:min(len(words), end+besides)], false) {
			return true
		}
		from = start + 1
	}
}

// besides is how many bytes beside a name tell whether it goes on: two letters of any alphabet.
const besides = 2 * utf8.UTFMax

// joins reports whether text goes on into a name beside it: a letter, a digit, _ or -, or a dot with one of them behind it.
func joins(text string, before bool) bool {
	r := []rune(text)
	if before {
		slices.Reverse(r)
	}
	inName := func(i int) bool {
		return len(r) > i && (r[i] == '_' || r[i] == '-' || !notWord.MatchString(string(r[i])))
	}
	return inName(0) || len(r) > 0 && r[0] == '.' && inName(1)
}

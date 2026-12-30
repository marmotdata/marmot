package kafkaconnect

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// This file is the same in every plugin that stores text its source may have written an address into.

var (
	// withPassword is an address with something behind its user or host, up to the end of the text.
	withPassword = regexp.MustCompile(`(?s)^[A-Za-z][A-Za-z0-9+.:-]*://([^/?#@\s:]*):(.*)$`)
	// plainWords are the words of a sentence that follows an address.
	plainWords = regexp.MustCompile(`^(\s+([A-Z][A-Z0-9_]*=)?(a|[A-Z]?[a-z]{2,}([._-][a-z]+)*)[.,:;]?)+$`)
	// closingQuote is a quote or bracket that surely ends an address: a tag, or the end of a value with the next one after it.
	closingQuote = regexp.MustCompile("^(</?[a-z][a-z0-9]{0,9}( [^<>@]*)?/?>|\\\\?[\"'`]([)\\]}]+[,:;]?|[,:;])[{\\[]*\\\\?[\"'`{\\[<])")
	// oracleUser is the user and the / before the password in an Oracle JDBC address.
	oracleUser = regexp.MustCompile(`(?i)^jdbc:oracle:[a-z0-9]+:[^/@\s]+/`)
	// principal is what stands before the : of somebody's name, such as user:ana@example.com.
	principal = regexp.MustCompile(`(?i)^(user|group|serviceaccount|principal|owner|mailto|email)$`)
	// addressStart is where an address in a text is found.
	addressStart = regexp.MustCompile(`(?i)jdbc:|://`)
)

// cleanAddressesIn cleans every address in a text and leaves the rest of it as it is. An address that can't be read is cut out, so a text that is one gives "".
func cleanAddressesIn(text string) string {
	masked, templates := maskTemplates(text)
	return unmaskTemplates(cleanText(masked), templates)
}

func cleanText(text string) string {
	if !addressStart.MatchString(text) {
		if bare := strings.TrimSpace(text); startsWithUser(bare) {
			return cleanMasked(bare, true)
		}
		return text
	}
	bare := strings.TrimSpace(text)
	if hasSpacedPassword(bare) {
		return ""
	}
	at := addressStart.FindStringIndex(bare)[0]
	// A text that is an address holds quotes only in the address
	whole := !strings.ContainsAny(bare, " \t\r\n") && (at == 0 || addressScheme.MatchString(bare[:at]))
	var out strings.Builder
	for {
		found := addressStart.FindStringIndex(text)
		if found == nil {
			out.WriteString(text)
			return out.String()
		}
		start, end := found[0], found[1]
		for start > 0 {
			r, size := utf8.DecodeLastRuneInString(text[:start])
			if !isSchemeRune(r) {
				break
			}
			start -= size
		}
		for start < found[0] {
			r, size := utf8.DecodeRuneInString(text[start:])
			if isLetter(r) || isTemplate(r) {
				break
			}
			start += size
		}
		closed, cut := false, false
	scan:
		for end < len(text) && !isBlank(text[end]) {
			switch {
			case startsAnother(text[end:]):
				closed = true
				break scan
			case whole || !quotes(text[end:]):
				end++
			default:
				switch readQuote(text[:start], text[start:end], text[end:]) {
				case quoteInPassword:
					end += quoteWidth(text[end:])
					continue
				case quoteCloses:
					closed = true
				case quoteUnclear:
					cut = true
				}
				break scan
			}
		}
		if cut {
			end = addressEnd(text, end+strings.Index(text[end:], "@"))
			out.WriteString(text[:start])
			text = text[end:]
			continue
		}
		address := text[start:end]
		// A quote right behind the : of a user is where its password begins
		noPort := !closed && end < len(text) && !isBlank(text[end]) && strings.HasSuffix(address, ":")
		// What closes a sentence or a bracket around the address is not part of it
		for address != "" {
			last := address[len(address)-1]
			closing := strings.IndexByte(")]}", last)
			if strings.IndexByte(".,;:!", last) < 0 && (closing < 0 || strings.IndexByte(address, "([{"[closing]) >= 0) {
				break
			}
			address = address[:len(address)-1]
		}
		first := out.Len() == 0 && strings.TrimSpace(text[:start]) == ""
		further := 0
		if !closed && !strings.Contains(address, "@") {
			further = passwordEnd(text, end, first)
		}
		if !strings.Contains(address, "//") && !strings.ContainsAny(address, "@=") && (further == 0 || !oracleUser.MatchString(address)) {
			// A driver such as jdbc:postgresql, or a database in a file or in memory
			out.WriteString(text[:end])
			text = text[end:]
			continue
		}
		clean := ""
		if !noPort || further == 0 {
			clean = cleanMasked(address, true)
		}
		out.WriteString(text[:start])
		out.WriteString(clean)
		if clean == "" && further > 0 {
			text = text[further:]
		} else {
			text = text[start+len(address):]
		}
	}
}

// startsWithUser reports whether s, which has no scheme, begins with the user and password or the token of a server. An address such as token@example.com is taken for somebody's e-mail.
func startsWithUser(s string) bool {
	rest, slashes := strings.CutPrefix(s, "//")
	end := cutAt(rest, "/?#")
	authority, tail := rest[:end], rest[end:]
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		user, host := authority[:at], authority[at+1:]
		name, _, hasPassword := strings.Cut(user, ":")
		if strings.ContainsAny(user, " \t\r\n\"'(") || isVersion(host) {
			return false
		}
		if slashes || hasNumberedPort(host) {
			return true
		}
		if hasPassword {
			return !principal.MatchString(name) || tail != ""
		}
		return user != "" && strings.Contains(host, ".") && strings.HasPrefix(tail, "/")
	}
	// A password with a / in it
	name, port, hasPort := strings.Cut(authority, ":")
	at := strings.LastIndex(tail, "@")
	if name == "" || !hasPort || at < 0 || strings.ContainsAny(authority+tail[:at], " \t\r\n\"'(") {
		return false
	}
	host := tail[at+1:]
	host = host[:cutAt(host, "/?#")]
	return hasNumberedPort(host) || !isPort(port) && !isVersion(host) && (slashes || strings.Contains(host, "."))
}

// hasSpacedPassword reports whether a text is one address with a blank in its password. A host before the blank, or a sentence after it, makes it an address and a text.
func hasSpacedPassword(s string) bool {
	found := withPassword.FindStringSubmatch(s)
	if found == nil {
		return false
	}
	name, rest := found[1], found[2]
	at := strings.LastIndex(rest, "@")
	blank := strings.IndexAny(rest, " \t\r\n")
	if blank < 0 || at < blank {
		return false
	}
	host := rest[at+1:]
	host = host[:cutAt(host, "/?#;")]
	if isVersion(host) || !readableHosts(host) || strings.ContainsAny(rest[at:], " \t\r\n") || addressStart.MatchString(rest) {
		return false
	}
	before := name + ":" + rest[:blank]
	user := strings.LastIndex(before, "@")
	before = before[user+1:]
	before = strings.TrimRight(before[:cutAt(before, "/?#")], ".,:;")
	if !readableHosts(before) {
		return true
	}
	return !plainWords.MatchString(rest[blank:at]) && !strings.Contains(before, ".") && !strings.HasPrefix(strings.ToLower(before), "localhost") && (user < 0 || !hasNumberedPort(before))
}

// passwordEnd is where an address ends whose password has a blank or a quote at end, or 0 when no @ follows. It looks no further than the line or the next address, and in a text that begins with the address for the last @.
func passwordEnd(text string, end int, first bool) int {
	rest := text[end:]
	if next := addressStart.FindStringIndex(rest); next != nil {
		rest = rest[:next[0]]
	}
	at := strings.LastIndex(rest, "@")
	if !first {
		at = strings.Index(rest[:cutAt(rest, "\r\n")], "@")
	}
	if at < 0 {
		return 0
	}
	return addressEnd(text, end+at)
}

// addressEnd is the first blank or quote after the @ at a place in the text.
func addressEnd(text string, at int) int {
	for at < len(text) && !isBlank(text[at]) && !quotes(text[at:]) {
		at++
	}
	return at
}

func isBlank(b byte) bool { return strings.IndexByte(" \t\r\n", b) >= 0 }

// quotes reports whether s begins with a quote or a bracket that ends an address, written as it is or as \" in a string.
func quotes(s string) bool {
	return strings.IndexByte("\"'`<>", s[0]) >= 0 || len(s) > 1 && s[0] == '\\' && (s[1] == '"' || s[1] == '\'')
}

func quoteWidth(s string) int {
	if s[0] == '\\' {
		return 2
	}
	return 1
}

// longestPassword is how much of an address and of what follows a quote is looked at, as each quote in a long password is looked at by itself.
const longestPassword = 1 << 10

const (
	quoteEnds       = iota // the address ends, and maybe in the middle of a password
	quoteCloses            // the address ends for sure
	quoteInPassword        // the quote is a character of a password
	quoteUnclear           // it could be either, so the address is cut out up to the @
)

// readQuote says what the quote or bracket is that rest begins with, after an address that began behind before. It is a character of a password when an @ follows in the same word, unless the text around it shows that it closes.
func readQuote(before, address, rest string) int {
	all := rest
	rest = rest[:min(len(rest), longestPassword)]
	quote := rest[:quoteWidth(rest)]
	opened := strings.HasSuffix(before, quote) && !strings.HasSuffix(before, `\`+quote) || quote == ">" && strings.ContainsAny(lastByte(before), "<=")
	if len(address) <= longestPassword && (closingQuote.MatchString(rest) || opened && quote == ">") {
		return quoteCloses
	}
	start := address[:min(len(address), longestPassword)]
	user := oracleUser.ReplaceAllString(start, "")
	if _, authority, ok := strings.Cut(start, "//"); ok {
		user = authority
	}
	hasUser := !strings.ContainsAny(user, "/?#")
	if hasUser && (len(address) > longestPassword || len(all) > longestPassword && cutAt(rest, " \t\r\n@") == longestPassword) {
		if word := all[:cutAt(all, " \t\r\n")]; strings.Contains(word, "@") {
			return quoteUnclear
		}
		return quoteEnds
	}
	word := rest[len(quote):]
	word = word[:cutAt(word, " \t\r\n")]
	hasColon := strings.Contains(user, ":") || oracleUser.MatchString(address)
	if !hasUser || !strings.Contains(word, "@") || !hasColon && !strings.Contains(word[:cutAt(word, "/?#")], "@") {
		if opened {
			return quoteCloses
		}
		return quoteEnds
	}
	next, _ := utf8.DecodeRuneInString(word)
	switch {
	case unicode.IsLetter(next) || unicode.IsDigit(next):
		return quoteInPassword
	case opened && next == '>' || !hasColon:
		return quoteCloses
	case opened && strings.ContainsRune(",;:.)]}|&/", next):
		return quoteUnclear
	}
	return quoteInPassword
}

func lastByte(s string) string { return s[max(0, len(s)-1):] }

// startsAnother reports whether s begins with a comma and another address, as in a list of them.
func startsAnother(s string) bool {
	if s[0] != ',' {
		return false
	}
	scheme, _, ok := strings.Cut(s[1:min(len(s), 64)], "://")
	return ok && scheme != "" && !strings.ContainsFunc(scheme, func(r rune) bool { return !isSchemeRune(r) })
}

func isSchemeRune(r rune) bool {
	return isLetter(r) || r >= '0' && r <= '9' || strings.ContainsRune("+.:-", r) || isTemplate(r)
}

func isLetter(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' }

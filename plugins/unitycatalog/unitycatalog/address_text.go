package unitycatalog

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// This file is the same in every plugin that stores text its source may have written an address into.

var (
	// spacedPassword is a user and password before an @ with a blank in them, which would end the address too early.
	spacedPassword = regexp.MustCompile(`://[^/?#@\s]*:[^/?#@]*\s[^/?#@]*@|(?i:jdbc:oracle:[a-z0-9]+:)[^/@\s]+/[^@]*\s[^@]*@`)
	// principal is what stands before the : of somebody's name, such as user:ana@example.com.
	principal = regexp.MustCompile(`(?i)^(user|group|serviceaccount|principal|owner|mailto|email)$`)
	// addressStart is where an address in a text is found.
	addressStart = regexp.MustCompile(`(?i)jdbc:|://`)
)

// cleanAddressesIn cleans every address in a text and leaves the rest of it as it is. A text that is an address, or has one in it, that can't be read gives "".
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
	if spacedPassword.MatchString(text) {
		return ""
	}
	bare := strings.TrimSpace(text)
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
		for end < len(text) && !strings.ContainsRune(" \t\r\n", rune(text[end])) && (whole || !quotes(text[end:]) || quotedPassword(text[found[1]:end], text[end:])) && !startsAnother(text[end:]) {
			end++
		}
		address := text[start:end]
		// What closes a sentence or a bracket around the address is not part of it
		for address != "" {
			last := address[len(address)-1]
			closing := strings.IndexByte(")]}", last)
			if strings.IndexByte(".,;:!", last) < 0 && (closing < 0 || strings.IndexByte(address, "([{"[closing]) >= 0) {
				break
			}
			address = address[:len(address)-1]
		}
		if !strings.Contains(address, "//") && !strings.ContainsAny(address, "@=") {
			// A driver such as jdbc:postgresql, or a database in a file or in memory
			out.WriteString(text[:end])
			text = text[end:]
			continue
		}
		clean := cleanMasked(address, true)
		if clean == "" {
			return ""
		}
		out.WriteString(text[:start])
		out.WriteString(clean)
		text = text[start+len(address):]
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

// quotes reports whether s begins with a quote or a bracket that ends an address, written as it is or as \" in a string.
func quotes(s string) bool {
	return strings.IndexByte("\"'`<>", s[0]) >= 0 || len(s) > 1 && s[0] == '\\' && (s[1] == '"' || s[1] == '\'')
}

// quotedPassword reports whether the quote that rest begins with is a character of a password: no @ came before it, a letter or digit follows it and the @ is in the same word.
func quotedPassword(before, rest string) bool {
	word := strings.TrimPrefix(rest, "\\")[1:]
	word = word[:cutAt(word, " \t\r\n")]
	if r, _ := utf8.DecodeRuneInString(word); !unicode.IsLetter(r) && !unicode.IsDigit(r) {
		return false
	}
	if _, authority, ok := strings.Cut(before, "//"); ok {
		before = authority
	}
	return !strings.ContainsAny(before, "/?#@") && strings.Contains(word[:cutAt(word, "/?#")], "@")
}

// startsAnother reports whether s begins with a comma and another address, as in a list of them.
func startsAnother(s string) bool {
	if s[0] != ',' {
		return false
	}
	scheme, _, ok := strings.Cut(s[1:], "://")
	return ok && scheme != "" && !strings.ContainsFunc(scheme, func(r rune) bool { return !isSchemeRune(r) })
}

func isSchemeRune(r rune) bool {
	return isLetter(r) || r >= '0' && r <= '9' || strings.ContainsRune("+.:-", r) || isTemplate(r)
}

func isLetter(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' }

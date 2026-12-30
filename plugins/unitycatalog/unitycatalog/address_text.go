package unitycatalog

import (
	"regexp"
	"strings"
)

// This file is the same in every plugin that stores text its source may have written an address into.

// spacedPassword is a user and password before an @ with a blank in them, which would end the address too early.
var spacedPassword = regexp.MustCompile(`://[^/?#@\s]*:[^/?#@]*\s[^/?#@]*@`)

// cleanAddressesIn cleans every address in a text and leaves the rest of it as it is. A text that is an address, or has one in it, that can't be read gives "".
func cleanAddressesIn(text string) string {
	if bare := strings.TrimSpace(text); !strings.Contains(bare, "://") {
		// user:password@host without a scheme, but not image:tag@sha256:digest
		user, host, ok := strings.Cut(bare, "@")
		if ok && strings.Contains(user, ":") && !strings.ContainsAny(user, " \t\r\n/{\"") && !strings.HasPrefix(host, "sha256:") || strings.HasPrefix(strings.ToLower(bare), "jdbc:") {
			return cleanAddress(bare, true)
		}
		return text
	}
	if spacedPassword.MatchString(text) {
		return ""
	}
	var out strings.Builder
	for {
		at := strings.Index(text, "://")
		if at < 0 {
			out.WriteString(text)
			return out.String()
		}
		start := at
		for start > 0 && isSchemeByte(text[start-1]) {
			start--
		}
		for start < at && !isLetter(text[start]) {
			start++
		}
		end := at + len("://")
		for end < len(text) && !strings.ContainsRune(" \t\r\n\"'`<>\\", rune(text[end])) && !startsAnother(text[end:]) {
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
		clean := cleanAddress(address, true)
		if clean == "" {
			return ""
		}
		out.WriteString(text[:start])
		out.WriteString(clean)
		text = text[start+len(address):]
	}
}

// startsAnother reports whether s begins with a comma and another address, as in a list of them.
func startsAnother(s string) bool {
	if s[0] != ',' {
		return false
	}
	i := 1
	for i < len(s) && isSchemeByte(s[i]) {
		i++
	}
	return i > 1 && strings.HasPrefix(s[i:], "//") && s[i-1] == ':'
}

func isSchemeByte(b byte) bool {
	return isLetter(b) || b >= '0' && b <= '9' || strings.IndexByte("+.:-", b) >= 0
}

func isLetter(b byte) bool { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }

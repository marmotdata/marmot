package agent

import (
	"encoding/json"
	"regexp"
	"strings"
)

// address finds an email address, also inside other text and as a link writes it. Letters of any alphabet count, on both sides of the @. A host must end in a word, so a version such as pkg@1.2.3 is none, and one without a dot is not told from other text.
var address = regexp.MustCompile(`("[^"\s]+"|[^\s@＠<>()\[\]"',;:=?&|]+?)(?:@|＠|%40)(?:(?:[\p{L}\p{N}_-]+\.)+\p{L}[\p{L}\p{N}-]*|\[[^\]\s]+\])`)

// NoAddress is s with only what is before the @ of each email address in it. An account made by a sign-in or an invitation is often named by an address, and what is before the @ is enough to tell who is meant. A login in a link, such as postgres://app@db.example.com, reads like an address and is cut too; git@ is what addresses of repositories start with and is nobody's.
func NoAddress(s string) string {
	for {
		cut := address.ReplaceAllStringFunc(s, func(found string) string {
			if strings.HasPrefix(strings.TrimPrefix(found, "//"), "git@") {
				return found
			}
			return address.FindStringSubmatch(found)[1]
		})
		// Again, because what is left of one address can be the start of another
		if cut == s {
			return s
		}
		s = cut
	}
}

// HoldsAddress reports whether an email address is anywhere in v, names of fields included. What cannot be read counts as holding one.
func HoldsAddress(v any) bool {
	raw, err := json.Marshal(v)
	if err != nil {
		return true
	}
	var read any
	if json.Unmarshal(raw, &read) != nil {
		return true
	}
	return holdsAddress(read)
}

func holdsAddress(v any) bool {
	switch v := v.(type) {
	case string:
		return NoAddress(v) != v
	case map[string]any:
		for name, inner := range v {
			if holdsAddress(name) || holdsAddress(inner) {
				return true
			}
		}
	case []any:
		for _, inner := range v {
			if holdsAddress(inner) {
				return true
			}
		}
	}
	return false
}

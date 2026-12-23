package agent

import (
	"encoding/json"
	"regexp"
	"strings"
)

// address finds an email address, also inside other text. Letters of any alphabet count, on both sides of the @.
var address = regexp.MustCompile(`[^\s@<>()\[\]"',;:=?&|]+@(?:[\p{L}\p{N}-]+\.)+[\p{L}\p{N}-]+`)

// gitUser is what every address of a repository over SSH starts with, which is nobody's.
const gitUser = "git@"

// NoAddress is s with only what is before the @ of each email address in it. An account made by a sign-in or an invitation is often named by an address, and what is before the @ is enough to tell who is meant.
func NoAddress(s string) string {
	return address.ReplaceAllStringFunc(s, func(found string) string {
		if strings.HasPrefix(found, gitUser) {
			return found
		}
		return found[:strings.LastIndexByte(found, '@')]
	})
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

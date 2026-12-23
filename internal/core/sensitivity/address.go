package sensitivity

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

// address finds an email address, also inside other text and as a link writes it. Letters of any alphabet count, on both sides of the @. A host must end in a word, so a version such as pkg@1.2.3 is none, and one without a dot is not told from other text.
var address = regexp.MustCompile(`("[^"\s]+"|[^\s@＠<>()\[\]"',;:=?&|]+?)(?:@|＠|%40)(?:(?:[\p{L}\p{N}_-]+\.)+\p{L}[\p{L}\p{N}-]*|\[[^\]\s]+\])`)

// login finds who a connection address signs in as, such as app@ in postgres://app@db.internal, which is an account of a system and not where a person is written to.
var login = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^\s/?#@]+)@`)

// NoAddress is s with only what is before the @ of each email address in it, which is enough to tell who is meant. Connection addresses, and those of repositories, which start with git@, stay as they are.
func NoAddress(s string) string {
	var b strings.Builder
	at := 0
	for _, m := range login.FindAllStringSubmatchIndex(s, -1) {
		b.WriteString(cut(s[at:m[0]]))
		// The account can itself be named by an address, written user%40host
		b.WriteString(cut(s[m[2]:m[3]]) + "@")
		at = m[1]
	}
	b.WriteString(cut(s[at:]))
	return b.String()
}

func cut(s string) string {
	for {
		out := address.ReplaceAllStringFunc(s, func(found string) string {
			if strings.HasPrefix(found, "git@") {
				return found
			}
			return address.FindStringSubmatch(found)[1]
		})
		// Again, because what is left of one address can be the start of another
		if out == s {
			return s
		}
		s = out
	}
}

// WithoutAddresses is v, as JSON has it, with NoAddress applied to every text in it, names of fields included. What cannot be read is nil.
func WithoutAddresses(v any) any {
	read, err := plain(v)
	if err != nil {
		return nil
	}
	return each(read, NoAddress)
}

// HoldsAddress reports whether an email address is anywhere in v, names of fields included. What cannot be read counts as holding one.
func HoldsAddress(v any) bool {
	read, err := plain(v)
	if err != nil {
		return true
	}
	held := false
	each(read, func(s string) string {
		held = held || NoAddress(s) != s
		return s
	})
	return held
}

func plain(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	// Numbers stay as they are written, or a long one would be rounded
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var out any
	return out, d.Decode(&out)
}

func each(v any, do func(string) string) any {
	switch v := v.(type) {
	case string:
		return do(v)
	case map[string]any:
		out := make(map[string]any, len(v))
		for name, inner := range v {
			out[do(name)] = each(inner, do)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, inner := range v {
			out[i] = each(inner, do)
		}
		return out
	}
	return v
}

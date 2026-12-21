package onetrust

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// record is one inventory record as OneTrust returns it. Most attributes depend on the tenant's schema, so the record is kept as raw fields and read by field name: an attribute appears at the top level or, for some custom attributes, inside selectFields or textFields.
type record map[string]json.RawMessage

// raw returns the raw value of a field, looking in the record and then in its selectFields and textFields maps.
func (r record) raw(field string) json.RawMessage {
	if field == "" {
		return nil
	}
	if v, ok := r[field]; ok {
		return v
	}
	for _, group := range []string{"selectFields", "textFields"} {
		var m map[string]json.RawMessage
		if json.Unmarshal(r[group], &m) == nil {
			if v, ok := m[field]; ok {
				return v
			}
		}
	}
	return nil
}

// strings returns a field's values as text: a text attribute is one value, a select attribute is the value of each option chosen.
func (r record) strings(field string) []string {
	return valueStrings(r.raw(field))
}

// str returns a field's values joined with a comma.
func (r record) str(field string) string {
	return strings.Join(r.strings(field), ", ")
}

// key returns the key of a status-like field, such as active.
func (r record) key(field string) string {
	var v struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	}
	raw := r.raw(field)
	if json.Unmarshal(raw, &v) == nil && (v.Key != "" || v.Name != "") {
		if v.Key != "" {
			return strings.TrimSpace(v.Key)
		}
		return strings.TrimSpace(v.Name)
	}
	return r.str(field)
}

// people returns the display names a user attribute gives, leaving out any that holds an email address. A user OneTrust names only by ID is left out too: the plugin never looks people up.
func (r record) people(field string) []string {
	var out []string
	for _, s := range valueStrings(r.raw(field)) {
		if strings.Contains(s, "@") || looksLikeID(s) {
			continue
		}
		out = appendOnce(out, s)
	}
	return out
}

// valueStrings flattens an attribute value into text. An option or user is an object whose value or name is its text; its ID, valueKey and anything else are not read.
func valueStrings(raw json.RawMessage) []string {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	switch raw[0] {
	case '"':
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if s = oneLine(s); s != "" {
				return []string{s}
			}
		}
		return nil
	case '[':
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return nil
		}
		var out []string
		for _, it := range items {
			for _, s := range valueStrings(it) {
				out = appendOnce(out, s)
			}
		}
		return out
	case '{':
		var obj struct {
			Value *json.RawMessage `json:"value"`
			Name  *string          `json:"name"`
		}
		if json.Unmarshal(raw, &obj) != nil {
			return nil
		}
		if obj.Value != nil {
			return valueStrings(*obj.Value)
		}
		if obj.Name != nil {
			if s := oneLine(*obj.Name); s != "" {
				return []string{s}
			}
		}
		return nil
	case 't', 'f':
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			return []string{strconv.FormatBool(b)}
		}
	default:
		var n json.Number
		if json.Unmarshal(raw, &n) == nil {
			return []string{n.String()}
		}
	}
	return nil
}

// looksLikeID says whether s is a bare UUID, which names a user without saying who they are.
func looksLikeID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, ch := range s {
		switch i {
		case 8, 13, 18, 23:
			if ch != '-' {
				return false
			}
		default:
			if !strings.ContainsRune("0123456789abcdefABCDEF", ch) {
				return false
			}
		}
	}
	return true
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func appendOnce(list []string, items ...string) []string {
	for _, s := range items {
		if s != "" && !slices.Contains(list, s) {
			list = append(list, s)
		}
	}
	return list
}

// slug turns a name into a tag part: lower case, with every run of other characters a single dash.
func slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

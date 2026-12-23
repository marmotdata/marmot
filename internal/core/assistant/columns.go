package assistant

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
)

type schemaColumnInfo struct {
	name, typ, comment string
	// nullable is whether the column may hold no value, or nil when its plugin does not say
	nullable *bool
}

// schemaColumns is allColumns when any of them has a comment, and none otherwise.
func schemaColumns(raw string) []schemaColumnInfo {
	columns := allColumns(raw)
	if !slices.ContainsFunc(columns, func(c schemaColumnInfo) bool { return c.comment != "" }) {
		return nil
	}
	return columns
}

// allColumns reads a schema value that is a JSON list of columns, as plugins such as ClickHouse's store it, by the names plugins use for a column's name, type and comment. None when the value is not such a list.
func allColumns(raw string) []schemaColumnInfo {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "[") {
		return nil
	}
	var list []map[string]any
	if json.Unmarshal([]byte(raw), &list) != nil {
		return nil
	}
	pick := func(m map[string]any, names ...string) string {
		for _, n := range names {
			if s, ok := m[n].(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
		}
		return ""
	}
	var out []schemaColumnInfo
	for _, m := range list {
		c := schemaColumnInfo{
			name:    pick(m, "column_name", "name", "field", "column"),
			typ:     pick(m, "data_type", "type", "column_type"),
			comment: pick(m, "comment", "description", "doc", "remarks"),
		}
		if c.name == "" {
			continue
		}
		for _, key := range []string{"is_nullable", "nullable", "isNullable"} {
			switch v := m[key].(type) {
			case bool:
				c.nullable = &v
			case string:
				if yes := strings.EqualFold(v, "yes") || strings.EqualFold(v, "true"); yes || strings.EqualFold(v, "no") || strings.EqualFold(v, "false") {
					c.nullable = &yes
				}
			}
		}
		out = append(out, c)
	}
	return out
}

// catalogueLine is catalogue text on one line, with characters nobody can see dropped, so nothing written into the catalogue can start a line of its own and pass for a heading.
func catalogueLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

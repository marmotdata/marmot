package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The catalogue's fetch cuts a metadata value at 200 characters and shows a schema a plugin stores as one JSON list of columns as its first 80 characters, so a table's comment can lose the sentence that says what a row is ("one row per day and model; count on one snapshot_date") and its column comments are never seen. A model that cannot see a table's grain sums, counts or averages the wrong rows. Until fetch shows them whole (internal/mcp, writeMetadata and writeSchema, upstream), the assistant reads the asset again and adds what fetch cut.

// Bounds on what is added to a fetch: the catalogue cuts metadata values longer than fetchMetadataValue, and fetchSchemaValue is where it cuts a schema value.
const (
	fetchMetadataValue = 200
	fetchSchemaValue   = 80
	maxInFullAssets    = 3
	maxInFullValue     = 2000
	maxInFullColumns   = 80
	maxColumnComment   = 300
	maxInFullRunes     = 8000
)

// inFull is what a fetch answer cut from the assets it read, read again as the person: metadata values in full and every column with its comment. Empty when fetch cut nothing that matters.
func inFull(ctx context.Context, tr *transport, text string) string {
	var b strings.Builder
	n := 0
	for _, m := range fetchCard.FindAllStringSubmatch(text, -1) {
		// Only an asset has a type line and no kind in its heading
		if m[2] != "" || m[3] == "" || n == maxInFullAssets {
			continue
		}
		n++
		var a struct {
			Schema   map[string]string `json:"schema"`
			Metadata map[string]any    `json:"metadata"`
		}
		if !getJSON(ctx, tr, "/api/v1/assets/"+url.PathEscape(m[5]), &a) {
			continue
		}
		if listed(text, a.Schema) {
			a.Schema = nil
		}
		section := assetInFull(a.Metadata, a.Schema)
		if section == "" {
			continue
		}
		fmt.Fprintf(&b, "\n\n## %s in full\n%s", catalogueLine(m[1]), section)
	}
	if b.Len() == 0 {
		return ""
	}
	out := "\n\n# What the cards above cut short, as the catalogue holds it" + b.String()
	return truncate(out, maxInFullRunes)
}

// assetInFull is an asset's long metadata values and its columns' comments, or empty when fetch showed them all.
func assetInFull(metadata map[string]any, schema map[string]string) string {
	var b strings.Builder
	keys := make([]string, 0, len(metadata))
	for k := range metadata {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		s, ok := metadata[k].(string)
		if !ok || utf8.RuneCountInString(s) <= fetchMetadataValue {
			continue
		}
		fmt.Fprintf(&b, "- %s: %s\n", catalogueLine(k), truncate(catalogueLine(s), maxInFullValue))
	}
	keys = keys[:0]
	for k := range schema {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		cols := schemaColumns(schema[k])
		if len(cols) == 0 || utf8.RuneCountInString(schema[k]) <= fetchSchemaValue {
			continue
		}
		fmt.Fprintf(&b, "Columns (%s):\n", catalogueLine(k))
		for i, c := range cols {
			if i == maxInFullColumns {
				fmt.Fprintf(&b, "[%d more columns not shown]\n", len(cols)-maxInFullColumns)
				break
			}
			fmt.Fprintf(&b, "- %s", catalogueLine(c.name))
			if c.typ != "" {
				fmt.Fprintf(&b, ": %s", truncate(catalogueLine(c.typ), 80))
			}
			if c.comment != "" {
				fmt.Fprintf(&b, ", %s", truncate(catalogueLine(c.comment), maxColumnComment))
			}
			b.WriteString("\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

type schemaColumnInfo struct {
	name, typ, comment string
	// nullable is whether the column may hold no value, or nil when its plugin does not say
	nullable *bool
}

// listed reports whether a fetch answer has every column of a schema with its whole comment.
func listed(text string, schema map[string]string) bool {
	for _, raw := range schema {
		for _, c := range schemaColumns(raw) {
			if !strings.Contains(text, "\n- "+catalogueLine(c.name)+": ") || !strings.Contains(text, catalogueLine(c.comment)) {
				return false
			}
		}
	}
	return true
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

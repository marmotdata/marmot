package snowflake

import "strings"

// quote writes an identifier exactly as Snowflake stores it, double-quoted with any double quote doubled, so a name is never folded to upper case or read as SQL.
func quote(id string) string {
	return `"` + strings.ReplaceAll(id, `"`, `""`) + `"`
}

// qualified quotes and joins the parts of a name, such as database, schema and table.
func qualified(parts ...string) string {
	quoted := make([]string, len(parts))
	for i, p := range parts {
		quoted[i] = quote(p)
	}
	return strings.Join(quoted, ".")
}

// splitName splits a dotted name as Snowflake writes it in ACCESS_HISTORY, EXPLAIN and SHOW output, such as SHOP.SALES.ORDERS or SHOP."Sales".ORDERS: a quoted part keeps its case without its quotes, and an unquoted part is already the stored name.
func splitName(name string) []string {
	var parts []string
	var b strings.Builder
	inQuotes := false
	for i := 0; i < len(name); i++ {
		ch := name[i]
		switch {
		case ch == '"' && inQuotes && i+1 < len(name) && name[i+1] == '"':
			b.WriteByte('"')
			i++
		case ch == '"':
			inQuotes = !inQuotes
		case ch == '.' && !inQuotes:
			parts = append(parts, b.String())
			b.Reset()
		default:
			b.WriteByte(ch)
		}
	}
	return append(parts, b.String())
}

// objectKey identifies a schema object by database, schema and name, for matching names Snowflake reports elsewhere against discovered assets.
func objectKey(database, schema, name string) string {
	return database + "\x00" + schema + "\x00" + name
}

// keyOf returns the objectKey of a three-part dotted name, or "" when it has another number of parts.
func keyOf(name string) string {
	parts := splitName(name)
	if len(parts) != 3 {
		return ""
	}
	return objectKey(parts[0], parts[1], parts[2])
}

package firstquestions

import (
	"regexp"
	"strings"
)

// columnar are the plugins of sources that read only the columns asked for, so that many rows are no trouble.
var columnar = strings.Fields("redshift snowflake databricks trino clickhouse duckdb bigquery dremio athena")

// statement counts the rows of from by what, in SQL that is only judged and never run: whoever answers the question writes their own.
func statement(what, as, count, from, group string) string {
	return "SELECT " + what + " AS " + as + ", COUNT(*) AS " + count + "\nFROM " + from + "\nGROUP BY " + group
}

// quote writes a column's name the way the table's own is written.
func quote(from, name string) string {
	mark := `"`
	if strings.Contains(from, "`") {
		mark = "`"
	}
	return mark + strings.ReplaceAll(name, mark, mark+mark) + mark
}

// preview is a statement that lists a table's first rows, as dataquery writes one for each source.
var preview = regexp.MustCompile(`^SELECT (?:TOP 10 )?\*\nFROM ([^\n]+)(?:\nLIMIT 10|\nFETCH FIRST 10 ROWS ONLY)?$`)

// bracketed is a name as SQL Server's previews write it. The sensitivity check is never certain of a statement with square brackets, which mean something else in other sources.
var bracketed = regexp.MustCompile(`\[((?:[^\]]|\]\])+)\]`)

// tableIn is how the preview of a table names it, or "" for a source whose language is not SQL.
func tableIn(statement string) string {
	m := preview.FindStringSubmatch(statement)
	if m == nil {
		return ""
	}
	return bracketed.ReplaceAllStringFunc(m[1], func(name string) string {
		return quote("", strings.ReplaceAll(name[1:len(name)-1], "]]", "]"))
	})
}

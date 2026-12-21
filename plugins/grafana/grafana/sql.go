package grafana

import (
	"net"
	"strings"
	"unicode"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// sqlSource describes how the tables read through one Grafana data source type are catalogued by the Marmot plugin for that technology. A lineage edge only lands when it uses the exact provider and path that plugin produces, so both come from projection.Lookup, the table the catalog importers share.
type sqlSource struct {
	// Technology is the name projection.Lookup knows the technology by.
	Technology string

	// tablePath builds the levels of the table's MRN from the parts of a reference in the query. database is the reference's own database when it has one, otherwise the data source's configured database; defaultSchema is the data source's configured schema, if any.
	tablePath func(database, schema, table string) []string

	// Port is the port the database listens on when the data source URL names a host without one. Empty for a service named by an account or project rather than an address, which gets no host hint.
	Port string

	// dottedQuotes reads a quoted name holding dots, such as BigQuery's `project.dataset.table`, as a qualified name.
	dottedQuotes bool
}

// datasourceMap maps the Grafana data source types that run SQL to the naming of the native Marmot plugin for the same technology. Older Grafana releases report the PostgreSQL data source as postgres; BigQuery and Snowflake each have a Grafana Labs and a community data source.
var datasourceMap = map[string]sqlSource{
	"grafana-postgresql-datasource":    {Technology: "postgres", tablePath: postgresPath, Port: "5432"},
	"postgres":                         {Technology: "postgres", tablePath: postgresPath, Port: "5432"},
	"mysql":                            {Technology: "mysql", tablePath: databaseTablePath, Port: "3306"},
	"mssql":                            {Technology: "mssql", tablePath: sqlServerPath, Port: "1433"},
	"grafana-clickhouse-datasource":    {Technology: "clickhouse", tablePath: databaseTablePath, Port: "9000"},
	"vertamedia-clickhouse-datasource": {Technology: "clickhouse", tablePath: databaseTablePath, Port: "8123"},
	"grafana-bigquery-datasource":      {Technology: "bigquery", tablePath: qualifiedPath, dottedQuotes: true},
	"doitintl-bigquery-datasource":     {Technology: "bigquery", tablePath: qualifiedPath, dottedQuotes: true},
	"grafana-snowflake-datasource":     {Technology: "snowflake", tablePath: snowflakePath},
	"michelin-snowflake-datasource":    {Technology: "snowflake", tablePath: snowflakePath},
}

// provider is the provider of the tables the technology's plugin catalogues.
func (s sqlSource) provider() string {
	return projectionFor(s.Technology).TableProvider
}

// projectionFor is the native naming of a technology. Every technology in datasourceMap is one projection.Lookup knows; a unit test pins that.
func projectionFor(technology string) projection.Projection {
	p, _ := projection.Lookup(technology)
	return p
}

// postgresPath names a table database.schema.table with the schema defaulting to public. Without a database there is no path the PostgreSQL plugin would recognise, so none is produced.
func postgresPath(database, schema, table string) []string {
	if database == "" {
		return nil
	}
	if schema == "" {
		schema = "public"
	}
	return projectionFor("postgres").TablePath(database, schema, table)
}

// databaseTablePath names a table database.table, the way the MySQL and ClickHouse plugins do. A query's schema qualifier is the database for these engines, which the projection holds at its schema level.
func databaseTablePath(database, schema, table string) []string {
	if schema != "" {
		database = schema
	}
	if database == "" {
		return nil
	}
	return projectionFor("mysql").TablePath("", database, table)
}

// sqlServerPath names a table database.schema.table with the schema defaulting to dbo, the way the SQL Server plugin does. Without a database there is no path that plugin would recognise, so none is produced.
func sqlServerPath(database, schema, table string) []string {
	if database == "" {
		return nil
	}
	if schema == "" {
		schema = "dbo"
	}
	return projectionFor("mssql").TablePath(database, schema, table)
}

// qualifiedPath names a BigQuery table project.dataset.table. BigQuery has no default dataset, so a table the query does not qualify with one is not guessed at.
func qualifiedPath(database, schema, table string) []string {
	if database == "" || schema == "" {
		return nil
	}
	return projectionFor("bigquery").TablePath(database, schema, table)
}

// snowflakePath names a Snowflake table database.schema.table with the schema defaulting to PUBLIC, Snowflake's own default; the data source's configured schema is passed in as schema when the query names none.
func snowflakePath(database, schema, table string) []string {
	if database == "" {
		return nil
	}
	if schema == "" {
		schema = "PUBLIC"
	}
	return projectionFor("snowflake").TablePath(database, schema, table)
}

// tableRef is one table a query reads, split into the parts the query
// qualified it with.
type tableRef struct {
	Database string
	Schema   string
	Table    string
}

// extractTables returns the tables a SQL query reads: every name after
// FROM or JOIN that is a plain table reference. Subqueries, function
// calls, CTE names, Grafana macros and template variables produce
// nothing, on the principle that a missing edge is better than one to
// a table that does not exist.
func extractTables(sql string) []tableRef {
	toks := tokenize(sql)
	ctes := cteNames(toks)

	var refs []tableRef
	seen := make(map[tableRef]bool)
	add := func(ref tableRef) {
		if ref.Schema == "" && ref.Database == "" && ctes[strings.ToLower(ref.Table)] {
			return
		}
		if !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
		}
	}

	for i, t := range toks {
		if !t.isKeyword("from") && !t.isKeyword("join") {
			continue
		}
		// ClickHouse's ARRAY JOIN unrolls a column, not a table.
		if t.isKeyword("join") && i > 0 && toks[i-1].isKeyword("array") {
			continue
		}

		next := i + 1
		for {
			ref, after, ok := parseTableRef(toks, next)
			if ok {
				add(ref)
			}
			if !t.isKeyword("from") {
				break
			}
			// A FROM list may name several tables separated by commas,
			// each with an optional alias.
			after = skipAlias(toks, after)
			if after >= len(toks) || !toks[after].isPunct(",") {
				break
			}
			next = after + 1
		}
	}

	return refs
}

// parseTableRef reads a possibly qualified table name starting at
// toks[i]. It reports false for anything that is not a table: a
// subquery, a function call, a template variable, or a keyword that
// happens to follow FROM.
func parseTableRef(toks []token, i int) (tableRef, int, bool) {
	if i >= len(toks) || toks[i].kind != tokIdent {
		return tableRef{}, i, false
	}

	parts := []string{toks[i].text}
	next := i + 1
	for next+1 < len(toks) && toks[next].isPunct(".") {
		switch toks[next+1].kind {
		case tokIdent:
			parts = append(parts, toks[next+1].text)
			next += 2
			continue
		default:
			// schema.$table: a variable inside the name.
			return tableRef{}, next, false
		}
	}

	if next < len(toks) && toks[next].isPunct("(") {
		return tableRef{}, next, false
	}
	if len(parts) == 1 && !toks[i].quoted && nonTableWords[strings.ToLower(parts[0])] {
		return tableRef{}, next, false
	}

	// Four-part SQL Server names carry the server first; the last
	// three parts are what identifies the table.
	if len(parts) > 3 {
		parts = parts[len(parts)-3:]
	}

	ref := tableRef{Table: parts[len(parts)-1]}
	if len(parts) >= 2 {
		ref.Schema = parts[len(parts)-2]
	}
	if len(parts) == 3 {
		ref.Database = parts[0]
	}
	return ref, next, true
}

// skipAlias advances past an optional table alias so a following comma
// can be seen.
func skipAlias(toks []token, i int) int {
	if i < len(toks) && toks[i].isKeyword("as") {
		i++
	}
	if i < len(toks) && toks[i].kind == tokIdent && (toks[i].quoted || !clauseWords[strings.ToLower(toks[i].text)]) {
		i++
	}
	return i
}

// cteNames returns the names defined in a WITH clause, lower-cased.
// Each is an identifier preceded by WITH, RECURSIVE or a comma and
// followed by an optional column list, AS and an opening parenthesis.
func cteNames(toks []token) map[string]bool {
	names := make(map[string]bool)
	for i, t := range toks {
		if t.kind != tokIdent || i == 0 {
			continue
		}
		prev := toks[i-1]
		if !prev.isKeyword("with") && !prev.isKeyword("recursive") && !prev.isPunct(",") {
			continue
		}

		next := i + 1
		if next < len(toks) && toks[next].isPunct("(") {
			next = closingParen(toks, next) + 1
		}
		if next+1 < len(toks) && toks[next].isKeyword("as") && toks[next+1].isPunct("(") {
			names[strings.ToLower(t.text)] = true
		}
	}
	return names
}

// closingParen returns the index of the parenthesis closing the one at
// toks[open], or the end of the tokens when it is unbalanced.
func closingParen(toks []token, open int) int {
	depth := 0
	for i := open; i < len(toks); i++ {
		switch {
		case toks[i].isPunct("("):
			depth++
		case toks[i].isPunct(")"):
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(toks)
}

// nonTableWords are keywords that can directly follow FROM or JOIN in
// place of a table name.
var nonTableWords = map[string]bool{
	"lateral": true, "only": true, "unnest": true, "values": true, "select": true, "dual": true,
}

// clauseWords are the keywords that can follow a table reference, so
// they are never read as its alias.
var clauseWords = map[string]bool{
	"where": true, "on": true, "join": true, "left": true, "right": true, "inner": true,
	"outer": true, "full": true, "cross": true, "natural": true, "group": true, "order": true,
	"limit": true, "union": true, "except": true, "intersect": true, "having": true,
	"window": true, "using": true, "set": true, "fetch": true, "offset": true, "for": true,
	"with": true, "select": true, "and": true, "or": true, "not": true, "lateral": true,
	"final": true, "prewhere": true, "sample": true, "settings": true, "format": true,
	"array": true, "tablesample": true, "straight_join": true, "into": true, "returning": true,
	"qualify": true, "when": true, "then": true, "else": true, "end": true, "case": true,
	"in": true, "is": true, "like": true, "between": true, "exists": true, "values": true,
}

type tokenKind int

const (
	tokIdent tokenKind = iota
	tokPunct
	tokVar
)

// token is one lexical unit of a query. Identifiers keep their text
// with any quoting removed; punctuation keeps the character; template
// variables and macros are marked so they can never become a name.
type token struct {
	kind   tokenKind
	text   string
	quoted bool
}

func (t token) isKeyword(word string) bool {
	return t.kind == tokIdent && !t.quoted && strings.EqualFold(t.text, word)
}

func (t token) isPunct(p string) bool {
	return t.kind == tokPunct && t.text == p
}

// tokenize splits a query into tokens. Comments and string literals
// are consumed so a FROM inside either cannot be mistaken for the real
// one. Grafana's $__macros, $var, ${var} and [[var]] forms all become
// variable tokens.
func tokenize(sql string) []token {
	var toks []token
	runes := []rune(sql)
	n := len(runes)

	for i := 0; i < n; {
		r := runes[i]

		switch {
		case unicode.IsSpace(r):
			i++

		case r == '-' && i+1 < n && runes[i+1] == '-':
			for i < n && runes[i] != '\n' {
				i++
			}

		case r == '/' && i+1 < n && runes[i+1] == '*':
			end := strings.Index(string(runes[i+2:]), "*/")
			if end < 0 {
				i = n
			} else {
				i += 2 + len([]rune(string(runes[i+2:])[:end])) + 2
			}

		case r == '\'':
			// A string literal; '' inside it is an escaped quote.
			i++
			for i < n {
				if runes[i] == '\'' {
					if i+1 < n && runes[i+1] == '\'' {
						i += 2
						continue
					}
					break
				}
				i++
			}
			i++
			toks = append(toks, token{kind: tokPunct, text: "'"})

		case r == '"' || r == '`':
			text, next := readQuoted(runes, i+1, r)
			toks = append(toks, token{kind: tokIdent, text: text, quoted: true})
			i = next

		case r == '[':
			if i+1 < n && runes[i+1] == '[' {
				// Grafana's old [[var]] template syntax.
				end := strings.Index(string(runes[i:]), "]]")
				if end < 0 {
					i = n
				} else {
					i += len([]rune(string(runes[i:])[:end])) + 2
				}
				toks = append(toks, token{kind: tokVar})
				continue
			}
			text, next := readQuoted(runes, i+1, ']')
			toks = append(toks, token{kind: tokIdent, text: text, quoted: true})
			i = next

		case r == '$':
			i++
			if i < n && runes[i] == '{' {
				for i < n && runes[i] != '}' {
					i++
				}
				i++
			} else {
				for i < n && isWordRune(runes[i]) {
					i++
				}
			}
			toks = append(toks, token{kind: tokVar})

		case isWordRune(r):
			start := i
			for i < n && isWordRune(runes[i]) {
				i++
			}
			toks = append(toks, token{kind: tokIdent, text: string(runes[start:i])})

		default:
			toks = append(toks, token{kind: tokPunct, text: string(r)})
			i++
		}
	}

	return toks
}

// readQuoted reads a quoted identifier whose opening quote is at
// runes[start-1] and returns its text and the index after the closing
// quote. A doubled closing quote is an escaped one.
func readQuoted(runes []rune, start int, closing rune) (string, int) {
	var b strings.Builder
	i := start
	for i < len(runes) {
		if runes[i] == closing {
			if i+1 < len(runes) && runes[i+1] == closing {
				b.WriteRune(closing)
				i += 2
				continue
			}
			return b.String(), i + 1
		}
		b.WriteRune(runes[i])
		i++
	}
	return b.String(), i
}

func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// sqlTableMRNs returns the MRNs of the tables a query reads through a data source of the given type, named the way the native plugin for that technology names them. host is the data source's address and becomes a hint, so Marmot picks the zone that owns that server. Data source types that do not run SQL yield nothing.
func sqlTableMRNs(datasourceType, database, host, sql string) []string {
	return tableMRNs(datasourceType, tableSource{database: database, host: host}, extractTables(sql))
}

// tableSource is what a data source contributes to naming the tables a query reads: its configured database (a BigQuery project), its default schema and its address.
type tableSource struct {
	database string
	schema   string
	host     string
}

// tableMRNs names the tables refs, read through a data source of the given type.
func tableMRNs(datasourceType string, ds tableSource, refs []tableRef) []string {
	src, ok := datasourceMap[datasourceType]
	if !ok {
		return nil
	}
	p := projectionFor(src.Technology)
	hint := ""
	if src.Port != "" {
		hint = hostFromURL(ds.host, src.Port)
	}

	var out []string
	seen := make(map[string]bool)
	for _, ref := range refs {
		if src.dottedQuotes && ref.Schema == "" && ref.Database == "" && strings.Contains(ref.Table, ".") {
			parts := strings.Split(ref.Table, ".")
			if len(parts) > 3 || slicesContainsEmpty(parts) {
				continue
			}
			ref = tableRef{Table: parts[len(parts)-1]}
			if len(parts) >= 2 {
				ref.Schema = parts[len(parts)-2]
			}
			if len(parts) == 3 {
				ref.Database = parts[0]
			}
		}
		db := ref.Database
		if db == "" {
			db = ds.database
		}
		schema := ref.Schema
		if schema == "" && ref.Database == "" {
			schema = ds.schema
		}
		path := src.tablePath(db, schema, ref.Table)
		if len(path) == 0 {
			continue
		}
		m := mrn.Asset(p.TableType, p.TableProvider, path...).WithHost(hint).String()
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

func slicesContainsEmpty(parts []string) bool {
	for _, p := range parts {
		if p == "" {
			return true
		}
	}
	return false
}

// hostFromURL reads the host:port of a data source URL, which Grafana stores as host:port or as a full URL. The default port fills in when it names none.
func hostFromURL(raw, defaultPort string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if i := strings.Index(raw, "://"); i >= 0 {
		raw = raw[i+3:]
	}
	if i := strings.IndexAny(raw, "/?"); i >= 0 {
		raw = raw[:i]
	}
	raw = strings.ToLower(raw)
	if h, p, err := net.SplitHostPort(raw); err == nil {
		return net.JoinHostPort(h, p)
	}
	if raw == "" || defaultPort == "" {
		return ""
	}
	return net.JoinHostPort(strings.Trim(raw, "[]"), defaultPort)
}

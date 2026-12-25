package mariadb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/go-sql-driver/mysql"
)

// reads is what a statement reads, as far as MariaDB says.
type reads struct {
	// names are the tables, views and sequences without their database, which the trace leaves out. The name that WITH gives to a query can be among them.
	names []string
	// given is set when the statement or a view of it names a query, and views when it reads a view.
	given, views bool
	// calls are the functions called, each part of a name by itself.
	calls []string
	// unsure is set when the trace does not show for certain what is read.
	unsure bool
}

// unknownVariable is MariaDB's error for a setting that a server does not have.
const unknownVariable = 1193

// preparedReads has MariaDB prepare a statement and reads the tables out of what the optimizer trace says of it. Preparing finds every table, opens views and checks columns, but runs no part of the statement, while EXPLAIN already runs subqueries and reads rows that MariaDB counts as constant.
func preparedReads(ctx context.Context, tx *sql.Tx, statement string) (reads, error) {
	if _, err := tx.ExecContext(ctx, `SET optimizer_trace = "enabled=on"`); err != nil {
		var refused *mysql.MySQLError
		if errors.As(err, &refused) && refused.Number == unknownVariable {
			return reads{unsure: true}, nil
		}
		return reads{}, fmt.Errorf("enabling optimizer trace: %w", err)
	}
	defer func() { _, _ = tx.ExecContext(ctx, `SET optimizer_trace = "enabled=off"`) }()

	prepared, err := tx.PrepareContext(ctx, statement)
	if err != nil {
		return reads{}, fmt.Errorf("planning statement: %w", err)
	}
	defer prepared.Close()

	var (
		query, trace    string
		missing, hidden int64
	)
	err = tx.QueryRowContext(ctx, "SELECT QUERY, TRACE, MISSING_BYTES_BEYOND_MAX_MEM_SIZE, INSUFFICIENT_PRIVILEGES FROM information_schema.OPTIMIZER_TRACE").Scan(&query, &trace, &missing, &hidden)
	if errors.Is(err, sql.ErrNoRows) {
		return reads{unsure: true}, nil
	}
	if err != nil {
		return reads{}, fmt.Errorf("reading optimizer trace: %w", err)
	}
	// Without a row of its own, the trace would be that of an earlier statement. MariaDB shows nothing of a view whose definition the account may not read
	if missing != 0 || hidden != 0 || query == "" || !strings.Contains(asShown(statement), strings.TrimSpace(query)) {
		return reads{unsure: true}, nil
	}
	return tracedReads(trace), nil
}

// asShown is a statement as the optimizer trace shows it, which writes characters beyond the Basic Multilingual Plane, such as emoji, each as four question marks. One in a string stays unsure, because MariaDB then shows no query in its trace.
func asShown(statement string) string {
	var out strings.Builder
	for _, r := range statement {
		if r > 0xFFFF {
			out.WriteString("????")
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

// tracedReads collects the tables of every query in a trace.
func tracedReads(trace string) reads {
	var parsed any
	if err := json.Unmarshal([]byte(trace), &parsed); err != nil {
		return reads{unsure: true}
	}
	r, queries := reads{}, 0
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if query, ok := v["expanded_query"].(string); ok {
				queries++
				names, calls, ok := queryTables(query)
				r.names, r.calls, r.unsure = append(r.names, names...), append(r.calls, calls...), r.unsure || !ok
			}
			r.given = r.given || v["derived"] != nil
			r.views = r.views || v["view"] != nil
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(parsed)
	slices.Sort(r.names)
	r.names = slices.Compact(r.names)
	r.unsure = r.unsure || queries == 0
	return r
}

type tokenKind int

const (
	word tokenKind = iota
	quoted
	other
)

type traceToken struct {
	text string
	kind tokenKind
}

func (t traceToken) name() bool { return t.kind == word || t.kind == quoted }

// is reports whether this is one of the words, or of the symbols. A name that is also a word of SQL stands in quotes.
func (t traceToken) is(words ...string) bool {
	return t.kind != quoted && slices.Contains(words, t.text)
}

var traceTokenPattern = regexp.MustCompile("^(?:`((?:[^`]|``)*)`|\"((?:[^\"]|\"\")*)\"|([\\p{L}\\p{Mn}\\p{N}_$]+)|'(?:[^'\\\\]|\\\\.)*'|(?s:/\\*.*?\\*/)|[^\\p{L}\\p{N}_$\\s`\"'])")

// traceTokens splits a query as the optimizer trace writes it, where a name stands in quotes only when it needs them and every string is escaped with a backslash.
func traceTokens(query string) ([]traceToken, bool) {
	var out []traceToken
	for {
		query = strings.TrimLeft(query, " \t\r\n")
		if query == "" {
			return out, true
		}
		m := traceTokenPattern.FindStringSubmatchIndex(query)
		if m == nil {
			return nil, false
		}
		text := query[:m[1]]
		switch {
		case m[2] >= 0:
			out = append(out, traceToken{strings.ReplaceAll(query[m[2]:m[3]], "``", "`"), quoted})
		case m[4] >= 0:
			out = append(out, traceToken{strings.ReplaceAll(query[m[4]:m[5]], `""`, `"`), quoted})
		case m[6] >= 0:
			out = append(out, traceToken{text, word})
		case strings.HasPrefix(text, "/*"):
		default:
			out = append(out, traceToken{text, other})
		}
		query = query[m[1]:]
	}
}

// endOfTables are the words that follow the tables of a query.
var endOfTables = []string{"where", "group", "having", "order", "limit", "offset", "fetch", "window", "union", "intersect", "except", "procedure"}

// joinWords stand before JOIN. A name that is one of them stands in quotes, or is an alias, which changes nothing.
var joinWords = []string{"left", "right", "outer", "inner", "cross", "semi", "anti", "natural"}

// queryTables reads the tables of a query out of the optimizer trace, and the functions it calls. It reports false when something else stands in a table's place or a word it does not know beside one, such as FOR SYSTEM_TIME.
func queryTables(query string) (names, calls []string, ok bool) {
	toks, ok := traceTokens(query)
	if !ok {
		return nil, nil, false
	}
	at := func(i int) traceToken {
		if i < 0 || i >= len(toks) {
			return traceToken{kind: other}
		}
		return toks[i]
	}

	// MariaDB writes an error here in place of a query it cannot show
	if first := slices.IndexFunc(toks, func(t traceToken) bool { return !t.is("(") }); first < 0 || !toks[first].is("select") {
		return nil, nil, false
	}

	// Each pair of brackets lists tables or not, and may need one next
	type brackets struct{ query, tables, next, ended, alias bool }
	open := []brackets{{}}
	for i := 0; i < len(toks); i++ {
		t, b := toks[i], &open[len(open)-1]
		if t.name() && at(i+1).is("(") {
			for j := i; at(j).name(); j -= 2 {
				calls = append(calls, strings.ToLower(at(j).text))
				if !at(j - 1).is(".") {
					break
				}
			}
		}
		switch {
		case t.is("("):
			inner := brackets{}
			if b.next {
				inner = brackets{query: true, tables: true, next: true}
				b.next = false
			}
			open = append(open, inner)
		case t.is(")"):
			if b.next || len(open) == 1 {
				return nil, nil, false
			}
			open = open[:len(open)-1]
		case t.is("select"):
			*b = brackets{query: true}
		case t.is("from") && b.query && !b.tables:
			b.tables, b.next = true, true
		case b.next && t.is("dual", "DUAL"):
			b.next = false
		case b.next && t.is("JSON_TABLE", "json_table") && at(i+1).is("("):
			b.next = false
		case b.next && t.name():
			if t.text == "" || at(i+1).is(".", "(") {
				return nil, nil, false
			}
			names = append(names, t.text)
			b.next = false
		case b.next:
			return nil, nil, false
		case b.ended && t.is("from", "join", "straight_join"):
			return nil, nil, false
		case !b.tables, t.is(joinWords...), t.is("on") && at(i+1).is("("):
		case t.is(",", "join", "straight_join"):
			b.next, b.alias = true, false
		case t.is(endOfTables...):
			b.tables, b.ended = false, true
		case t.is("PARTITION") && at(i+1).is("("):
		case t.is("USE", "IGNORE", "FORCE") && at(i+1).is("INDEX") && at(i+2).is("("):
			i++
		case t.name() && !b.alias && !t.is("FOR"):
			b.alias = true
		default:
			return nil, nil, false
		}
	}
	return names, calls, len(open) == 1 && !open[0].next
}

// place is where a name was found. definition is what a view is made of.
type place struct{ database, tableType, engine, definition string }

// ownRows are the engines whose tables hold the rows that are read from them. One of any other engine, such as MRG_MyISAM, FEDERATED, SPIDER or CONNECT, can give those of another table.
var ownRows = []string{"innodb", "myisam", "aria", "memory", "archive", "csv", "rocksdb", "columnstore"}

// placesOf looks a name up in every database the account can see.
func placesOf(ctx context.Context, tx *sql.Tx, name string) ([]place, error) {
	rows, err := tx.QueryContext(ctx, `SELECT t.TABLE_SCHEMA, t.TABLE_TYPE, COALESCE(t.ENGINE, ''), COALESCE(v.VIEW_DEFINITION, '')
		FROM information_schema.TABLES t LEFT JOIN information_schema.VIEWS v ON v.TABLE_SCHEMA = t.TABLE_SCHEMA AND v.TABLE_NAME = t.TABLE_NAME
		WHERE t.TABLE_NAME = ?`, name)
	if err != nil {
		return nil, fmt.Errorf("looking up a table: %w", err)
	}
	defer rows.Close()
	var out []place
	for rows.Next() {
		var p place
		if err := rows.Scan(&p.database, &p.tableType, &p.engine, &p.definition); err != nil {
			return nil, fmt.Errorf("looking up a table: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// resolve gives the MRNs of the tables among the names. The trace never says which database a table is in, so a name that another database has too is certain only when neither the statement nor a view it reads names that database. It reports false when one of the names is not certain.
func (r reads) resolve(cfg *Config, statement string, places map[string][]place) (mrns []string, sure bool) {
	own := func(p place) bool { return strings.EqualFold(p.database, cfg.QueryDatabase) }
	written, sure := strings.ToLower(statement), true
	for _, name := range r.names {
		for _, p := range places[name] {
			if own(p) && p.tableType == "VIEW" {
				sure = sure && r.views && p.definition != ""
				written += "\n" + strings.ToLower(p.definition)
			}
		}
	}
	for _, name := range r.names {
		found := false
		for _, p := range places[name] {
			if !own(p) {
				if strings.ContainsAny(p.database, "`\"") || strings.Contains(written, strings.ToLower(p.database)) {
					sure = false
				}
				continue
			}
			found = true
			assetType, _, _, ok := objectKind(p.tableType)
			if !ok {
				sure = false
				continue
			}
			sure = sure && (assetType == "View" || slices.Contains(ownRows, strings.ToLower(p.engine)))
			// The tables under a view are in the trace as well
			if id := assetMRN(cfg, assetType, cfg.QueryDatabase, name); assetType != "View" && !slices.Contains(mrns, id) {
				mrns = append(mrns, id)
			}
		}
		// Any other name is one that WITH gave to a query
		sure = sure && (found || r.given)
	}
	return mrns, sure
}

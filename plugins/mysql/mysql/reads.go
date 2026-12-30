package mysql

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

// tableRef is a table as MySQL writes it, without its database when that is the one of the connection.
type tableRef struct {
	db    string
	table string
}

// preparedReads has MySQL prepare a statement and reads the tables out of what the optimizer trace says of it. Preparing finds every table, opens views and checks columns, but runs no part of the statement, while EXPLAIN already runs the subqueries that MySQL counts as constant. sure is false when the trace does not show for certain what is read.
func preparedReads(ctx context.Context, tx *sql.Tx, statement string) (refs map[tableRef]bool, sure bool, err error) {
	if _, err := tx.ExecContext(ctx, `SET optimizer_trace = "enabled=on"`); err != nil {
		return nil, false, fmt.Errorf("enabling optimizer trace: %w", err)
	}
	defer func() { _, _ = tx.ExecContext(ctx, `SET optimizer_trace = "enabled=off"`) }()

	refs, sure, err = traceOf(ctx, tx, statement)
	var refused *mysql.MySQLError
	if shown := asShown(statement); errors.As(err, &refused) && refused.Number == cannotConvert && shown != statement {
		// MySQL took the statement, and allows such characters only in strings and comments, so the same tables are read without them
		return traceOf(ctx, tx, shown)
	}
	return refs, sure, err
}

// cannotConvert is the number of MySQL's error for a character that a column's character set lacks. From 26.10 on it is the answer to reading the trace of a statement with an emoji.
const cannotConvert = 3854

// traceOf has MySQL prepare a statement and reads the trace of that.
func traceOf(ctx context.Context, tx *sql.Tx, statement string) (refs map[tableRef]bool, sure bool, err error) {
	prepared, err := tx.PrepareContext(ctx, statement)
	if err != nil {
		return nil, false, fmt.Errorf("planning statement: %w", err)
	}
	defer prepared.Close()

	var (
		query, trace    string
		missing, hidden int64
	)
	err = tx.QueryRowContext(ctx, "SELECT QUERY, TRACE, MISSING_BYTES_BEYOND_MAX_MEM_SIZE, INSUFFICIENT_PRIVILEGES FROM information_schema.OPTIMIZER_TRACE").Scan(&query, &trace, &missing, &hidden)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("reading optimizer trace: %w", err)
	}
	// Without a row of its own, the trace would be that of an earlier statement. MySQL shows nothing of a view whose definition the account may not read
	if missing != 0 || hidden != 0 || !strings.Contains(asShown(statement), strings.TrimSpace(query)) {
		return nil, false, nil
	}
	refs, sure = tracedReads(trace)
	return refs, sure, nil
}

// asShown is a statement as the optimizer trace shows it, which writes characters beyond the Basic Multilingual Plane, such as emoji, each as one question mark.
func asShown(statement string) string {
	var out strings.Builder
	for _, r := range statement {
		if r > 0xFFFF {
			out.WriteString("?")
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

// tracedReads collects the tables of every query in a trace. The names MySQL gives to a query, by WITH or as an alias, are marked in derived rather than left out, because a table can have the same one.
func tracedReads(trace string) (refs map[tableRef]bool, sure bool) {
	var parsed any
	if err := json.Unmarshal([]byte(trace), &parsed); err != nil {
		return nil, false
	}
	refs = map[tableRef]bool{}
	derived, queries := map[string]bool{}, 0
	sure = true
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if query, ok := v["expanded_query"].(string); ok {
				queries++
				found, ok := queryTables(query)
				sure = sure && ok
				for _, ref := range found {
					refs[ref] = refs[ref] || false
				}
			}
			if d, ok := v["derived"].(map[string]any); ok {
				name, _ := d["table"].(string)
				if toks, ok := traceTokens(name); ok && len(toks) > 0 && toks[0].name {
					derived[toks[0].text] = true
				}
			}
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
	for ref := range refs {
		refs[ref] = ref.db == "" && derived[ref.table]
	}
	return refs, sure && queries > 0
}

// traceToken is a name in quotes, or a word, a number, a string or a symbol.
type traceToken struct {
	text string
	name bool
}

var traceTokenPattern = regexp.MustCompile("^(?:`((?:[^`]|``)*)`|\"((?:[^\"]|\"\")*)\"|'(?:[^'\\\\]|\\\\.)*'|(?s:/\\*.*?\\*/)|<[a-z ]+>|[^\\s`\"'(),.;/<]+|[(),.;/<])")

// traceTokens splits a query as the optimizer trace writes it, where every name of a table, a column or a stored function is in quotes and every string is escaped with a backslash.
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
			out = append(out, traceToken{strings.ReplaceAll(query[m[2]:m[3]], "``", "`"), true})
		case m[4] >= 0:
			out = append(out, traceToken{strings.ReplaceAll(query[m[4]:m[5]], `""`, `"`), true})
		case strings.HasPrefix(text, "/*"):
		default:
			out = append(out, traceToken{strings.ToLower(text), false})
		}
		query = query[m[1]:]
	}
}

// endOfTables are the words that follow the tables of a query.
var endOfTables = []string{"where", "group", "having", "order", "limit", "window", "union", "intersect", "except", "qualify"}

// joinWords stand before JOIN.
var joinWords = []string{"left", "right", "outer", "inner", "cross", "semi", "anti", "natural"}

// hint is how many words stand between a table and the brackets of what is said of it, as in USE INDEX FOR ORDER BY (k), or 0 when nothing is.
func hint(is func(i int, words ...string) bool, i int) int {
	n := 0
	switch {
	case is(i, "partition"):
		n = 1
	case is(i, "use", "ignore", "force") && is(i+1, "index", "key"):
		n = 2
		switch {
		case is(i+2, "for") && is(i+3, "join"):
			n = 4
		case is(i+2, "for") && is(i+3, "order", "group") && is(i+4, "by"):
			n = 5
		}
	}
	if !is(i+n, "(") {
		return 0
	}
	return n
}

// queryTables reads the tables of a query out of the optimizer trace. It reports false when something else stands in a table's place, when a word it does not know stands beside one, or when a stored function is called, which can read tables of its own.
func queryTables(query string) ([]tableRef, bool) {
	toks, ok := traceTokens(query)
	if !ok {
		return nil, false
	}
	at := func(i int) traceToken {
		if i < 0 || i >= len(toks) {
			return traceToken{}
		}
		return toks[i]
	}
	symbol := func(i int, words ...string) bool { return !at(i).name && slices.Contains(words, at(i).text) }

	// Each pair of brackets lists tables or not, and may need one next
	type brackets struct{ query, tables, next, ended bool }
	var out []tableRef
	open := []brackets{{}}
	for i := 0; i < len(toks); i++ {
		t, b := toks[i], &open[len(open)-1]
		if t.name && symbol(i+1, "(") && !symbol(i-1, "index") && !b.next {
			return nil, false
		}
		switch {
		case symbol(i, "("):
			inner := brackets{}
			if b.next {
				inner = brackets{query: true, tables: true, next: true}
				b.next = false
			}
			open = append(open, inner)
		case symbol(i, ")"):
			if b.next || len(open) == 1 {
				return nil, false
			}
			open = open[:len(open)-1]
		case symbol(i, "select"):
			*b = brackets{query: true}
		case symbol(i, "from") && b.query && !b.tables:
			b.tables, b.next = true, true
		case b.next && symbol(i, "lateral"):
		case b.next && (symbol(i, "dual") || symbol(i, "<constant table>")):
			b.next = false
		case b.next && symbol(i, "json_table") && symbol(i+1, "("):
			b.next = false
		case b.next && t.name:
			ref := tableRef{table: t.text}
			if symbol(i+1, ".") && at(i+2).name {
				ref = tableRef{db: t.text, table: at(i + 2).text}
				i += 2
			}
			if ref.table == "" || symbol(i+1, ".") || symbol(i+1, "(") {
				return nil, false
			}
			out = append(out, ref)
			b.next = false
		case b.next:
			return nil, false
		case b.ended && symbol(i, "from", "join", "straight_join"):
			return nil, false
		case !b.tables, t.name, symbol(i, joinWords...), symbol(i, "on") && symbol(i+1, "("):
		case symbol(i, ",", "join", "straight_join"):
			b.next = true
		case symbol(i, endOfTables...):
			b.tables, b.ended = false, true
		case hint(symbol, i) > 0:
			i += hint(symbol, i) - 1
		default:
			return nil, false
		}
	}
	return out, len(open) == 1 && !open[0].next
}

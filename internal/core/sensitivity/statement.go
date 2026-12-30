package sensitivity

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// selectStar finds a query that selects every column: SELECT *, SELECT t.*, or *, among other columns.
	selectStar = regexp.MustCompile(`(?i)(\bselect\s+(distinct\s+)?|,\s*)([a-z0-9_"\x60]+\.)?\*`)
	identifier = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	plainName  = regexp.MustCompile(`^[A-Za-z0-9_.]+$`)
	// sqlToken reads a comment, two slashes, a string, a quoted name, a name, a number with what runs into it or a single character, in that order.
	sqlToken = regexp.MustCompile("(?s)--[^\\n]*|/\\*.*?\\*/|//|'(?:[^']|'')*'|\"[^\"]*\"|`[^`]*`|[\\p{L}_][\\p{L}\\p{M}\\p{N}_$]*|\\d[\\p{L}\\p{M}\\p{N}_$]*|\\S")
	// plainNumber is a number that no word runs into.
	plainNumber = regexp.MustCompile(`(?i)^(?:\d+(?:_\d+)*(?:e\d*)?|0x[0-9a-f]+)$`)
	// hard is what cannot be followed: a backslash before a quote, dollar quotes, Unicode escapes in a name, columns by number ($1) and # (a comment in some dialects and an operator in others).
	hard = regexp.MustCompile(`(?i)\\['"]|\$\w*\$|\bu&['"]|\$\d|#`)
	// unlikeComment is a comment that some dialects end elsewhere, run or take for two minus signs, or a hint that holds a quote or another comment.
	unlikeComment = regexp.MustCompile("(?s)^--[^\\s]|^--.*\\r.|^--.*\\\\\r?$|^/\\*M?!|^/\\*.*/\\*|^/\\*\\+.*['\"`\\-/#\\\\].*\\*/$")
	// quoteInBrackets is a quote mark in a name between brackets, and threeQuotes may begin a string that only three end.
	quoteInBrackets = regexp.MustCompile("\\[[^\\]]*['\"`]")
	threeQuotes     = regexp.MustCompile(`'''|"""`)
)

// selectedColumns is which of a table's columns a query read: every one for a SELECT * or when all is set, otherwise each whose name the statement or the result's columns mention. A nested field is read when any part of its name is mentioned, since reading a parent reads it too.
func selectedColumns(cols []Column, statement string, resultColumns []string, all bool) []Column {
	if all || selectStar.MatchString(statement) {
		return cols
	}
	named := map[string]bool{}
	for _, id := range identifier.FindAllString(statement+" "+folded(statement), -1) {
		named[strings.ToLower(id)] = true
	}
	for _, c := range resultColumns {
		named[strings.ToLower(c)] = true
	}
	lower := strings.ToLower(statement)
	var out []Column
	for _, c := range cols {
		name := strings.ToLower(c.Name)
		if named[name] || slices.ContainsFunc(strings.Split(name, "."), func(part string) bool { return named[strings.TrimSuffix(part, "[]")] }) ||
			(!plainName.MatchString(name) && strings.Contains(lower, name)) {
			out = append(out, c)
		}
	}
	return out
}

// sqlTokens splits a statement into lower case tokens, without brackets around names and without comments, but for the start of one that not every dialect reads alike. A quoted name comes without its quotes, one token for each part, and a string as ”.
func sqlTokens(statement string) []string {
	var out []string
	for _, t := range sqlToken.FindAllString(statement, -1) {
		switch {
		case unlikeComment.MatchString(t):
			out = append(out, t[:2])
		case strings.HasPrefix(t, "--"), strings.HasPrefix(t, "/*"), t == "[", t == "]":
		case len(t) > 1 && t[0] == '\'':
			out = append(out, "''")
		case len(t) > 1 && (t[0] == '"' || t[0] == '`'):
			for i, part := range strings.Split(folded(t[1:len(t)-1]), ".") {
				if i > 0 {
					out = append(out, ".")
				}
				out = append(out, part)
			}
		default:
			out = append(out, folded(t))
		}
	}
	return out
}

// folded is a text in lower case, with the letters outside ASCII that some dialects take for one inside it.
func folded(text string) string { return strings.ToLower(strings.ToUpper(text)) }

// oddTokens reports whether a statement holds, outside strings and quoted names, what dialects divide into words differently: a word that runs into a number (2.5E3FROM) or \N, or a blank or sign outside ASCII.
func oddTokens(statement string) bool {
	return slices.ContainsFunc(sqlToken.FindAllString(statement, -1), func(t string) bool {
		c, _ := utf8.DecodeRuneInString(t)
		switch {
		case c >= '0' && c <= '9':
			return !plainNumber.MatchString(t)
		case c > unicode.MaxASCII:
			return !unicode.IsLetter(c)
		}
		return t == `\` || c < ' '
	})
}

// notAlias are words that may follow a table's name in FROM and are not its alias.
var notAlias = strings.Fields("where join inner left right full outer cross natural semi anti asof on using group order having limit offset fetch union intersect except minus window qualify for tablesample sample lateral set as with when final prewhere pivot unpivot select from returning into option use force ignore partition")

// clause is where in a query a token stands.
type clause int

const (
	noClause clause = iota
	inSelect
	inFrom
	afterFrom
)

// readsWhole reports whether a query may have read every column of a table without saying so: it uses the table or its alias as a value (SELECT o FROM orders o, to_jsonb(o)), renames its columns (orders AS o(a, b)), selects * in a way selectStar does not see, or cannot be followed, as when it is not SQL or reaches the table through a view. Where it cannot tell it says yes.
func readsWhole(statement string, table Asset) bool {
	names := tableNames(table)
	for i, n := range names {
		names[i] = folded(n)
	}
	toks := sqlTokens(statement)
	// A quote on its own was never closed, so what follows it may have been read wrongly
	unclosed := slices.ContainsFunc(toks, func(t string) bool { return t == "'" || t == `"` || t == "`" })
	unlike := slices.ContainsFunc(toks, func(t string) bool { return t == "--" || t == "/*" || t == "//" && !slashesDivide([]Asset{table}) })
	switch providerOf(table.MRN) {
	case "sql-server", "sqlite":
		unlike = unlike || quoteInBrackets.MatchString(statement)
	case "bigquery", "spanner":
		unlike = unlike || threeQuotes.MatchString(statement)
	}
	if unclosed || unlike || oddTokens(statement) || hard.MatchString(statement) || readsByText(statement) != "" || !slices.Contains(toks, "select") {
		return true
	}
	at := func(i int) string {
		if i < 0 || i >= len(toks) {
			return ""
		}
		return toks[i]
	}
	from, defined := make([]bool, len(toks)), make([]bool, len(toks))
	aliases := slices.Clone(names)
	found := false
	depth := []clause{noClause}
	for i, t := range toks {
		cur := &depth[len(depth)-1]
		switch t {
		case "(":
			inner := noClause
			if *cur == inFrom && slices.Contains([]string{"from", "join", ",", "("}, at(i-1)) {
				inner = inFrom
			}
			depth = append(depth, inner)
			continue
		case ")":
			if len(depth) > 1 {
				depth = depth[:len(depth)-1]
			}
			continue
		case "select":
			*cur = inSelect
		case "from":
			// Not the FROM of IS DISTINCT FROM
			if *cur == inSelect && at(i-1) != "distinct" {
				*cur = inFrom
			}
		case "join":
			if *cur == afterFrom {
				*cur = inFrom
			}
		case "where", "group", "order", "having", "limit", "on", "using", "window", "qualify", "offset", "fetch":
			if *cur == inFrom {
				*cur = afterFrom
			}
		case ";":
			*cur = noClause
		case "union", "intersect", "except", "minus":
			if *cur != inSelect {
				*cur = noClause
			}
		}
		from[i] = *cur == inFrom
		if !from[i] || !slices.Contains(names, t) || at(i+1) == "." {
			continue
		}
		found = true
		next := i + 1
		if at(next) == "as" {
			next++
		}
		if alias := at(next); identifier.MatchString(alias) && !slices.Contains(notAlias, alias) {
			if at(next+1) == "(" {
				return true
			}
			aliases = append(aliases, alias)
			defined[next] = true
		}
	}
	if !found {
		return true
	}
	for i, t := range toks {
		prev, next := at(i-1), at(i+1)
		if t == "*" {
			// Not count(*) or a multiplication; another function's * is every column, as in object_construct(*)
			if (prev == "(" && at(i-2) != "count") || prev != "(" && slices.Contains([]string{"", ",", ")", ";", "from", "except", "exclude", "replace", "into", "union"}, next) {
				return true
			}
			continue
		}
		if from[i] || defined[i] || !slices.Contains(aliases, t) {
			continue
		}
		// A column of it, a column that shares its name, a name given to something else, and WITH orders AS (
		if next == "." || prev == "." || prev == "as" || (next == "as" && slices.Contains([]string{"(", "materialized", "not"}, at(i+2))) {
			continue
		}
		return true
	}
	return false
}

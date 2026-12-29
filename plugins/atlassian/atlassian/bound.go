package atlassian

import (
	"errors"
	"fmt"
	"strings"
)

// errUnbounded refuses a JQL or CQL query the plugin cannot confine to the allowed projects or spaces.
var errUnbounded = errors.New("cannot be confined to the allowed projects or spaces")

// boundQuery confines a caller's JQL or CQL to scope, a clause such as project in ("ENG"), by putting the caller's condition in parentheses after it: scope AND (condition) ORDER BY .... It refuses a query with a backslash outside quotes, one whose quotes or parentheses do not balance, since only a balanced condition stays inside its parentheses, and a query with more than one ORDER BY. Neither language has comments or statement separators, so a balanced condition can only narrow the scope.
func boundQuery(scope, query, defaultOrder string) (string, error) {
	query = strings.TrimSpace(query)
	depth := 0
	var quote byte
	orderAt := -1
	for i := 0; i < len(query); i++ {
		ch := query[i]
		if quote != 0 {
			switch ch {
			case '\\':
				i++
			case quote:
				quote = 0
			}
			continue
		}
		switch ch {
		// Outside quotes a backslash escapes what follows it, a quote too, so the quotes counted here might not be those Atlassian counts.
		case '\\':
			return "", fmt.Errorf("the query has a backslash outside quotes, so it %w", errUnbounded)
		case '"', '\'':
			quote = ch
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return "", fmt.Errorf("the query closes a parenthesis it never opened, so it %w", errUnbounded)
			}
		default:
			if depth == 0 && isOrderBy(query, i) {
				if orderAt >= 0 {
					return "", fmt.Errorf("the query has two ORDER BY clauses, so it %w", errUnbounded)
				}
				orderAt = i
			}
		}
	}
	if quote != 0 {
		return "", fmt.Errorf("the query leaves a quote open, so it %w", errUnbounded)
	}
	if depth != 0 {
		return "", fmt.Errorf("the query leaves a parenthesis open, so it %w", errUnbounded)
	}
	where, order := query, ""
	if orderAt >= 0 {
		where, order = strings.TrimSpace(query[:orderAt]), strings.TrimSpace(query[orderAt:])
	}
	out := scope
	if where != "" {
		out += " AND (" + where + ")"
	}
	if order == "" {
		order = defaultOrder
	}
	if order != "" {
		out += " " + order
	}
	return out, nil
}

// isOrderBy reports whether the words ORDER BY, in any case, start at i outside a word.
func isOrderBy(s string, i int) bool {
	if i > 0 && isWordByte(s[i-1]) {
		return false
	}
	if len(s) < i+5 || !strings.EqualFold(s[i:i+5], "order") {
		return false
	}
	j := i + 5
	k := j
	for k < len(s) && (s[k] == ' ' || s[k] == '\t' || s[k] == '\n') {
		k++
	}
	if k == j || len(s) < k+2 || !strings.EqualFold(s[k:k+2], "by") {
		return false
	}
	return len(s) == k+2 || !isWordByte(s[k+2])
}

func isWordByte(b byte) bool {
	return b == '_' || b == '.' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// quoteList renders values as a quoted, comma-separated list for JQL or CQL.
func quoteList(values []string) string {
	q := make([]string, len(values))
	for i, v := range values {
		q[i] = quoteValue(v)
	}
	return strings.Join(q, ", ")
}

// quoteValue quotes one JQL or CQL string, escaping backslashes and double quotes.
func quoteValue(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
}

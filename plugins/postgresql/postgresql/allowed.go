package postgresql

import (
	"regexp"
	"slices"
	"strings"
)

// checkToken is one part of a constraint as pg_get_constraintdef writes it: a string, a cast, a number, a name or a sign.
var checkToken = regexp.MustCompile(`'(?:[^']|'')*'|::(?:"[^"]*"|[a-z_]+)(?: varying)?(?:\[\])?|-?[0-9]+(?:\.[0-9]+)?|"(?:[^"]|"")*"|[A-Za-z_][A-Za-z0-9_$]*|\S`)

// wholeValue is a whole number as PostgreSQL gives it.
var wholeValue = regexp.MustCompile(`^(?:0|-?[1-9][0-9]*)$`)

// plainCasts are the types a value may be written as without being another value there.
var plainCasts = []string{"::text", "::character varying", "::bpchar", "::character", "::integer", "::smallint", "::bigint"}

// checkedValues reads the values a CHECK constraint of one column allows, or none when it says anything else than that the column is one of a list. A list with NULL in it allows every value.
func checkedValues(definition, column string) []string {
	quoted := `"` + strings.ReplaceAll(column, `"`, `""`) + `"`
	var parts []string
	var blank, whole bool
	for _, t := range checkToken.FindAllString(definition, -1) {
		if t == "(" || t == ")" {
			continue
		}
		if strings.HasPrefix(t, "::") {
			if !slices.Contains(plainCasts, strings.TrimSuffix(t, "[]")) {
				return nil
			}
			// Read as a number 1.2 is 1 and '01' is as well, so the column itself may only be seen as text
			if last := len(parts) - 1; last >= 0 && (parts[last] == column || parts[last] == quoted) && t != "::text" && t != "::character varying" {
				return nil
			}
			blank = blank || strings.HasPrefix(t, "::bpchar") || strings.HasPrefix(t, "::character") && !strings.HasPrefix(t, "::character varying")
			whole = whole || strings.Contains(t, "int")
			continue
		}
		parts = append(parts, t)
	}
	take := func(want ...string) bool {
		if len(parts) < len(want) || !slices.Equal(parts[:len(want)], want) {
			return false
		}
		parts = parts[len(want):]
		return true
	}
	var out []string
	value := func() bool {
		if len(parts) == 0 {
			return false
		}
		v := parts[0]
		if v[0] == '\'' {
			v = strings.ReplaceAll(v[1:len(v)-1], "''", "'")
		} else if v[0] != '-' && (v[0] < '0' || v[0] > '9') || v == "-" {
			return false
		}
		parts = parts[1:]
		out = append(out, v)
		return true
	}
	named := func() bool {
		return take(column) || take(quoted)
	}
	if !take("CHECK") {
		return nil
	}
	for {
		if !named() || !take("=") {
			return nil
		}
		if take("ANY", "ARRAY", "[") {
			for {
				if !value() {
					return nil
				}
				if !take(",") {
					break
				}
			}
			if !take("]") {
				return nil
			}
		} else if !value() {
			return nil
		}
		if !take("OR") {
			break
		}
	}
	// A cast that takes the blanks off a value or rounds it makes it another
	if len(parts) > 0 || slices.ContainsFunc(out, func(v string) bool {
		return blank && strings.HasSuffix(v, " ") || whole && !wholeValue.MatchString(v)
	}) {
		return nil
	}
	return out
}

// maxAllowed is the most values a list has, past which the column is no category.
const maxAllowed = 100

// allowedValues are the values a column may hold as its type and constraints declare them, or none when they do not. Of several lists the shortest holds, since a value has to be in each.
func allowedValues(column string, labels, checks []string) []string {
	out := labels
	for _, c := range checks {
		if v := checkedValues(c, column); len(v) > 0 && (len(out) == 0 || len(v) < len(out)) {
			out = v
		}
	}
	if len(out) > maxAllowed {
		return nil
	}
	return out
}

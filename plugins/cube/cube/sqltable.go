package cube

import (
	"strings"
	"unicode"
)

// cubeAliases are the names Cube gives a cube in the SQL it generates: the cube's name, and the name in snake case, which is what Cube uses for a camel-case cube name such as LineItems.
func cubeAliases(name string) []string {
	aliases := []string{strings.ToLower(name)}
	var b strings.Builder
	for i, r := range name {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	if s := b.String(); s != aliases[0] {
		aliases = append(aliases, s)
	}
	return aliases
}

// tableForCube finds the table a cube reads in SQL Cube generated for it: the name after FROM or JOIN that carries the cube's alias. A cube defined by a subquery is mapped only when the subquery is a plain SELECT * FROM one table; anything else is not a table and gives false.
func tableForCube(sql, cube string) (string, bool) {
	aliases := cubeAliases(cube)
	s := sql
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == '\'':
			// Skip string literals, so a FROM inside one is never read.
			i = skipQuoted(s, i, '\'')
			continue
		case isWordStart(s, i) && (hasKeyword(s, i, "FROM") || hasKeyword(s, i, "JOIN")):
			j := skipSpace(s, i+4)
			ref, end, ok := readSource(s, j)
			if ok {
				k := skipSpace(s, end)
				if hasKeyword(s, k, "AS") {
					k = skipSpace(s, k+2)
				}
				alias, _, aok := readIdent(s, k)
				if aok && containsFold(aliases, alias) {
					if strings.HasPrefix(ref, "(") {
						return plainSubqueryTable(ref)
					}
					return ref, true
				}
			}
			i += 4
			continue
		}
		i++
	}
	return "", false
}

// plainSubqueryTable returns the table of "(SELECT * FROM table)", the one subquery that is just a table.
func plainSubqueryTable(sub string) (string, bool) {
	inner := strings.TrimSpace(sub[1 : len(sub)-1])
	fields := strings.Fields(inner)
	if len(fields) != 4 || !strings.EqualFold(fields[0], "SELECT") || fields[1] != "*" || !strings.EqualFold(fields[2], "FROM") {
		return "", false
	}
	ref, end, ok := readSource(fields[3], 0)
	if !ok || end != len(fields[3]) || strings.HasPrefix(ref, "(") {
		return "", false
	}
	return ref, true
}

// readSource reads what follows FROM or JOIN: a balanced parenthesised subquery, or a dotted name whose levels may be quoted.
func readSource(s string, i int) (string, int, bool) {
	if i >= len(s) {
		return "", i, false
	}
	if s[i] == '(' {
		depth := 0
		for j := i; j < len(s); j++ {
			switch s[j] {
			case '\'':
				j = skipQuoted(s, j, '\'') - 1
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					return s[i : j+1], j + 1, true
				}
			}
		}
		return "", i, false
	}
	start := i
	for {
		_, end, ok := readIdent(s, i)
		if !ok {
			return "", start, false
		}
		i = end
		if i < len(s) && s[i] == '.' {
			i++
			continue
		}
		return s[start:i], i, true
	}
}

// readIdent reads one identifier, bare or quoted with "", “ or [], and returns it unquoted.
func readIdent(s string, i int) (string, int, bool) {
	if i >= len(s) {
		return "", i, false
	}
	switch s[i] {
	case '"', '`':
		end := skipQuoted(s, i, s[i])
		if end > len(s) || end-i < 3 {
			return "", i, false
		}
		return s[i+1 : end-1], end, true
	case '[':
		j := strings.IndexByte(s[i:], ']')
		if j < 2 {
			return "", i, false
		}
		return s[i+1 : i+j], i + j + 1, true
	}
	j := i
	for j < len(s) && (s[j] == '_' || s[j] == '$' || s[j] == '-' || isAlnum(s[j])) {
		j++
	}
	if j == i {
		return "", i, false
	}
	return s[i:j], j, true
}

// skipQuoted returns the index just past the quoted run starting at i, treating a doubled quote as an escaped one; len(s)+1 when it never closes.
func skipQuoted(s string, i int, q byte) int {
	for j := i + 1; j < len(s); j++ {
		if s[j] == q {
			if j+1 < len(s) && s[j+1] == q {
				j++
				continue
			}
			return j + 1
		}
	}
	return len(s) + 1
}

func skipSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	return i
}

func hasKeyword(s string, i int, kw string) bool {
	if i+len(kw) > len(s) || !strings.EqualFold(s[i:i+len(kw)], kw) {
		return false
	}
	return i+len(kw) == len(s) || !isAlnum(s[i+len(kw)]) && s[i+len(kw)] != '_'
}

func isWordStart(s string, i int) bool {
	return i == 0 || !isAlnum(s[i-1]) && s[i-1] != '_' && s[i-1] != '"' && s[i-1] != '`'
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

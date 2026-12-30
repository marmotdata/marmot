package joinfinder

import "strings"

type kind int

const (
	other kind = iota
	number
	text
	id
)

// kindOf sorts the types keys have. Dates, fractions and flags are none, since a calendar holds every date.
func kindOf(typ string) kind {
	t := strings.ToLower(typ)
	t, _, _ = strings.Cut(t, "(")
	switch strings.TrimSpace(t) {
	case "integer", "int", "bigint", "smallint", "int2", "int4", "int8", "int64", "int32", "serial", "bigserial", "mediumint", "tinyint", "hugeint", "ubigint", "uinteger", "uint32", "uint64":
		return number
	case "numeric", "decimal", "number":
		if _, scale, ok := strings.Cut(typ, ","); !ok || strings.TrimRight(strings.TrimSpace(scale), ") ") == "0" {
			return number
		}
	case "text", "varchar", "character varying", "char", "character", "bpchar", "string", "nvarchar", "nchar", "fixedstring", "citext":
		return text
	case "uuid":
		return id
	}
	return other
}

// comparable reports whether values of two types may be the same thing: a number or an identifier may also be kept as text.
func comparable(a, b kind) bool {
	return a != other && b != other && (a == b || a == text || b == text)
}

func typeOf(t *Table, column string) kind {
	for _, c := range t.Columns {
		if c.Name == column {
			return kindOf(c.Type)
		}
	}
	return other
}

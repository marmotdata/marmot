package asset

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValuesOfTypeAreAllOrNone(t *testing.T) {
	for kind, want := range map[string][]string{
		`enum('a','b')`:                            {"a", "b"},
		`ENUM('a', 'b')`:                           {"a", "b"},
		`enum('')`:                                 {""},
		`enum('','a')`:                             {"", "a"},
		`enum('a','')`:                             {"a", ""},
		`enum('''')`:                               {"'"},
		`enum('''','''''','a''')`:                  {"'", "''", "a'"},
		`enum('a'',''b','c')`:                      {"a','b", "c"},
		`enum('a,b','c)','(d','e = 1')`:            {"a,b", "c)", "(d", "e = 1"},
		`enum('a"b','enum(','ü☃')`:                 {`a"b`, "enum(", "ü☃"},
		"enum('a\nb','c')":                         {"a\nb", "c"},
		`Enum8('a' = 1, 'b' = -2)`:                 {"a", "b"},
		`Enum16('a = 1' = 300, '' = 0)`:            {"a = 1", ""},
		`Nullable(Enum8('a' = 1))`:                 {"a"},
		`LowCardinality(Nullable(Enum8('a' = 1)))`: {"a"},
		`enum('a\\b','c')`:                         nil,
		`Enum8('a\'b' = 1, 'c' = 2)`:               nil,
		`ENUM('a\', 'b')`:                          nil,
		`ENUM('a\', 'b\', 'c')`:                    nil,
		`ENUM('a', 'b')[]`:                         nil,
		`ENUM('a', 'b')[3]`:                        nil,
		`Array(Enum8('a' = 1))`:                    nil,
		`Array(Nullable(Enum8('a' = 1)))`:          nil,
		`Map(Enum8('a' = 1), String)`:              nil,
		`Tuple(Enum8('a' = 1), Enum8('b' = 1))`:    nil,
		`Nullable(Enum8('a' = 1)), String`:         nil,
		`STRUCT(a ENUM('a', 'b'))`:                 nil,
		`set('a','b')`:                             nil,
		`enum()`:                                   nil,
		`enum('a','b',...)`:                        nil,
		`enum('a','b','c`:                          nil,
		`enum('a', 'b', … )`:                       nil,
		`enum('a', NULL)`:                          nil,
		`enumeration('a')`:                         nil,
		`mood_enum('a')`:                           nil,
		`varchar('a')`:                             nil,
		`enum<string>`:                             nil,
		`USER-DEFINED`:                             nil,
	} {
		assert.Equal(t, want, valuesOfType(kind), kind)
	}
}

// A plugin or an API may send numbers. A list with a part of them left out is wrong, so there should be all of them or no list.
func TestAllowedValuesThatAreNotTextAreNotDropped(t *testing.T) {
	for raw, bad := range map[string][]string{
		`["a", 1]`:     {"a"},
		`["a", null]`:  {"a"},
		`["a", ["b"]]`: {"a"},
	} {
		c := Columns(map[string]string{"columns": `[{"column_name":"x","data_type":"text","allowed_values":` + raw + `}]`})
		assert.NotEqual(t, bad, c[0].Values, raw)
	}
}

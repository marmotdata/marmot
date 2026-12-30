package asset

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTypeAlone(t *testing.T) {
	for kind, want := range map[string]string{
		"integer":                                         "integer",
		"numeric(10,2)":                                   "numeric(10,2)",
		"timestamp with time zone":                        "timestamp with time zone",
		"enum('a','b')":                                   "enum",
		"ENUM ( 'a (b)', 'it''s', 'x\\'y' )":              "ENUM",
		"set('a','b')":                                    "set",
		`enum("a","b (c)")`:                               "enum",
		"enum(a, b)":                                      "enum",
		"Enum8('CANARY' = 1, 'B' = -2)":                   "Enum8",
		"LowCardinality(Nullable(Enum16('a' = 1)))":       "LowCardinality(Nullable(Enum16))",
		"Array(Enum8('a' = 1))":                           "Array(Enum8)",
		"Tuple(kind Enum8('a' = 1, 'b' = 2), size UInt8)": "Tuple(kind Enum8, size UInt8)",
		"Map(Enum8('a' = 1), String)":                     "Map(Enum8, String)",
		"DateTime('UTC')":                                 "DateTime",
		"DateTime64(3, 'UTC')":                            "DateTime64(3)",
		"enum('a','bcd":                                   "enum",
		`ENUM('a\\', 'secret (x)')`:                       "ENUM",
		"enum(a (b), c)":                                  "enum",
		"enum<a, b>":                                      "enum",
		"array<string>":                                   "array<string>",
		"set<text>":                                       "set<text>",
		"struct<set:string,x:int>":                        "struct<set:string,x:int>",
		"enum Kind { A = 1; }":                            "enum",
		"kind: {enum: [a]}":                               "kind: {enum",
		"integer[]":                                       "integer[]",
		"enum('a',":                                       "enum",
	} {
		assert.Equal(t, want, TypeAlone(kind), kind)
	}
}

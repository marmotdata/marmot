package asset

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestWithoutListedValues(t *testing.T) {
	for text, want := range map[string]string{
		// As ClickHouse gives create_table_query
		"CREATE TABLE lab.results (`id` UInt64, `outcome` Enum8('positive' = 1, 'it\\'s (b), c' = -2) DEFAULT 'positive' COMMENT 'How it went', `site` LowCardinality(Nullable(Enum16('north' = 300))), `at` DateTime('UTC')) ENGINE = MergeTree ORDER BY id SETTINGS index_granularity = 8192": "CREATE TABLE lab.results (`id` UInt64, `outcome` Enum8 DEFAULT 'positive' COMMENT 'How it went', `site` LowCardinality(Nullable(Enum16)), `at` DateTime('UTC')) ENGINE = MergeTree ORDER BY id SETTINGS index_granularity = 8192",
		"CREATE VIEW lab.v (`outcome` Enum8('positive' = 1)) AS SELECT CAST(x, 'Enum8(\\'positive\\' = 1, \\'negative\\' = 2)') AS outcome FROM lab.r WHERE site = 'north'":                                                                                                                     "CREATE VIEW lab.v (`outcome` Enum8) AS SELECT CAST(x, 'Enum8') AS outcome FROM lab.r WHERE site = 'north'",
		"CAST(x AS 'Enum8(''a'' = 1, ''b'' = 2)') = 'c'":                            "CAST(x AS 'Enum8') = 'c'",
		"kind enum('a','it''s','b)') NOT NULL, tags SET ('x')":                      "kind enum NOT NULL, tags SET",
		`kind enum("a","b") NOT NULL`:                                               "kind enum NOT NULL",
		"CREATE TYPE mood AS ENUM (\n  'sad',\n  'ok'\n);":                          "CREATE TYPE mood AS ENUM;",
		`k ENUM('a\', 'secret (x)'), n INT`:                                         "k ENUM, n INT",
		"enum('', 'a') x":                                                           "enum x",
		"k Enum8('positive' = 1, 'neg":                                              "k Enum8" + ListCut,
		"k `enum`('a'), n Enum8(NULL, 'b')":                                         "k `enum`, n Enum8" + ListCut,
		`spark.conf.set("a", b); df.write()`:                                        `spark.conf.set("a", b); df.write()`,
		"k Enum8('positive'":                                                        "k Enum8" + ListCut,
		"SELECT 'enum', set(1), 'a' FROM t WHERE k IN ('a')":                        "SELECT 'enum', set(1), 'a' FROM t WHERE k IN ('a')",
		"UPDATE t SET a = 'b', offset('a')":                                         "UPDATE t SET a = 'b', offset('a')",
		"k text CHECK (k IN ('a', 'b)', 'it''s')) DEFAULT 'x', n int CHECK (n > 0)": "k text CHECK (left out) DEFAULT 'x', n int CHECK (n > 0)",
		"CONSTRAINT ok CHECK (((k)::text = ANY ((ARRAY['a'::character varying, 'b'::character varying])::text[]))), PRIMARY KEY (k)":    "CONSTRAINT ok CHECK (left out), PRIMARY KEY (k)",
		"CREATE TABLE r (`k` String, CONSTRAINT `is ok` CHECK k IN ('a', 'b'), CONSTRAINT n ASSUME (n > 1) AND (k = 'a')) ENGINE = Log": "CREATE TABLE r (`k` String, CONSTRAINT `is ok` CHECK (left out), CONSTRAINT n ASSUME (left out)) ENGINE = Log",
		"n int check(n in (1, 2)), m int":                     "n int check (left out), m int",
		"k text CHECK (k IN ('a', 'b":                         "k text CHECK" + ListCut,
		`k text CHECK (k IN ('a\', 'b')), n int`:              "k text CHECK (left out), n int",
		`run('CREATE TABLE r (k text CHECK (k = \'a\')) x')`:  `run('CREATE TABLE r (k text CHECK (left out)) x')`,
		"Please check (don't skip) it, and check it's in 'a'": "Please check (don't skip) it, and check it's in 'a'",
		"CHECK (size > 0), CHECK (k = 'a')":                   "CHECK (size > 0), CHECK (left out)",
		"CONSTRAINT c CHECK (lower(k)) LIKE 'a%', n Int8":     "CONSTRAINT c CHECK (left out), n Int8",
		"CONSTRAINT c CHECK (concat(k, 'x')) NOT ILIKE 'bx')": "CONSTRAINT c CHECK (left out))",
		"k text CHECK /* c */ (k IN ('a')) NOT NULL":          "k text CHECK (left out) NOT NULL",
		"k text CHECK (k > 0 /* it's */) DEFAULT 'x', n int":  "k text CHECK (k > 0 /* it's */) DEFAULT 'x', n int",
		"k text CHECK (n > 0) -- 'x'":                         "k text CHECK (n > 0) -- 'x'",
		"k text CHECK (k = 'a":                                "k text CHECK" + ListCut,
		"CREATE VIEW v AS SELECT 'a' WITH CHECK OPTION":       "CREATE VIEW v AS SELECT 'a' WITH CHECK OPTION",
	} {
		assert.Equal(t, want, WithoutListedValues(text), text)
	}
	assert.False(t, ListsValuesIn(map[string]any(nil)))
	given := map[string]any{"ddl": "k enum('a')", "n": 1, "all": []any{"set('b')", map[string]any{"x": "enum('c')"}}}
	assert.Equal(t, map[string]any{"ddl": "k enum", "n": 1, "all": []any{"set", map[string]any{"x": "enum"}}}, WithoutListedValuesIn(given))
	assert.Equal(t, "k enum('a')", given["ddl"])
}

func TestConstraintsWithoutAnEndTakeNoLongTime(t *testing.T) {
	text := strings.Repeat("check(", 200_000)
	start := time.Now()
	assert.Equal(t, text, WithoutListedValues(text))
	assert.Less(t, time.Since(start), 20*time.Second)
	assert.NotContains(t, WithoutListedValues(text+"k = 'secret'"), "secret")
}

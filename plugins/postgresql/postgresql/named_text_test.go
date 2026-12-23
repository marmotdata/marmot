package postgresql

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWithoutStrings(t *testing.T) {
	for statement, want := range map[string]string{
		"SELECT 'it''s f(x)' , g(1)":              "SELECT  ''  , g(1)",
		"SELECT 'a\\' , g(1)":                     "SELECT  ''  , g(1)",
		"SELECT E'\\'' || f(1) || E'\\'' FROM t":  "SELECT '' || f(1) || '' FROM t",
		"SELECT '\"', f(1), '\"'":                 "SELECT  ''  , f(1),  '' ",
		"SELECT \"it's\", f(1), \"it's\"":         "SELECT \"it's\", f(1), \"it's\"",
		"SELECT 1 -- it's\nFROM f(1)":             "SELECT 1  \nFROM f(1)",
		"SELECT /* a /* ' */ \" */ f(1)":          "SELECT   f(1)",
		"SELECT $$it's$$, f(1), $a$ $$ ' $a$, $1": "SELECT  ''  , f(1),  ''  , $1",
		"SELECT a$b$c, f(1), d$b$ FROM t":         "SELECT a$b$c, f(1), d$b$ FROM t",
		"SELECT tablee'x'":                        "SELECT tablee '' ",
	} {
		got, ok := withoutStrings(statement, true)
		assert.True(t, ok, statement)
		assert.Equal(t, strings.Join(strings.Fields(want), " "), strings.Join(strings.Fields(got), " "), statement)
	}
	for _, statement := range []string{
		"SELECT 'open", "SELECT \"open", "SELECT /* open /* */", "SELECT $$open", "SELECT E'a\\'",
		"SELECT U&\"\\0070eek\"(1)", "SELECT E'a'\n'\\' || f(1) || '\\''", "SELECT E'a' -- b\n'\\''",
	} {
		_, ok := withoutStrings(statement, true)
		assert.False(t, ok, statement)
	}
	_, ok := withoutStrings("SELECT 'a\\' || f(1) || ' '", false)
	assert.False(t, ok, "the server reads a backslash as an escape")
}

func TestStoredAs(t *testing.T) {
	for name, want := range map[string]string{"Peek": "peek", "PÉEK": "pÉek", "\"Pe\"\"ek\"": "Pe\"ek", strings.Repeat("A", 80): strings.Repeat("a", 63)} {
		got, ok := storedAs(name)
		assert.True(t, ok, name)
		assert.Contains(t, got, want)
	}
	_, ok := storedAs(strings.Repeat("é", 40))
	assert.False(t, ok, "how many of these fit depends on the server's encoding")
}

func TestAfterBracket(t *testing.T) {
	for code, want := range map[string]string{
		"SELECT (v).peek":          ").peek",
		"SELECT a[1] . x.\"Peek\"": "] . x.\"Peek\"",
		"SELECT $1.peek":           "$1.peek",
		"SELECT o.peek":            "",
	} {
		assert.Equal(t, want, afterBracket.FindString(code), code)
	}
}

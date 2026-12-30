package sqlwitness

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var dialects = []Dialect{"", PostgreSQL, MySQL, BigQuery, Snowflake, SQLServer, Trino}

// slowTexts are what opens and never closes, over and over, and what is nested deep. What comes from a source may be made to be slow.
func slowTexts(size int) map[string]string {
	fill := func(s string) string { return strings.Repeat(s, size/len(s)) }
	texts := map[string]string{}
	for _, open := range []string{
		"'", `"`, "`", "''", `""`, "e'", "n'", `\'`, "$$", "$a$", "$a", "$", "/*", "--", "#", "//", "(", "[", "[[", "{", "{{", "{%", "{#", "${", "$__a(", "%(", "%(a", "%s", ":", ":'", `:"`, ":a", "@", "@@", "?", ".", "1e", "1.", "<", "case ", "select ", "with a as (", "\\a",
		"{% set a = ", "{% if is_incremental() %}", "{{ config(", "{{ ref('", "[[ {{", "[[ {{ a }} ", "{%%", "{{ }", "${{", "${'", "{a", "`${",
	} {
		texts[open] = fill(open)
		texts[open+" spaced"] = fill(open + " ")
		texts[open+" with words"] = fill(open + "a b\n")
		texts[open+" in a query"] = "SELECT id FROM orders WHERE status = " + fill(open)
		texts[open+" as statements"] = fill("SELECT id FROM orders WHERE status = " + open + ";")
	}
	deep := func(open, close string) string {
		n := size / len(open+close)
		return strings.Repeat(open, n) + "1" + strings.Repeat(close, n)
	}
	for name, pair := range map[string][2]string{
		"brackets": {"(", ")"}, "square brackets": {"[", "]"}, "templates": {"{{", "}}"}, "tags": {"{%", "%}"}, "braces": {"${", "}"}, "comments": {"/*", "*/"}, "optional": {"[[ {{a}}", "]]"},
		"queries": {"SELECT * FROM (", ") a"}, "functions": {"lower(", ")"}, "not": {"NOT (", ")"}, "cases": {"CASE WHEN a THEN ", " END"}, "exists": {"EXISTS (SELECT 1 FROM orders WHERE ", ")"}, "with": {"WITH a AS (", ") SELECT 1 FROM a"}, "in": {"id IN (SELECT id FROM orders WHERE ", ")"},
		"laterals": {"SELECT * FROM orders o, LATERAL (", ") x"}, "unions": {"(SELECT 1 UNION ", ")"},
	} {
		texts["deep "+name] = deep(pair[0], pair[1])
		texts["deep "+name+" in a query"] = "SELECT id FROM orders WHERE " + deep(pair[0], pair[1])
		// Not so deep that it is skipped, over and over
		n := maxDepth / 3
		some := strings.Repeat(pair[0], n) + "1" + strings.Repeat(pair[1], n)
		texts["many "+name] = fill("SELECT id FROM orders WHERE " + some + ";")
		texts["many open "+name] = fill("SELECT id FROM orders WHERE " + strings.Repeat(pair[0], n) + ";")
	}
	return texts
}

// asked is a context that notes the longest time nobody looked at it, and is cancelled once it was looked at often enough.
type asked struct {
	context.Context
	times, cancelAt int
	last            time.Time
	longest         time.Duration
}

func (a *asked) Err() error {
	a.times++
	now := time.Now()
	if !a.last.IsZero() {
		a.longest = max(a.longest, now.Sub(a.last))
	}
	a.last = now
	if a.cancelAt > 0 && a.times >= a.cancelAt {
		return context.Canceled
	}
	return nil
}

// The limits leave room for a busy machine. Reading that costs the square of a text takes seconds for 20 KB and minutes for 200 KB, so short texts in one dialect are enough to catch it. MARMOT_TEST_SQL_SWEEP=1 reads them in every dialect, and long ones too, which takes a minute or two.
func TestReadIsNeverSlow(t *testing.T) {
	c := shop(t, "postgresql")
	var slowest, longest time.Duration
	try := func(size int, limit time.Duration, dialects ...Dialect) {
		for name, text := range slowTexts(size) {
			for _, d := range dialects {
				ctx := &asked{Context: context.Background()}
				start := time.Now()
				_, err := c.ReadContext(ctx, text, d, Place{})
				require.NoError(t, err)
				took := time.Since(start)
				_ = ctx.Err()
				slowest, longest = max(slowest, took), max(longest, ctx.longest)
				require.Less(t, took, limit, "%d bytes of %q in %q", size, name, d)
				require.Less(t, ctx.longest, limit/2, "%d bytes of %q in %q without a look at the context", size, name, d)
			}
		}
	}
	try(20_000, 2*time.Second, PostgreSQL)
	if os.Getenv("MARMOT_TEST_SQL_SWEEP") != "" {
		try(20_000, 2*time.Second, dialects...)
		try(200_000, 5*time.Second, dialects...)
	}
	t.Logf("slowest %v, longest without a look at the context %v", slowest, longest)
}

func TestReadContext_EndsWhenCancelled(t *testing.T) {
	c := shop(t, "postgresql")
	one := "SELECT o.id FROM orders o JOIN customers c ON c.id = o.customer_id WHERE o.id IN (" + strings.Repeat("1 + ", 9_000) + "1)"
	for name, text := range map[string]string{
		"many statements": strings.Repeat("SELECT o.id FROM orders o JOIN customers c ON c.id = o.customer_id;", 2_000),
		"one statement":   one,
		"templates":       strings.Repeat("{{ a }} ", 20_000),
	} {
		whole := &asked{Context: context.Background()}
		read, err := c.ReadContext(whole, text, PostgreSQL, Place{})
		require.NoError(t, err)
		assert.Equal(t, c.Read(text, PostgreSQL, Place{}), read)
		require.Greater(t, whole.times, 10, name)
		for at := 1; at <= whole.times; at += max(1, whole.times/20) {
			ctx := &asked{Context: context.Background(), cancelAt: at}
			read, err := c.ReadContext(ctx, text, PostgreSQL, Place{})
			require.ErrorIs(t, err, context.Canceled, name)
			assert.Empty(t, read)
			assert.LessOrEqual(t, ctx.times, at+1, "%s: it went on after the context was cancelled", name)
		}
	}
}

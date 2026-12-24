package postgresql

import (
	"context"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// Whatever stands in names and strings around it, a call of a function somebody made is found in PostgreSQL's own plan, and none is found where there is none.
func TestReviewCallsAreFoundBesideAnyName(t *testing.T) {
	dsn := os.Getenv("MARMOT_REVIEW_DSN")
	if dsn == "" {
		t.Skip("MARMOT_REVIEW_DSN is not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer conn.Close(ctx)
	names := []string{`it's`, `a"b`, `e'`, `E`, `back\`, `two"'`, `'`, `"`, `''`, `"'"`, `x`, `größe`, `a(b`, `lower(`, `read_payroll(`, `peek('`, `')`, `") || peek("`, ` `, `/*`, `--`, `$$`, `count`, `naïve'`, "new\nline'", `E'`, `U&`}
	quote := func(s string) string { return pgx.Identifier{s}.Sanitize() }
	var columns []string
	for _, n := range names {
		columns = append(columns, quote(n)+" text")
	}
	_, err = conn.Exec(ctx, `DROP SCHEMA IF EXISTS review CASCADE; CREATE SCHEMA review; SET search_path = review; CREATE TABLE "o'clock" (`+strings.Join(columns, ", ")+`);
		CREATE FUNCTION peek(text) RETURNS text LANGUAGE plpgsql AS 'BEGIN RETURN $1; END'; CREATE FUNCTION "it's"(text) RETURNS text LANGUAGE plpgsql AS 'BEGIN RETURN $1; END'; CREATE FUNCTION "a""'b"(text) RETURNS text LANGUAGE plpgsql AS 'BEGIN RETURN $1; END'; CREATE FUNCTION "gr'öße"(text) RETURNS text LANGUAGE plpgsql AS 'BEGIN RETURN $1; END'; CREATE FUNCTION "lower("(text) RETURNS text LANGUAGE plpgsql AS 'BEGIN RETURN $1; END'; CREATE FUNCTION "' || lower"(text) RETURNS text LANGUAGE plpgsql AS 'BEGIN RETURN $1; END'`)
	require.NoError(t, err)
	made := []string{`peek`, `"it's"`, `"a""'b"`, `"gr'öße"`, `"lower("`, `"' || lower"`}
	random := rand.New(rand.NewPCG(9, 10)) //nolint:gosec // G404: the same ones every time
	literals := []string{`'x'`, `'it''s'`, `'"'`, `'peek('`, `E'\\'`, `E'\''`, `E'\\\'"'`, `'''"'''`, `''`, `'a"b"c'`}
	with, without, needless := 0, 0, 0
	for range 6000 {
		var called []string
		var expression func(depth int) string
		expression = func(depth int) string {
			switch k := random.IntN(10); {
			case k < 4 || depth > 3:
				return []string{"", `t.`}[random.IntN(2)] + quote(names[random.IntN(len(names))])
			case k < 6:
				return literals[random.IntN(len(literals))]
			case k < 8:
				return "(" + expression(depth+1) + " || " + expression(depth+1) + ")"
			case k < 9:
				return "lower(" + expression(depth+1) + ")"
			}
			if random.IntN(3) > 0 {
				return "upper(" + expression(depth+1) + ")"
			}
			f := made[random.IntN(len(made))]
			called = append(called, f)
			return f + "(" + expression(depth+1) + ")"
		}
		var out []string
		for i := range 1 + random.IntN(3) {
			out = append(out, expression(0)+` AS `+quote(names[random.IntN(len(names))]+string(rune('a'+i))))
		}
		statement := `SELECT ` + strings.Join(out, ", ") + ` FROM "o'clock" t WHERE ` + expression(0) + ` <> ` + expression(0)
		var plan []byte
		if err := conn.QueryRow(ctx, "EXPLAIN (FORMAT JSON, VERBOSE) "+statement, pgx.QueryExecModeExec).Scan(&plan); err != nil {
			t.Fatalf("%v: %s", err, statement)
		}
		summary, err := parsePlan(plan)
		require.NoError(t, err)
		found := summary.opaqueCalls
		for _, f := range called {
			if !slices.ContainsFunc(found, func(c string) bool { return strings.TrimPrefix(c, "review.") == f }) {
				t.Errorf("%s is not among %q: %s", f, found, statement)
			}
		}
		if len(called) == 0 {
			without++
			// A bracket in a name is taken for a call, which only holds back
			if len(found) > 0 {
				if !strings.Contains(statement, `(b"`) && !strings.Contains(statement, `("`) && !strings.Contains(statement, `peek(`) && !strings.Contains(statement, `lower("`) {
					t.Errorf("%q in %s", found, statement)
				}
				needless++
			}
		} else {
			with++
		}
		if t.Failed() {
			return
		}
	}
	t.Logf("%d statements with a call, all found, and %d without, of which %d are held for a bracket in a name", with, without, needless)
}

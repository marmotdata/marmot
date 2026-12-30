package sqlwitness

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// above is what stands before a table's name in each dialect of the made-up shop.
var above = map[string][]string{
	"postgresql": {"shop", "public"}, "mysql": {"shop"}, "bigquery": {"acme-shop", "sales"},
	"snowflake": {"ANALYTICS", "SALES"}, "sqlserver": {"Shop", "dbo"}, "trino": {"hive", "sales"},
}

func shop(t testing.TB, dialect string) *Catalogue {
	t.Helper()
	raw, err := os.ReadFile("testdata/catalogue.txt")
	require.NoError(t, err)
	var tables []Table
	for line := range strings.Lines(string(raw)) {
		name, columns, ok := strings.Cut(strings.TrimSpace(line), ": ")
		if !ok || line[0] == '#' {
			continue
		}
		path := slices.Clone(above[dialect])
		if schema, last, two := strings.Cut(name, "."); two {
			path[len(path)-1], name = schema, last
		}
		table := Table{ID: name, Path: append(path, name)}
		for c := range strings.SplitSeq(columns, ", ") {
			name, kind, _ := strings.Cut(c, " ")
			table.Columns = append(table.Columns, Column{Name: strings.TrimRight(name, "*!"), Type: kind, Values: strings.HasSuffix(name, "*"), Held: strings.HasSuffix(name, "!")})
		}
		tables = append(tables, table)
	}
	return NewCatalogue(tables)
}

type sample struct {
	name, dialect, text string
	truth               []string
}

func samples(t testing.TB, file string) []sample {
	t.Helper()
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	var out []sample
	for _, part := range strings.Split("\n"+string(raw), "\n### ")[1:] {
		name, rest, _ := strings.Cut(part, "\n")
		text, truth, ok := strings.Cut(rest, "\n=>")
		require.True(t, ok, name)
		s := sample{name: name, text: text}
		s.dialect = strings.TrimSuffix(strings.Fields(name)[1], ",")
		for line := range strings.Lines(truth) {
			if line = strings.TrimSpace(line); line != "" && line[0] != '#' && !strings.HasPrefix(line, "figure ") && !strings.HasPrefix(line, "day ") {
				s.truth = append(s.truth, line)
			}
		}
		out = append(out, s)
	}
	return out
}

func told2lines(r Reading) []string {
	var out []string
	add := func(line string) {
		if !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	for _, s := range r.Said {
		for _, j := range s.Joins {
			add("join " + j.String())
		}
		for _, c := range s.Conditions {
			add("cond " + c.String())
		}
	}
	if len(r.Said) == 0 {
		add("skipped")
	}
	return out
}

// notRead are the statements of own.txt that hold something left out on purpose, as it was seldom worth its code: a recursive WITH, a = 1 OR a = 2, STRAIGHT_JOIN and two columns in one IN.
var notRead = []string{"17", "18", "39", "56"}

// otherwise are lines that are true and that a tester left out or wrote in another way. Each was looked at by hand; a line that is false never goes here.
var otherwise = map[string]string{
	"tester-1 05 join payments(id, order_id) = refunds(payment_id, order_id) more": "the statement compares the amounts as well",
	"tester-3 38 join orders(store_id) = stores(id) more":                          "a condition or a tie that is not told, for which it says more",
	"tester-3 64 join payments(order_id) = refunds(order_id) more":                 "the more is needless: an OR names both tables and ties neither",
}

func TestStatements(t *testing.T) {
	files, err := filepath.Glob("testdata/*.txt")
	require.NoError(t, err)
	for _, file := range files {
		if strings.HasSuffix(file, "catalogue.txt") {
			continue
		}
		t.Run(strings.TrimSuffix(filepath.Base(file), ".txt"), func(t *testing.T) {
			right, missed := 0, 0
			for _, s := range samples(t, file) {
				said := told2lines(shop(t, s.dialect).Read(s.text, Dialect(s.dialect), Place{}))
				for _, line := range said {
					switch {
					case slices.Contains(s.truth, line):
						right++
					case line != "skipped" && otherwise[strings.TrimSuffix(filepath.Base(file), ".txt")+" "+s.name[:2]+" "+line] == "":
						t.Errorf("%s\n  said %s", s.name, line)
					}
				}
				for _, line := range s.truth {
					if !slices.Contains(said, line) {
						missed++
						if file == "testdata/own.txt" && !slices.Contains(notRead, s.name[:2]) {
							t.Errorf("%s\n  left out %s", s.name, line)
						}
						t.Logf("%s\n  left out %s", s.name, line)
					}
				}
			}
			t.Logf("%d right, %d left out", right, missed)
			assert.Less(t, missed*4, right+missed, "more than a quarter is left out")
		})
	}
}

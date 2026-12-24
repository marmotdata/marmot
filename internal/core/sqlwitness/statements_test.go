package sqlwitness

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
			if line = strings.TrimSpace(line); line != "" && line[0] != '#' {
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
		for _, d := range s.Days {
			add("day " + d.String())
		}
		for _, f := range s.Figures {
			add("figure " + f.String())
		}
	}
	if len(r.Said) == 0 {
		add("skipped")
	}
	return out
}

func TestStatements(t *testing.T) {
	files, err := filepath.Glob("testdata/*.txt")
	require.NoError(t, err)
	for _, file := range files {
		if strings.HasSuffix(file, "catalogue.txt") {
			continue
		}
		right, wrong, missed := 0, 0, 0
		for _, s := range samples(t, file) {
			said := told2lines(shop(t, s.dialect).Read(s.text, Dialect(s.dialect), Place{}))
			var notes []string
			for _, line := range said {
				if slices.Contains(s.truth, line) {
					right++
				} else {
					wrong++
					notes = append(notes, "said   "+line)
				}
			}
			for _, line := range s.truth {
				if !slices.Contains(said, line) {
					missed++
					notes = append(notes, "missed "+line)
				}
			}
			if len(notes) > 0 {
				t.Errorf("%s\n  %s", s.name, strings.Join(notes, "\n  "))
			}
		}
		t.Logf("%s: %d right, %d wrong, %d missed", file, right, wrong, missed)
	}
}

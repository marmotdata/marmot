package dataquery

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

type theTable struct{ a sensitivity.Asset }

func (o theTable) Asset(context.Context, string) (*sensitivity.Asset, error) { return &o.a, nil }

// ownStatements are what Marmot writes by itself for a table and one column of it, with the table's path. schema is left out where a source has none.
func ownStatements(plugin, schema, name, column string) (statements []string, path string) {
	meta := map[string]any{"schema": schema, "database": schema, "table_name": name, "project_id": "p", "dataset_id": schema, "table_id": name}
	path = strings.ToLower("db." + schema + "." + name)
	switch plugin {
	case "mysql", "mariadb", "clickhouse":
		path = strings.ToLower(schema + "." + name)
	case "bigquery":
		path = strings.ToLower("p." + schema + "." + name)
	case "sqlite":
		path = strings.ToLower("db." + name)
	}
	from := strings.TrimSuffix(strings.TrimPrefix(sourceTableLocators[plugin].statement(meta, name), "SELECT *\nFROM "), "\nLIMIT 10")
	c := checkDialects[plugin].quote(column)
	return []string{"SELECT count(*), count(" + c + ") FROM " + from, "SELECT " + c + ", count(*) FROM " + from + " GROUP BY " + c + " LIMIT 52"}, path
}

func ownIsClean(t *testing.T, plugin, schema, name, column string) (statements []string) {
	t.Helper()
	all, path := ownStatements(plugin, schema, name, column)
	a := sensitivity.Asset{MRN: "mrn://asset/table/" + plugin + "/" + path, Name: name, Schema: schema, Database: "db", Columns: []sensitivity.Column{{Name: column}}}
	judge := sensitivity.NewClassifier(theTable{a})
	for i, s := range all {
		if judge.Classify(t.Context(), sensitivity.Origin{Kind: sensitivity.Rows, Source: "s", Statement: s, Columns: [][]string{{"count", "count"}, {column, "count"}}[i], MRNs: []string{a.MRN}}).Class == sensitivity.Clean {
			statements = append(statements, s)
		}
	}
	return statements
}

// No name that is let through holds anything that could end a quoted name or begin something else, in any engine.
func TestReviewNoNameEndsItsQuotes(t *testing.T) {
	level := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.Disabled)
	t.Cleanup(func() { zerolog.SetGlobalLevel(level) })
	harmless := regexp.MustCompile(`^[\p{L}\p{M}\p{Nd}_ ]+$`)
	inBackquotes := regexp.MustCompile("^[A-Za-z0-9_ .-]+$")
	bits := []string{`"`, "`", `'`, `\`, `]`, `[`, `;`, `--`, `-`, `/*`, `*/`, `//`, `#`, `$$`, "\n", "\r", "\x00", "’", "‘", "“", "”", "＂", "＇", "ʼ", "ˮ", "ꞌ", "\u200b", "\u00a0", "\u0301", "\u0085", "é", "ж", "表", "a", "status", " ", ".", ",", "(", ")", " FROM ", " UNION ALL SELECT ", "ß", "İ", "ﬀ"}
	random := rand.New(rand.NewPCG(5, 6)) //nolint:gosec // G404: the same ones every time
	made := func() string {
		var b strings.Builder
		b.WriteString([]string{"a", "é", "status", "ж", ""}[random.IntN(5)])
		for range 1 + random.IntN(4) {
			b.WriteString(bits[random.IntN(len(bits))])
		}
		return b.String()
	}
	for plugin := range checkDialects {
		clean := 0
		for range 40_000 {
			schema, name, column := "shop", "jobs", "status"
			switch random.IntN(4) {
			case 0:
				schema = made()
			case 1:
				name = made()
			case 2:
				column = made()
			default:
				schema, name, column = made(), made(), made()
			}
			for _, s := range ownIsClean(t, plugin, schema, name, column) {
				clean++
				for _, n := range []string{schema, name, column} {
					if plugin == "sqlite" && n == schema {
						continue
					}
					assert.True(t, harmless.MatchString(n) || inBackquotes.MatchString(n) && strings.Contains(s, "`"), "%s: %q in %q", plugin, n, s)
				}
			}
			if t.Failed() {
				break
			}
		}
		t.Logf("%s: %d statements let through", plugin, clean)
	}
}

// Writes, for engines, each statement of a table called by one letter of every kind, for a run of its own.
func TestReviewTablesToMake(t *testing.T) {
	out := os.Getenv("REVIEW_OUT")
	if out == "" {
		t.Skip("REVIEW_OUT is not set")
	}
	letters := []rune("ʼˮʹʺʽʾʿˈˊˋˌՙߴߵꞌꞋǃǀǁǂʻ་ᱸᱹ")
	random := rand.New(rand.NewPCG(7, 8)) //nolint:gosec // G404: the same ones every time
	for len(letters) < 700 {
		if r := rune(128 + random.IntN(0xFFFF-128)); unicode.IsLetter(r) { //nolint:gosec // at most 0xFFFF
			letters = append(letters, r)
		}
	}
	type one struct{ Schema, Name, Statement string }
	for _, plugin := range []string{"postgresql", "mysql", "clickhouse", "sqlite"} {
		var list []one
		for i, r := range letters {
			name := []string{"a", "é"}[i%2] + string(r) + "b"
			for _, s := range ownIsClean(t, plugin, "shop", name, "status")[:min(1, len(ownIsClean(t, plugin, "shop", name, "status")))] {
				list = append(list, one{"shop", name, s})
			}
		}
		raw, err := json.Marshal(list)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(out, plugin+".json"), raw, 0o600)) //nolint:gosec // the folder comes from whoever runs the test
		t.Logf("%s: %d of %d", plugin, len(list), len(letters))
	}
}

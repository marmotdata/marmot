package assistant

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/tablefacts"
)

// commented is a table whose columns each have a comment that names them, too long for all of them to be told.
func commented(t *testing.T, columns ...string) *noteAsset {
	t.Helper()
	var list []map[string]any
	for i, c := range columns {
		list = append(list, map[string]any{"column_name": c, "data_type": "text", "comment": fmt.Sprintf("comment %d %s", i, strings.Repeat("and more ", 12))})
	}
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	return &noteAsset{Name: "jobs", Providers: []string{"PostgreSQL"}, Schema: map[string]string{"columns": string(raw)}}
}

// What the statement names survives the note's bound, and a column with the name inside its own is not what it names.
func TestTheCommentOfTheColumnAStatementNamesComesFirst(t *testing.T) {
	names := []string{"code", "états", "étaté", "l_état", "注文状态", "статусы", "état client du mois", "statuses", "status_2", "éstatus", "note", "closed_at", "état", "статус", "状态", "status", "ÉTAPE", "स्थिति"}
	for statement, want := range map[string][]string{
		`SELECT count("état") FROM jobs`:                       {"état"},
		"SELECT count(`état`) FROM jobs":                       {"état"},
		`SELECT état FROM jobs`:                                {"état"},
		`SELECT jobs.état,1 FROM jobs`:                         {"état"},
		`SELECT "статус" FROM jobs WHERE "状态" = 'x'`:           {"статус", "状态"},
		`SELECT status FROM jobs`:                              {"status"},
		`SELECT "éstatus" FROM jobs`:                           {"éstatus"},
		`SELECT "注文状态" FROM jobs`:                              {"注文状态"},
		`SELECT "étape" FROM jobs`:                             {"ÉTAPE"},
		`SELECT "स्थिति" FROM jobs`:                            {"स्थिति"},
		`SELECT "स्थि" FROM jobs`:                              nil,
		`SELECT étatétat FROM jobs`:                            nil,
		`SELECT status_2, statuses FROM jobs`:                  {"statuses", "status_2"},
		`SELECT count(*) FROM jobs`:                            nil,
		"SELECT status\u00a0FROM jobs":                         {"status"},
		`SELECT note FROM jobs WHERE code='é' AND note<>'été'`: {"code", "note"},
	} {
		got := tablefacts.ColumnComments(commented(t, names...).Schema, statement)
		var first []string
		for _, entry := range strings.Split(got, "; ")[:len(want)] {
			name, _, _ := strings.Cut(entry, ": ")
			first = append(first, name)
		}
		if !slices.Equal(first, want) {
			t.Errorf("%s: %q come first, want %q", statement, first, want)
		}
		next, _, _ := strings.Cut(strings.Split(got, "; ")[len(want)], ": ")
		rest := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(want, n) })
		if next != rest[0] {
			t.Errorf("%s: after them comes %q, want %q", statement, next, rest[0])
		}
		for _, n := range want {
			if note := commented(t, names...).note(statement); !strings.Contains(note, n+": comment") {
				t.Errorf("%s: %s has no comment in the note: %s", statement, n, note)
			}
		}
	}
}

// What was counted in such a column stands beside a query that names it, reads as it does for any other and says nothing of its values.
func TestWhatWasCountedInAColumnOfAnyLettersIsTold(t *testing.T) {
	names := []string{"état", "état client", "статус", "状态", "الحالة", "ÉTAPE", "status"}
	var columns, facts []map[string]any
	for _, n := range names {
		columns = append(columns, map[string]any{"column_name": n})
		facts = append(facts, map[string]any{"column": n, "rows": 100, "empty": 40, "checked_at": "2026-12-20T09:00:00Z", "source": "shop", "statement": "x"})
	}
	raw, err := json.Marshal(columns)
	if err != nil {
		t.Fatal(err)
	}
	all, err := json.Marshal(map[string]any{"name": "jobs", "schema": map[string]string{"columns": string(raw)}, "column_facts": facts})
	if err != nil {
		t.Fatal(err)
	}
	var a noteAsset
	if err := json.Unmarshal(all, &a); err != nil {
		t.Fatal(err)
	}
	const said = ` had no value (NULL) in 40% of rows (counted on 20 December 2026 in shop).`
	for statement, want := range map[string][]string{
		`SELECT count(*) FROM jobs WHERE "état" IS NULL`: {"état" + said},
		`SELECT "état client" FROM jobs`:                 {"état" + said, `"état client"` + said},
		`SELECT "статус" FROM jobs`:                      {"статус" + said},
		`SELECT "状态" FROM jobs`:                          {"状态" + said},
		`SELECT "الحالة" FROM jobs`:                      {"الحالة" + said},
		`SELECT "étape" FROM jobs`:                       {"ÉTAPE" + said},
		`SELECT "états" FROM jobs`:                       nil,
		`SELECT status FROM jobs`:                        {"status" + said},
		`SELECT "éstatus" FROM jobs`:                     nil,
	} {
		if got := a.facts(false).Lines(statement, tablefacts.Room); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", statement, got, want)
		}
	}
}

// The whole way of a question: what the model reads beside the result has the comment and the count of the column its statement names, and not the count of another.
func TestTheModelIsToldOfAColumnOfAnyLettersBesideAResult(t *testing.T) {
	const jobs = "mrn://table/postgresql/shop.public.jobs"
	raw, err := json.Marshal([]map[string]any{{"column_name": "état", "comment": "Where the job stands."}, {"column_name": "статус"}, {"column_name": "status"}})
	if err != nil {
		t.Fatal(err)
	}
	var facts []map[string]any
	for i, n := range []string{"état", "статус", "status"} {
		facts = append(facts, map[string]any{"column": n, "rows": 100, "empty": 10 * (i + 1), "checked_at": "2026-12-20T09:00:00Z", "source": "shop", "statement": "x"})
	}
	table, err := json.Marshal(map[string]any{"id": "jobs", "mrn": jobs, "name": "jobs", "providers": []string{"PostgreSQL"}, "schema": map[string]string{"columns": string(raw)}, "column_facts": facts})
	if err != nil {
		t.Fatal(err)
	}
	for statement, want := range map[string]string{
		`SELECT "état", count(*) FROM jobs GROUP BY 1`: "état had no value (NULL) in 10% of rows",
		`SELECT max("статус") FROM jobs`:               "статус had no value (NULL) in 20% of rows",
		`SELECT max("states") FROM jobs`:               "",
		// The rows of one state are none without
		`SELECT count(*) FROM jobs WHERE "état" = 'x'`: "",
	} {
		note := noteBeside(t, statement, map[string]string{jobs: string(table)})
		if !strings.Contains(note, "état: Where the job stands.") {
			t.Errorf("%s: the comment is missing:\n%s", statement, note)
		}
		if want != "" && !strings.Contains(note, want) || strings.Count(note, "had no value") != min(1, len(want)) {
			t.Errorf("%s: want only %q of what was counted:\n%s", statement, want, note)
		}
	}
}

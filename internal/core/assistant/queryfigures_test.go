package assistant

import "testing"

func TestACardSaysWhichFigureHasWhichCondition(t *testing.T) {
	const guests = "guests is for rows where insurer has no value."
	for statement, want := range map[string]string{
		// One figure, in the forms of several databases
		"SELECT sum(deposit) FILTER (WHERE condition = 'worn') AS n FROM loans":                                                  "Covers only rows where condition is worn.",
		"SELECT sum(CASE WHEN condition = 'worn' THEN deposit ELSE 0 END) AS n FROM loans":                                       "Covers only rows where condition is worn.",
		"SELECT round(coalesce(sum(CASE WHEN condition = 'worn' THEN deposit END), 0)::numeric(10, 2), 2) AS n FROM loans":       "Covers only rows where condition is worn.",
		"SELECT CAST(count(CASE WHEN condition = 'worn' THEN 1 END) AS float) AS n FROM loans":                                   "Covers only rows where condition is worn.",
		"SELECT countIf(condition = 'worn') AS n FROM loans":                                                                     "Covers only rows where condition is worn.",
		"SELECT sumIf(deposit, condition = 'worn') AS n FROM loans":                                                              "Covers only rows where condition is worn.",
		"SELECT sum(if(condition = 'worn', deposit, 0)) AS n FROM loans":                                                         "Covers only rows where condition is worn.",
		"SELECT sum(IIF(condition = 'worn', 1, 0)) AS n FROM loans":                                                              "Covers only rows where condition is worn.",
		"SELECT count(DISTINCT CASE WHEN condition = 'worn' THEN member_id END) AS n FROM loans":                                 "Covers only rows where condition is worn.",
		"SELECT avg(deposit) FILTER (WHERE deposit > 5) AS n FROM loans WHERE condition = 'worn'":                                "Covers only rows where condition is worn and deposit is over 5.",
		"SELECT condition, sum(CASE WHEN damaged THEN 1 ELSE 0 END) AS n FROM loans GROUP BY condition":                          "Covers only rows where damaged is true.",
		"SELECT sum(CASE WHEN insurer <> 'Ark' THEN deposit END) AS n FROM loans":                                                "Covers only rows where insurer is not Ark. Rows with no value in insurer are left out.",
		"SELECT count(l.loan_id) FILTER (WHERE l.member_id IS NULL) AS n FROM members m LEFT JOIN loans l USING (member_id)":     "Covers only rows of members with no match in loans.",
		"SELECT count(*) FILTER (WHERE m.town IS NULL) AS n, count(*) AS k FROM loans l LEFT JOIN members m USING (member_id)":   "",
		"SELECT count(*) FILTER (WHERE condition = 'worn') AS a, sum(deposit) FILTER (WHERE condition = 'worn') AS b FROM loans": "Covers only rows where condition is worn.",
		// Several side by side
		"SELECT count(*) AS n, count(*) FILTER (WHERE insurer IS NULL) AS guests FROM loans":                                                      "Covers every row of loans. " + guests,
		"SELECT count(*) AS n, count(*) FILTER (WHERE insurer IS NULL) AS guests FROM loans WHERE condition = 'worn'":                             "Covers only rows where condition is worn. " + guests,
		"SELECT count(*) FILTER (WHERE damaged) AS a, sum(deposit) FILTER (WHERE damaged) AS b, count(*) FILTER (WHERE deposit > 5) c FROM loans": "a and b are for rows where damaged is true. c is for rows where deposit is over 5.",
		"SELECT count(*) AS n, count(*) FILTER (WHERE insurer <> 'Ark') AS others FROM loans":                                                     "Covers every row of loans. others is for rows where insurer is not Ark and insurer has a value.",
		"SELECT count(*) AS n, count(*) FILTER (WHERE damaged = false) AS whole, count(*) FILTER (WHERE damaged IS NULL) AS unknown FROM loans":   "Covers every row of loans. whole is for rows where damaged is false. unknown is for rows where damaged has no value.",
		"SELECT count(*) AS n, count(*) FILTER (WHERE damaged IS NULL) AS unknown FROM loans WHERE insurer <> 'Ark'":                              "Covers only rows where insurer is not Ark. unknown is for rows where damaged has no value. Rows with no value in insurer are left out.",
		`SELECT count(*) AS n, count(*) FILTER (WHERE damaged) AS "Broken ones" FROM loans`:                                                       `Covers every row of loans. "Broken ones" is for rows where damaged is true.`,
		"SELECT count(*), count(*) FILTER (WHERE damaged) FROM loans":                                                                             "",
		"SELECT count(*) AS n, count(*) FILTER (WHERE damaged) AS n FROM loans":                                                                   "",
		// Shares
		"SELECT 100.0 * count(*) FILTER (WHERE damaged) / count(*) AS pct FROM loans":                                                           "Covers every row of loans. The figure is the share of rows where damaged is true.",
		"SELECT round((sum(CASE WHEN damaged THEN 1 ELSE 0 END) * 100.0 / nullif(count(*), 0))::numeric, 1) AS pct FROM loans":                  "Covers every row of loans. The figure is the share of rows where damaged is true.",
		"SELECT (count(*) FILTER (WHERE damaged)::float / count(*)) * 100 AS pct FROM loans":                                                    "Covers every row of loans. The figure is the share of rows where damaged is true.",
		"SELECT sum(CASE WHEN damaged THEN deposit END) / sum(deposit) AS pct FROM loans":                                                       "Covers every row of loans. The figure is the share of deposit where damaged is true.",
		"SELECT count(*) AS n, count(*) FILTER (WHERE damaged) AS broken, 100.0 * count(*) FILTER (WHERE damaged) / count(*) AS pct FROM loans": "Covers every row of loans. broken is for rows where damaged is true. pct is their share.",
		"SELECT 100.0 * count(*) FILTER (WHERE condition = 'worn') / count(*) FILTER (WHERE condition IN ('worn', 'as_new')) AS pct FROM loans": "Covers only rows where condition is worn or as_new. The figure is the share of rows where condition is worn.",
		"SELECT 100.0 * count(*) FILTER (WHERE damaged AND condition = 'worn') / count(*) FILTER (WHERE condition = 'worn') AS pct FROM loans":  "Covers only rows where condition is worn. The figure is the share of rows where damaged is true.",
		"SELECT 100.0 * count(*) FILTER (WHERE damaged) / count(*) FILTER (WHERE condition = 'worn') AS pct FROM loans":                         "",
		"SELECT 100.0 * count(*) FILTER (WHERE damaged) / count(insurer) AS pct FROM loans":                                                     "",
		"SELECT 100.0 * count(*) / count(*) FILTER (WHERE damaged) AS pct FROM loans":                                                           "",
		"SELECT 1 - count(*) FILTER (WHERE damaged) / count(*) AS pct FROM loans":                                                               "",
		"SELECT sum(CASE WHEN damaged THEN deposit END) / count(*) AS pct FROM loans":                                                           "",
		"SELECT 100.0 * count(DISTINCT CASE WHEN damaged THEN member_id END) / count(DISTINCT member_id) AS pct FROM loans":                     "",
		"SELECT sum(deposit * 2) FILTER (WHERE damaged) / sum(deposit * 2) AS pct FROM loans":                                                   "",
		"SELECT max(deposit) FILTER (WHERE damaged) / max(deposit) AS pct FROM loans":                                                           "",
		// A CASE that names the groups leaves none out
		"SELECT CASE WHEN damaged THEN 'yes' ELSE 'no' END AS d, count(*) AS n FROM loans GROUP BY 1":                           "Covers every row of loans.",
		"SELECT CASE condition WHEN 'worn' THEN 'Worn' END AS d, count(*) AS n FROM loans WHERE deposit > 5 GROUP BY condition": "Covers only rows where deposit is over 5.",
		"SELECT insurer IS NULL AS guest, count(*) AS n FROM loans GROUP BY guest":                                              "Covers every row of loans.",
		"SELECT CASE WHEN count(*) FILTER (WHERE damaged) > 5 THEN 'many' ELSE 'few' END AS verdict FROM loans":                 "",
		"SELECT count(*) FILTER (WHERE damaged) AS condition, count(*) AS n FROM loans GROUP BY condition":                      "Covers every row of loans. condition is for rows where damaged is true.",
		// Built to mislead
		"SELECT sum(CASE WHEN damaged THEN 0 ELSE deposit END) AS n FROM loans":                                    "",
		"SELECT sum(CASE WHEN damaged THEN deposit ELSE deposit * 2 END) AS n FROM loans":                          "",
		"SELECT avg(CASE WHEN damaged THEN deposit ELSE 0 END) AS n FROM loans":                                    "",
		"SELECT count(CASE WHEN damaged THEN 1 ELSE 0 END) AS n FROM loans":                                        "",
		"SELECT count(CASE WHEN damaged THEN NULL ELSE 1 END) AS n FROM loans":                                     "",
		"SELECT sum(CASE WHEN damaged THEN 1 WHEN deposit > 5 THEN 1 ELSE 0 END) AS n FROM loans":                  "",
		"SELECT sum(CASE WHEN damaged THEN CASE WHEN deposit > 5 THEN 1 END END) AS n FROM loans":                  "",
		"SELECT sum(CASE WHEN CASE WHEN damaged THEN 1 END = 1 THEN 1 END) AS n FROM loans":                        "",
		"SELECT sum(CASE WHEN damaged THEN 1 ELSE 0 END) FILTER (WHERE deposit > 5) AS n FROM loans":               "",
		"SELECT sum(CASE WHEN damaged THEN 1 END) - sum(CASE WHEN deposit > 5 THEN 1 END) AS n FROM loans":         "",
		"SELECT count(*) FILTER (WHERE damaged) AS broken, broken * 2 AS twice FROM loans":                         "",
		"SELECT count(*) FILTER (WHERE damaged) OVER (ORDER BY lent_on) AS n FROM loans":                           "",
		"SELECT count(*) AS n, median(deposit) FILTER (WHERE damaged) AS m FROM loans":                             "",
		"SELECT count(*) AS n, sum(deposit * (damaged)::int) AS m, sum((condition = 'worn')::int) AS w FROM loans": "",
		"SELECT count(nullif(trim(condition), 'worn')) AS n FROM loans":                                            "",
		"SELECT count(*) FILTER (WHERE deposit > (SELECT avg(deposit) FROM loans)) AS n FROM loans":                "",
		"SELECT count(*) FILTER (WHERE length(condition) > 4) AS n, count(*) AS k FROM loans":                      "",
		"SELECT count(*) FILTER (WHERE damaged) AS n FROM loans HAVING count(*) > 5":                               "",
		"SELECT count(*) FILTER (WHERE NOT (damaged AND deposit > 5)) AS n FROM loans":                             "",
	} {
		_, card := readTurn("", ranQuery{statement, one("n", "78")})
		if got := card.basis(); got != want {
			t.Errorf("%s\nsays %q\nnot  %q", statement, got, want)
		}
	}
}

// ClickHouse filters on what the list gives a column's name to, so a condition on that name is not one on the column.
func TestAFiguresConditionOnANameTheListGivesAwayIsNotSaid(t *testing.T) {
	_, card := readTurnOn(clickhouseTables(), "", ranQuery{"SELECT lower(guide) AS kind, countIf(kind = 'Tour') AS n, count() AS k FROM visits GROUP BY kind", one("n", "12")})
	if got := card.basis(); got != "" {
		t.Errorf("says %q", got)
	}
}

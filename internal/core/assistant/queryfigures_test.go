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

func TestAFilterReadHasItsWords(t *testing.T) {
	for where, want := range map[string]string{
		// Days
		"lent_on > '2026-12-24'":                                                                    "lent_on is 25 December 2026 or later",
		"lent_on > DATE '2026-12-24' AND lent_on < '2027-01-01'":                                    "lent_on is from 25 December 2026 to 31 December 2026",
		"seen_at > '2026-12-24'":                                                                    "",
		"date(seen_at) > '2026-12-24'":                                                              "seen_at is 25 December 2026 or later",
		"seen_at >= '2026-11-01' AND seen_at <= '2026-11-15 23:59:59'":                              "seen_at is from 1 November 2026 to 15 November 2026 at 23:59:59",
		"seen_at BETWEEN '2026-11-01 00:00:00' AND '2026-11-15T23:59:59'":                           "seen_at is from 1 November 2026 to 15 November 2026 at 23:59:59",
		"seen_at <= '2026-11-15 23:59:58'":                                                          "",
		"seen_at < '2026-11-15 23:59:59'":                                                           "",
		"seen_at >= '2026-11-15 23:59:59'":                                                          "",
		"seen_at >= TIMESTAMPTZ '2026-11-01 00:00:00+00' AND seen_at < '2026-12-01 00:00:00+00:00'": "seen_at is from 1 November 2026 to 30 November 2026",
		"seen_at >= '2026-11-01 00:00:00+02'":                                                       "",
		"seen_at <= '2026-11-15'":                                                                   "",
		// Either of two
		"insurer IS NULL OR insurer = ''":                       "insurer is empty or has no value",
		"insurer = '' OR insurer IS NULL":                       "insurer is empty or has no value",
		"lent_on IS NULL OR lent_on > '2026-12-24'":             "lent_on is 25 December 2026 or later or has no value",
		"(insurer IS NULL OR insurer <> 'Ark') AND deposit > 5": "insurer is not Ark or has no value and deposit is over 5",
		"condition = 'worn' OR deposit > 5":                     "condition is worn or deposit is over 5",
		"(condition = 'worn' OR deposit > 5) AND damaged":       "damaged is true and either condition is worn or deposit is over 5",
		"lent_on >= '2025-11-01' AND lent_on < '2025-12-01' OR lent_on >= '2026-11-01' AND lent_on < '2026-12-01'": "lent_on is from 1 November 2025 to 30 November 2025 or lent_on is from 1 November 2026 to 30 November 2026",
		"condition = 'worn' AND damaged OR deposit > 5":                                                            "",
		"condition = 'worn' OR insurer <> 'Ark'":                                                                   "",
		"condition = 'worn' OR NOT insurer = 'Ark'":                                                                "",
		"insurer IS NULL OR grade = ''":                                                                            "insurer has no value or grade is empty",
		"NOT (condition = 'worn' OR deposit > 5)":                                                                  "",
		// Text
		"insurer ILIKE 'ark'":            "insurer is ark",
		"insurer LIKE 'Fen Mutual'":      `insurer is "Fen Mutual"`,
		"insurer LIKE '%Fen%Mutual%'":    "insurer contains Fen then Mutual",
		"insurer LIKE 'Fen%Mutual'":      "",
		"insurer LIKE '%Mutual'":         "insurer ends with Mutual",
		"insurer LIKE 'called_off'":      "",
		"lower(insurer) LIKE '%mutual%'": "insurer contains mutual",
		"lower(insurer) LIKE '%Mutual%'": "",
		"upper(insurer) = 'Ark'":         "",
		"insurer LIKE '%Fen %'":          "",
	} {
		_, card := readTurn("", ranQuery{"SELECT count(*) AS n FROM loans WHERE " + where, one("n", "78")})
		if want != "" {
			want = "Covers only rows where " + want + "."
		}
		if got := card.basis(); got != want {
			t.Errorf("%s\nsays %q\nnot  %q", where, got, want)
		}
	}
}

func TestAConditionTheChecksDoNotReadHasItsWords(t *testing.T) {
	for where, want := range map[string]string{
		"insurer IS DISTINCT FROM 'Ark'":               "insurer is not Ark or has no value",
		"insurer IS NOT DISTINCT FROM 'Ark'":           "insurer is Ark",
		"insurer IS DISTINCT FROM grade":               "",
		"NOT (insurer IS DISTINCT FROM 'Ark')":         "",
		"coalesce(insurer, 'none') <> 'Ark'":           "insurer is not Ark or has no value",
		"coalesce(insurer, 'Ark') <> 'Ark'":            "insurer is not Ark. Rows with no value in insurer are left out",
		"coalesce(insurer, 'none') = 'Ark'":            "insurer is Ark",
		"coalesce(insurer, 'Ark') = 'Ark'":             "insurer is Ark or has no value",
		"coalesce(insurer, 'ark') = 'Ark'":             "",
		"coalesce(damaged, false) = false":             "damaged is false or has no value",
		"coalesce(damaged, true) = false":              "damaged is false. Rows with no value in damaged are left out",
		"coalesce(damaged, true)":                      "damaged is true or has no value",
		"coalesce(damaged, false) <> true":             "damaged is false or has no value",
		"coalesce(insurer, grade) = 'Ark'":             "",
		"coalesce(insurer, grade, 'x') = 'Ark'":        "",
		"coalesce(deposit, 0) = 0":                     "",
		"trim(insurer) = ''":                           "insurer is empty or only spaces",
		"insurer IS NULL OR btrim(insurer) = ''":       "insurer is empty or only spaces or has no value",
		"trim(insurer) = 'Ark'":                        "",
		"trim(insurer) <> ''":                          "",
		"loan_id < tool_id":                            "loan_id is under tool_id",
		"loan_id <= loans.tool_id AND damaged":         "loan_id is at most tool_id and damaged is true",
		"loan_id <> tool_id":                           "loan_id is not the same as tool_id",
		"insurer <> grade":                             "",
		"loan_id = tool_id":                            "",
		"lent_on < seen_at":                            "",
		"loan_id < elsewhere":                          "",
		"lent_on > CURRENT_DATE":                       "lent_on is after the day of the query",
		"lent_on <= current_date":                      "lent_on is on or before the day of the query",
		"lent_on < CURRENT_DATE - INTERVAL '21 days'":  "lent_on is more than 21 days before the day of the query",
		"lent_on <= CURRENT_DATE - INTERVAL 1 DAY":     "lent_on is at least 1 day before the day of the query",
		"lent_on > CURRENT_DATE - INTERVAL '21 days'":  "",
		"lent_on < CURRENT_DATE + INTERVAL '21 days'":  "",
		"lent_on < CURRENT_DATE - INTERVAL '2 months'": "",
		"lent_on < CURRENT_DATE - INTERVAL '21'":       "",
		"lent_on < CURRENT_DATE - 21":                  "",
		"seen_at < CURRENT_DATE":                       "",
	} {
		_, card := readTurn("", ranQuery{"SELECT count(*) AS n FROM loans WHERE " + where, one("n", "78")})
		if want != "" {
			want = "Covers only rows where " + want + "."
		}
		if got := card.basis(); got != want {
			t.Errorf("%s\nsays %q\nnot  %q", where, got, want)
		}
	}
	_, card := readTurn("", ranQuery{"SELECT count(*) AS n, 100.0 * count(*) FILTER (WHERE coalesce(insurer, '') <> 'Ark') / count(*) AS pct FROM loans", one("n", "78")})
	if got, want := card.basis(), "Covers every row of loans. pct is the share of rows where insurer is not Ark or has no value."; got != want {
		t.Errorf("says %q", got)
	}
}

// Each of these had a line that was wrong before.
func TestALineThatWouldMisleadIsNotGiven(t *testing.T) {
	for rest, want := range map[string]string{
		"loans WHERE NOT (trim(insurer) = '')":                                                                           "",
		"loans WHERE NOT (lent_on = CURRENT_DATE)":                                                                       "",
		"loans WHERE NOT coalesce(damaged, false)":                                                                       "",
		"loans WHERE NOT (insurer IS NOT DISTINCT FROM 'Ark')":                                                           "",
		"loans WHERE NOT (damaged IS TRUE)":                                                                              "Covers only rows where damaged is false or has no value.",
		"loans WHERE NOT (damaged IS FALSE)":                                                                             "Covers only rows where damaged is true or has no value.",
		"loans WHERE NOT damaged":                                                                                        "Covers only rows where damaged is false. Rows with no value in damaged are left out.",
		"loans WHERE (insurer IS NULL OR insurer <> 'Ark') AND insurer <> 'Fen'":                                         "Covers only rows where insurer is not Ark or has no value and insurer is not Fen. Rows with no value in insurer are left out.",
		"members m LEFT JOIN loans l ON l.member_id = m.member_id WHERE l.condition <> 'worn'":                           "Covers only rows where condition is not worn. Rows with no value in condition are left out.",
		"loans l RIGHT JOIN members m ON l.member_id = m.member_id WHERE l.condition <> 'worn'":                          "Covers only rows where condition is not worn. Rows with no value in condition are left out.",
		"loans l RIGHT JOIN members m ON l.member_id = m.member_id WHERE m.full_name <> 'Ann'":                           "Covers only rows where full_name is not Ann.",
		"members m LEFT JOIN loans l ON l.member_id = m.member_id WHERE l.condition <> m.full_name":                      "",
		"loans WHERE seen_at = '2026-06-30'":                                                                             "",
		"loans WHERE seen_at IN ('2026-06-30', '2026-07-01')":                                                            "",
		"loans WHERE seen_at IS DISTINCT FROM '2026-06-30'":                                                              "",
		"loans WHERE lent_on = '2026-06-30'":                                                                             "Covers only rows where lent_on is 30 June 2026.",
		"loans WHERE seen_at <= '2026-06-30 23:59:59.999'":                                                               "",
		"members m JOIN branches b ON b.branch_id = m.branch_id WHERE m.town = 'Clun' AND b.town = 'Ludlow'":             "",
		`loans WHERE condition <> "insurer"`:                                                                             "",
		"loans WHERE lent_on < '2027-01-01' AND lent_on BETWEEN '2026-04-01' AND '2026-07-01'":                           "Covers only rows where lent_on is 31 December 2026 or earlier and lent_on is from 1 April 2026 to 1 July 2026.",
		"members m JOIN loans l ON l.member_id = m.member_id AND l.damaged":                                              "",
		"members m JOIN loans l ON l.member_id = m.member_id AND NOT l.damaged":                                          "",
		"members m JOIN loans l ON l.member_id = m.member_id AND l.deposit > l.loan_id":                                  "",
		"members m JOIN loans l ON (l.member_id = m.member_id AND l.branch_id = m.branch_id)":                            "Covers every row of members joined to loans.",
		"loans l LEFT ANTI JOIN members m ON l.member_id = m.member_id":                                                  "",
		"loans l STRAIGHT_JOIN members m ON l.member_id = m.member_id":                                                   "",
		"loans PARTITION (p2026)":                                                                                        "",
		"loans FOR SYSTEM_TIME AS OF '2026-01-01'":                                                                       "",
		"loans AT (OFFSET => -3600)":                                                                                     "",
		"ONLY loans":                                                                                                     "",
		"loans CONNECT BY tool_id = loan_id":                                                                             "",
		"loans l CROSS APPLY tags(l.loan_id)":                                                                            "",
		"loans PIVOT (count(tool_id) FOR condition IN ('worn'))":                                                         "",
		"loans l JOIN members m ON l.member_id = nullif(m.member_id, 5)":                                                 "",
		"loans WITH (NOLOCK) WHERE damaged":                                                                              "Covers only rows where damaged is true.",
		"loans l USE INDEX (a, b) WHERE damaged":                                                                         "Covers only rows where damaged is true.",
		"loans l NATURAL JOIN members m":                                                                                 "Covers every row of loans joined to members.",
		"loans l JOIN members m USING (member_id, branch_id) LEFT OUTER JOIN tools t ON t.tool_id = l.tool_id, branches": "Covers every row of loans joined to members, tools and branches.",
		"members m LEFT JOIN loans l ON l.loan_id = m.branch_id WHERE l.branch_id IS NULL":                               "",
		"members m LEFT JOIN loans l ON l.loan_id = m.branch_id WHERE l.loan_id IS NULL":                                 "Covers only rows of members with no match in loans.",
		"members m LEFT JOIN loans ON loans.loan_id = m.branch_id WHERE loans.branch_id IS NOT NULL":                     "",
		"loans l JOIN members m ON (l.member_id, true) = (m.member_id, m.active)":                                        "",
		"loans l JOIN members m ON l.member_id = greatest(m.member_id, 5)":                                               "",
		"loans WHERE damaged LIMIT 1 BY condition":                                                                       "",
		"loans LEFT JOIN loans p ON p.loan_id = loans.member_id WHERE p.member_id IS NULL":                               "",
		"loans l JOIN members m ON l.member_id = m.member_id * m.active":                                                 "",
		"loans l JOIN members m ON l.member_id = m.member_id::int":                                                       "",
		"loans WHERE damaged LIMIT 1 OFFSET 2 BY condition":                                                              "",
		"loans l SEMI JOIN members m ON l.member_id = m.member_id":                                                       "",
		"loans l ANY LEFT JOIN members m ON l.member_id = m.member_id":                                                   "",
		"loans l JOIN members m ON l.member_id = m.member_id AND l.condition = l.insurer":                                "",
		"loans l JOIN members m ON l.member_id = m.member_id AND l.lent_on = CURRENT_DATE":                               "",
		"loans l JOIN members m ON lower(l.insurer) = lower(m.town)":                                                     "Covers every row of loans joined to members.",
		"loans WHERE insurer IS NULL AND insurer <> 'Ark'":                                                               "",
		"loans WHERE condition IN ('worn', NULL)":                                                                        "",
	} {
		_, card := readTurn("", ranQuery{"SELECT count(*) AS n FROM " + rest, one("n", "78")})
		if got := card.basis(); got != want {
			t.Errorf("%s\nsays %q\nnot  %q", rest, got, want)
		}
	}
	for statement, want := range map[string]string{
		"SELECT count(*) AS n, count(*) FILTER (WHERE m.town = 'Clun') AS a, count(*) FILTER (WHERE b.town = 'Clun') AS c FROM members m JOIN branches b ON b.branch_id = m.branch_id": "",
		"SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY deposit) FILTER (WHERE damaged) AS mid FROM loans":                                                                         "",
		"SELECT sum(deposit * damaged::int) AS n FROM loans WHERE condition = 'worn'":                                                                                                  "",
		"SELECT sum(l.damaged::int) AS a, count(*) FILTER (WHERE deposit > 5) AS b FROM loans l":                                                                                       "",
		"SELECT avg(CAST(damaged AS int)) AS a FROM loans":                                                                                                                             "",
		"SELECT sum(CASE WHEN condition = 'worn' THEN damaged::int END) AS a FROM loans":                                                                                               "",
		"SELECT DISTINCT ON (member_id) member_id, deposit FROM loans":                                                                                                                 "",
		"SELECT count(damaged) AS a FROM loans":                                                                                                                                        "Covers every row of loans.",
		"SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY deposit) AS mid FROM loans":                                                                                                "Covers every row of loans.",
		"SELECT count(*) FILTER (WHERE damaged) AS n FROM loans WHERE damaged":                                                                                                         "Covers only rows where damaged is true.",
		"SELECT count(*) AS n, count(*) FILTER (WHERE insurer NOT IN ('Fen')) AS k FROM loans WHERE insurer IS NULL OR insurer <> 'Ark'":                                               "Covers only rows where insurer is not Ark or has no value. k is for rows where insurer is not Fen and insurer has a value.",
	} {
		_, card := readTurn("", ranQuery{statement, one("n", "78")})
		if got := card.basis(); got != want {
			t.Errorf("%s\nsays %q\nnot  %q", statement, got, want)
		}
	}
}

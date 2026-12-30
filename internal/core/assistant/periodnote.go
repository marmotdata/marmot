package assistant

import (
	"regexp"
	"strconv"
	"strings"
)

// currentDay is a statement that compares a column with the current day or moment, in the words SQL engines give it: today() and now() (ClickHouse, DuckDB, Postgres), CURRENT_DATE and CURRENT_TIMESTAMP (the standard), CURDATE() (MySQL), GETDATE() (SQL Server) and SYSDATE (Oracle, Snowflake). It may be wrapped, as in toDate(now()) or toStartOfMonth(today()). Only an equality or a lower bound counts: those are what find nothing when the day's data has not arrived, as daily tables load after the day ends.
var currentDay = regexp.MustCompile(`(?i)(?:^|[^<!])(?:=|>=|>)\s*(?:[a-z_][a-z0-9_]*\s*\(\s*)*(?:today\s*\(\s*\)|now\s*\(\s*\)|current_date\b|current_timestamp\b|curdate\s*\(\s*\)|getdate\s*\(\s*\)|sysdate\b)`)

// currentPeriodNote tells the model that a query on the current day found nothing, and what to do instead: qwen asked for date = today() of a table loaded once a day after the day ends, heard a sum of 0, and gave it as today's spend. Empty unless the statement is filtered on the current day and the result has no rows or only zeros and nulls, so a query that found something is never sent back.
func currentPeriodNote(statement string, card *QueryCard) fixedWords {
	if card == nil || !currentDay.MatchString(statement) || !emptyResult(card) {
		return ""
	}
	return "This query compared a date with the current day and found nothing: the data for today, or this period, may not have arrived yet. Unless the person asked about today only, query the latest day or period that has data, such as by finding max of the date column first, and say which day the figure is for."
}

// emptyResult is a result with no rows, or whose every value is zero, null or blank, as an aggregate over no rows is.
func emptyResult(card *QueryCard) bool {
	if card.RowCount == 0 {
		return true
	}
	if card.Truncated || len(card.Rows) == 0 || len(card.Rows) != card.RowCount {
		return false
	}
	for _, row := range card.Rows {
		for _, cell := range row {
			v := strings.ToLower(strings.TrimSpace(cell))
			if n, err := strconv.ParseFloat(v, 64); err == nil && n == 0 {
				continue
			}
			switch v {
			case "", "null", "\\n", "none", "nan":
			default:
				return false
			}
		}
	}
	return true
}

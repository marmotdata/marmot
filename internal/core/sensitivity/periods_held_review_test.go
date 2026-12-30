package sensitivity

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// SQL Server's format writes "June 15" for a lone M, and to_char writes the number itself for TM in Oracle and Snowflake, so neither is a period.
func TestReviewAFormatThatIsNoPeriod(t *testing.T) {
	for _, q := range []struct{ provider, by, kind string }{
		{"sql-server", "format(joined, 'M')", " date"},
		{"oracle", "to_char(joined, 'TM')", ""},
	} {
		customers := reviewTable("customers", "id"+q.kind, "joined"+q.kind)
		customers.MRN = strings.Replace(customers.MRN, "postgresql", q.provider, 1)
		s := "SELECT " + q.by + " AS period, count(*) AS n FROM customers GROUP BY " + q.by
		assert.NotEqual(t, Clean, reviewClass(t, s, "period,n", customers).Class, s)
	}
}

// People ask it politely and at the end of a sentence too.
func TestReviewDoNotShareInOtherPlacesOfASentence(t *testing.T) {
	for _, said := range []string{"Please do not share this table", "Finance numbers, do not share", "Internal use only - do not share"} {
		assert.True(t, sensitiveText(said), said)
	}
}

// A group by a customer's ID gives a row for each of them, whether or not the result shows the ID.
func TestReviewAGroupThatIsNotShownIsLookedAtToo(t *testing.T) {
	customers := reviewTable("customers", "id integer", "town text", "joined date", "spent numeric")
	for _, q := range []struct{ statement, columns string }{
		{"SELECT town, sum(spent) AS spent FROM customers GROUP BY town, id", "town,spent"},
		{"SELECT date_trunc('week', joined) AS week, town, sum(spent) AS spent FROM customers GROUP BY 1, 2, id", "week,town,spent"},
	} {
		assert.NotEqual(t, Clean, reviewClass(t, q.statement, q.columns, customers).Class, q.statement)
	}
}

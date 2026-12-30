package joinfinder

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// ids gives n uuids that are found nowhere else.
func ids(table, n int) []string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf("%08x-0000-4000-8000-%012x", table, i))
	}
	return out
}

// uuidSource is a source whose tables all have a uuid, a customer_id and a created_by that is of the users, and a run of it every day.
func uuidSource(tables, days int) (named, nameless, oldest int) {
	m := &memory{}
	customers, users := ids(1, 30), ids(2, 30)
	m.add("customers", "id", "id uuid", customers)
	m.add("users", "id", "id uuid", users)
	for i := range tables {
		m.add("t"+strings.Map(func(r rune) rune { return r - '0' + 'g' }, fmt.Sprint(i))+"q", "id", "id uuid", ids(i+3, 30), "customer_id uuid", customers, "created_by uuid", users)
	}
	d := &diary{last: map[string]int{}}
	for range days {
		d.tried(m, Limits{})
	}
	oldest = days
	for what, day := range d.last {
		if strings.HasSuffix(what, ".customer_id") {
			named, oldest = named+1, min(oldest, day)
		} else {
			nameless++
		}
	}
	return named, nameless, days - oldest
}

// What was counted is no longer told after 60 days, so in 60 days every column has to have its turn again.
func TestColumnsWithoutATableInTheirNameDoNotHoldBackTheRest(t *testing.T) {
	for _, tables := range []int{200, 350, 450, 600} {
		t.Run(fmt.Sprint(tables), func(t *testing.T) {
			named, nameless, oldest := uuidSource(tables, 80)
			t.Logf("%d tables: customer_id tried in %d, created_by in %d; the oldest customer_id is %d days old", tables, named, nameless, oldest)
			require.Equal(t, tables, named)
			require.Less(t, oldest, 60, "a join that is not counted again for 60 days is forgotten")
			require.Equal(t, tables, nameless, "80 runs of 400 statements are enough for each column many times over")
		})
	}
}

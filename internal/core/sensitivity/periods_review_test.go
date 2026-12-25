package sensitivity

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

// People are counted by month in the ways a person would write it, and by nothing finer than a week.
func TestReviewPeopleAreCountedByMonthAndNotByDay(t *testing.T) {
	customers := reviewTable("customers", "id integer", "first_name text", "plan text", "created_at timestamp", "date_of_birth date")
	for _, by := range []string{"date_trunc('month', created_at)", "extract(month FROM created_at)", "to_char(created_at, 'YYYY-MM')", "date_trunc('week', created_at)::date"} {
		s := "SELECT " + by + " AS period, plan, count(*) AS n FROM customers GROUP BY 1, 2 ORDER BY 1"
		assert.Equal(t, Clean, reviewClass(t, s, "period,plan,n", customers).Class, s)
	}
	for _, by := range []string{"date_trunc('day', created_at)", "created_at::date", "to_char(created_at, 'YYYY-MM-DD')", "extract(doy FROM created_at)", "date_trunc('month', date_of_birth)", "to_char(created_at, 'MM')||first_name"} {
		s := "SELECT " + by + " AS period, count(*) AS n FROM customers GROUP BY 1"
		assert.NotEqual(t, Clean, reviewClass(t, s, "period,n", customers).Class, s)
	}
}

// Many ask at once, of the same table and of more names than are kept.
func TestReviewManyAskAtOnce(t *testing.T) {
	orders := judged([]Asset{reviewTable("sales_order", "id integer", "customer_firstname text", "remarks text", "status text")})[0]
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 200 {
				meaningOf(fmt.Sprintf("name_%d_%d", g, i))
				assert.True(t, orders.tellsOnePerson(Column{Name: "remarks", Type: "text"}))
				assert.False(t, orders.tellsOnePerson(Column{Name: "status", Type: "text"}))
			}
		})
	}
	wg.Wait()
}

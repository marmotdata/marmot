package tablefacts

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A line is left out only for a join the statement makes itself, between these two tables on these columns.
func TestAJoinIsTakenForMadeOnlyBetweenTheseTwoTables(t *testing.T) {
	j := foundJoin("customer_id", "shop.customers")
	for what, statement := range map[string]string{
		"a table of the same name in another schema": "SELECT c.name, count(*) FROM shop.orders o JOIN crm.customers c ON c.id = o.customer_id GROUP BY 1",
		"the column of another table":                "SELECT c.name, sum(o.total) FROM shop.refunds r JOIN shop.customers c ON c.id = r.customer_id JOIN shop.orders o ON o.shop_id = r.shop_id GROUP BY 1",
		"a comment":                                  "SELECT c.name FROM shop.orders o JOIN shop.customers c ON c.id = o.id -- or is it c.id = o.customer_id",
		"a string":                                   "SELECT 'c.id = o.customer_id' FROM shop.orders o JOIN shop.customers c ON c.id = o.id",
	} {
		t.Run(what, func(t *testing.T) {
			assert.Len(t, Table{MRN: "mrn://asset/table/postgresql/db.shop.orders"}.WithJoins([]KnownJoin{j}).Lines(statement, Room), 1, statement)
		})
	}
}

// What the line that TestFiftyJoinsOfOneTable had before gives now.
func TestAJoinTheStatementMakesGivesItsPlaceToOthers(t *testing.T) {
	list := []KnownJoin{foundJoin("kabx_id", "shop.kabx"), foundJoin("kbcx_id", "shop.kbcx"), foundJoin("kbtx_id", "shop.kbtx")}
	got := Table{}.WithJoins(list).Lines("SELECT * FROM shop.hub h JOIN shop.kbtx b ON b.id = h.kbtx_id WHERE h.kbcx_id = 7 AND h.kabx_id = 1", Room)
	assert.Len(t, got, 2)
	for _, l := range got {
		assert.NotContains(t, l, "kbtx")
	}
}

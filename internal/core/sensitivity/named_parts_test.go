package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Only BigQuery reads dots within one pair of backquotes as parts. Elsewhere `shop.open` is one name with a dot in it, which can be a view beside the table open of shop.
func TestNamesAllIsNotCertainOfADotWithinAName(t *testing.T) {
	setting := func(string) (string, bool) { return "shop", true }
	for _, provider := range []string{"mysql", "mariadb", "clickhouse"} {
		open := []Asset{{MRN: "mrn://asset/table/" + provider + "/shop.open", Name: "open"}}
		assert.False(t, namesAll("SELECT v FROM `shop.open`", open, setting), provider)
	}
	open := []Asset{{MRN: "mrn://asset/table/bigquery/shop.sales.open", Name: "open"}}
	assert.True(t, namesAll("SELECT v FROM `shop.sales.open`", open, setting))
}

// What the source is set up with tells the capitals of its database and nothing of a schema called the same.
func TestNamesAllDoesNotTakeASchemaForTheDatabase(t *testing.T) {
	setting := func(key string) (string, bool) { return map[string]string{"database": "Shop"}[key], true }
	for _, provider := range []string{"cockroachdb", "risingwave"} {
		open := []Asset{{MRN: "mrn://asset/table/" + provider + "/shop.shop.open", Name: "open"}}
		assert.False(t, namesAll(`SELECT v FROM "Shop".open`, open, setting), provider)
		assert.True(t, namesAll(`SELECT v FROM "Shop".shop.open`, open, setting), provider)
	}
}

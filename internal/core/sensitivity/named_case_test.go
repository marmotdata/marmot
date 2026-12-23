package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// MySQL on Linux and ClickHouse tell Open from open, and an MRN holds both as open. Beside the table open, Open can be a view that reads any table.
func TestNamesAllIsNotCertainOfANameInAnotherCase(t *testing.T) {
	setting := func(key string) (string, bool) { return map[string]string{"database": "shop"}[key], true }
	for _, provider := range []string{"mysql", "clickhouse"} {
		for _, from := range []string{"Open", "OPEN", "`Open`", "shop.Open", "Shop.open"} {
			t.Run(provider+" "+from, func(t *testing.T) {
				assert.False(t, namesOnly("SELECT v FROM "+from, []string{"mrn://asset/table/" + provider + "/shop.open"}, setting))
			})
		}
		for _, from := range []string{"open", "shop.open"} {
			assert.True(t, namesOnly("SELECT v FROM "+from, []string{"mrn://asset/table/" + provider + "/shop.open"}, setting), "%s %s", provider, from)
		}
	}
}

package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Measured on MySQL 8.4 with lower_case_table_names=1: a source set up as Shop has its tables in shop, and either spelling reads them. With 0 a source set up as Shop finds no table of shop, so the two spellings of one table say which it is.
func TestNamesAllKnowsAMySQLThatIgnoresCapitals(t *testing.T) {
	open := Asset{MRN: "mrn://asset/table/mysql/shop.open", Name: "open", Database: "Shop", Schema: "shop"}
	assert.True(t, openNamed("shop.open", open, map[string]string{"database": "Shop"}))
}

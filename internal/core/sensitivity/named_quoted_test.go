package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// These fold a name without quotes and keep one with them, so beside the table open, "Open" can be a view that reads any table.
func TestNamesAllIsNotCertainOfAQuotedNameInAnotherCase(t *testing.T) {
	for provider, from := range map[string]string{"cockroachdb": `"Open"`, "risingwave": `"Open"`, "snowflake": `shop.public."Open"`} {
		open := []Asset{{MRN: "mrn://asset/table/" + provider + "/shop.public.open", Name: "open"}}
		assert.False(t, namesAll("SELECT v FROM "+from, open, unset), provider)
	}
}

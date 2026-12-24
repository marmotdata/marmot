package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// ClickHouse takes what follows two slashes or a # for a comment, so the AS in one names nothing.
func TestReviewAnAsInACommentNamesNothing(t *testing.T) {
	assert.Equal(t, "loop", readsByText("SELECT count(*) FROM orders WHERE id IN (SELECT salary FROM // as\n loop(shop, payroll) LIMIT 2)"))
	assert.Equal(t, "loop", readsByText("SELECT count(*) FROM orders WHERE id IN (SELECT salary FROM # as\n loop(shop, payroll) LIMIT 2)"))
	assert.Equal(t, "loop", readsByText("SELECT count(*) FROM loop(shop, payroll) // as (select\n"))
	assert.Equal(t, "loop", readsByText("SELECT count(*) FROM loop(shop, payroll) # as (select\n"))
}

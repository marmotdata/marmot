package sqlguard

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// These come with PostgreSQL's own extensions and act beyond the transaction they are called in, so that it is read only does not hold them.
func TestReviewFunctionsOfExtensionsThatAct(t *testing.T) {
	for _, s := range []string{
		"SELECT dblink_connect_u('c', 'dbname=shop')",
		"SELECT dblink_send_query('c', 'SELECT 1')",
		"SELECT heap_force_kill('orders'::regclass, ARRAY['(0,1)'::tid])",
	} {
		assert.Error(t, CheckReadOnly(s), s)
	}
}

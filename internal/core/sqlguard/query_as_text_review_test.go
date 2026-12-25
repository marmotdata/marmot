package sqlguard

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// PostgreSQL runs the query that these functions are given as text, so what it calls is called all the same.
func TestReviewAQueryGivenAsTextIsCheckedToo(t *testing.T) {
	for _, s := range []string{
		"SELECT query_to_xml('SELECT pg_sleep(3)', true, true, '')",
		"SELECT count(*) FROM ts_stat('SELECT to_tsvector(pg_sleep(3)::text)')",
	} {
		assert.Error(t, CheckReadOnly(s), s)
	}
}

package postgresql

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// PostgreSQL makes a cast to the multirange along with every range type, and nobody wrote its function.
func TestPlanIsCompleteForAColumnOfARangeType(t *testing.T) {
	for _, column := range []string{"during span", "during span_multirange"} {
		plan, _, err := planIn(t, "CREATE TYPE span AS RANGE (subtype = float8); CREATE TABLE held ("+column+");", "SELECT during FROM held")
		require.NoError(t, err, column)
		assert.False(t, plan.Incomplete, column)
	}
}

// A range compares its ends with what someone made for their type, which the range's own type does not show.
func TestPlanIsNotCompleteForARangeOverAMadeType(t *testing.T) {
	const setup = `CREATE TYPE pair AS (n int);
		CREATE FUNCTION compare(pair, pair) RETURNS int LANGUAGE plpgsql IMMUTABLE AS 'BEGIN PERFORM max(v) FROM shut; RETURN btrecordcmp($1, $2); END';
		CREATE OPERATOR CLASS pairs DEFAULT FOR TYPE pair USING btree AS
			OPERATOR 1 pg_catalog.<(record, record), OPERATOR 2 pg_catalog.<=(record, record), OPERATOR 3 pg_catalog.=(record, record),
			OPERATOR 4 pg_catalog.>=(record, record), OPERATOR 5 pg_catalog.>(record, record), FUNCTION 1 compare(pair, pair);
		CREATE TYPE span AS RANGE (subtype = pair); CREATE TABLE held (during span);`
	for _, column := range []string{"during span", "during span_multirange"} {
		plan, shut, err := planIn(t, setup+" DROP TABLE held; CREATE TABLE held ("+column+")", "SELECT during FROM held ORDER BY during")
		require.NoError(t, err, column)
		assert.True(t, plan.Incomplete || assert.ObjectsAreEqual([]string{shut}, plan.ReferencedMRNs), column)
	}
}

package neo4j

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Neo4j takes a character by its number only where the backslash before the u is not itself escaped.
func TestReviewABackslashBeforeAnotherBeginsNoCharacter(t *testing.T) {
	for _, s := range []string{
		"WITH '\\u0027 AS a LOAD CSV FROM \"file:///x.csv\" AS l RETURN l, 1 AS `\\\\u0060` //'",
		"WITH '\\u0027 AS a MATCH (n) DETACH DELETE n RETURN 1 AS `\\\\u0060` //'",
		"WITH '\\u0027 AS a LOAD CSV FROM \"file:///x.csv\" AS l RETURN l, 1 AS `\\\\\\\\u0060` //'",
	} {
		_, err := checkStatement(s)
		assert.ErrorIs(t, err, errReadOnly, s)
	}
	for _, s := range []string{`RETURN 'a\\u0027b' AS x`, `RETURN 'a\\' AS x, 'load' AS y`, `RETURN 'caf\u00e9' AS x`} {
		_, err := checkStatement(s)
		assert.NoError(t, err, s)
	}
}

// Neo4j reads USE in this too, and the plan has to name what lies in that database.
func TestReviewADatabaseNamedWithNumberedCharacters(t *testing.T) {
	for _, s := range []string{`U\u0053E other MATCH (n) RETURN n`, `US\u0045 other MATCH (n) RETURN n`} {
		c, err := checkStatement(s)
		if err != nil {
			assert.ErrorIs(t, err, errReadOnly, s)
			continue
		}
		require.NotNil(t, c)
		assert.Equal(t, "other", c.database, s)
	}
}

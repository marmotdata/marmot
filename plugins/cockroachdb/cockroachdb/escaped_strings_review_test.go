package cockroachdb

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// CockroachDB writes a string with an apostrophe as e'it\'s', which hides what stands between two of them. Not of the change under review.
func TestReviewACallBetweenEscapedStringsIsFound(t *testing.T) {
	for _, expr := range []string{
		`(e'\'' || read_payroll(id)) || e'\''`,
		`(name = e'\'') AND (read_payroll(id) = e'\'')`,
	} {
		assert.NotEmpty(t, opaqueCalls(expr), expr)
	}
}

package sqlguard

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// PostgreSQL takes a form feed and a vertical tab for blanks as well, so a schema before one is still the schema of the function after it.
func TestReviewASchemaIsKnownAcrossEveryBlank(t *testing.T) {
	for _, blank := range []string{" ", "\t", "\n", "\r", "\f", "\v"} {
		for _, s := range []string{"SELECT cron_.schedule('a', 'b')", "SELECT cron._schedule('a', 'b')", `SELECT "aws_lambda"_."invoke"('f', '{}')`} {
			s = strings.Replace(s, "_.", blank+".", 1)
			s = strings.Replace(s, "._", "."+blank, 1)
			assert.Error(t, CheckReadOnly(s), "%q", s)
		}
	}
}

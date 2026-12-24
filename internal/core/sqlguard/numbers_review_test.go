package sqlguard

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// SQL Server takes a blank outside ASCII for a blank and begins a word straight after a number, so each of these makes a table there.
func TestReviewNumbersAfterABlankOutsideASCII(t *testing.T) {
	for _, s := range []string{"SELECT a =\u00a01INTO made", "SELECT a =\u30001INTO made", "SELECT a =\u00a02.5E3INTO made", "SELECT a =\u00a00x1FINTO made", "SELECT a =\u00a01\u00a0INTO made", "SELECT a = 2.5E3INTO\u00a0made", "SELECT a = 0x1FINTO\u00a0made"} {
		assert.Error(t, CheckReadOnly(s), "%q", s)
	}
	for _, s := range []string{"SELECT a\u00a0= 1, b\u00a0= 2.5E3 FROM t", "SELECT 1\u00a0AS a", "SELECT total\u00a01 FROM t"} {
		assert.NoError(t, CheckReadOnly(s), "%q", s)
	}
}

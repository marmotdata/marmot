package duckdb

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// DuckDB runs these as one statement, and an empty one does nothing.
func TestReviewSemicolonsAtTheEnd(t *testing.T) {
	for _, s := range []string{"SELECT 1;", "SELECT 1;;", "SELECT 1; ;", "SELECT 1;/* done */;", "SELECT 1; -- done\n;", "SELECT 1;\u00a0;", "SELECT ';;';;;"} {
		assert.NoError(t, allowed(s), s)
	}
	for _, s := range []string{"SELECT 1;;SELECT 2", "SELECT 1;;SELECT 2;", "SELECT 1; ; COPY t TO 'x'", ";;", ";SELECT 1"} {
		assert.Error(t, allowed(s), s)
	}
}

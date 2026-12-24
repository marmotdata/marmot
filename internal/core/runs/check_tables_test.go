package runs

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestChecksTables(t *testing.T) {
	on, off := true, false
	assert.True(t, (&Schedule{Queryable: true}).ChecksTables(), "nobody chose")
	assert.False(t, (&Schedule{}).ChecksTables(), "the default opens no source")
	assert.True(t, (&Schedule{Queryable: true, CheckTables: &on}).ChecksTables())
	assert.False(t, (&Schedule{Queryable: true, CheckTables: &off}).ChecksTables())
	assert.False(t, (&Schedule{CheckTables: &on}).ChecksTables(), "a source that answers no queries is asked none")
}

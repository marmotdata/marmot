package timescale

import (
	"fmt"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestTableKeys_BoundsWhatOneTableLists(t *testing.T) {
	attached := func(keys tableKeys) map[string]any {
		mrn := "orders"
		a := pluginsdk.Asset{MRN: &mrn, Metadata: map[string]any{}}
		keys.attach([]pluginsdk.Asset{a})
		return a.Metadata
	}

	many := tableKeys{}
	for i := range maxForeignKeys + 3 {
		many["orders"] = append(many["orders"], tableKey{Name: fmt.Sprintf("fk_%03d", i)})
	}
	assert.Len(t, attached(many)["foreign_keys"], maxForeignKeys)
	assert.Equal(t, maxForeignKeys+3, attached(many)["foreign_key_count"])
	assert.Empty(t, attached(tableKeys{}), "a table without keys says nothing about them")
}

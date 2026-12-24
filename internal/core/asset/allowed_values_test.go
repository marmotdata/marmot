package asset

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValuesListedForTheFirstTimeAreNoChangeOfSchema(t *testing.T) {
	const (
		plain  = `[{"column_name":"status","data_type":"text"},{"column_name":"id","data_type":"integer"}]`
		listed = `[{"column_name":"status","data_type":"text","allowed_values":["a","b"]},{"column_name":"id","data_type":"integer"}]`
		fewer  = `[{"column_name":"status","data_type":"text","allowed_values":["a"]},{"column_name":"id","data_type":"integer"}]`
		other  = `[{"column_name":"status","data_type":"varchar","allowed_values":["a","b"]},{"column_name":"id","data_type":"integer"}]`
	)
	for name, c := range map[string]struct {
		old, now string
		changed  bool
	}{
		"the same":                   {plain, plain, false},
		"listed for the first time":  {plain, listed, false},
		"another list":               {listed, fewer, true},
		"no list any more":           {listed, plain, true},
		"listed and of another type": {plain, other, true},
		"no list of columns":         {`{"a":1}`, `{"allowed_values":1}`, true},
	} {
		got := detectChangedFields(&Asset{Schema: map[string]string{"columns": c.old}}, &UpdateInput{Schema: map[string]string{"columns": c.now}})
		assert.Equal(t, c.changed, len(got) > 0, name)
	}
}

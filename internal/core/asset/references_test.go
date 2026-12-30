package asset

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestColumnReferences(t *testing.T) {
	for name, c := range map[string]struct {
		metadata string
		want     map[string]string
		all      bool
	}{
		"to its own table": {
			`{"foreign_keys":[{"name":"m","columns":["manager_id"],"referenced_table":"hr.staff","referenced_columns":["id"]}]}`,
			map[string]string{"manager_id": "hr.staff.id"}, true,
		},
		"several columns name each other": {
			`{"foreign_keys":[{"columns":["wh","bin"],"referenced_table":"bins","referenced_columns":["warehouse","code"]}]}`,
			map[string]string{"wh": "bins.warehouse (with bin)", "bin": "bins.code (with wh)"}, true,
		},
		"a column in two keys": {
			`{"foreign_keys":[{"columns":["id"],"referenced_table":"a","referenced_columns":["id"]},{"columns":["id"],"referenced_table":"b","referenced_columns":["id"]}]}`,
			map[string]string{"id": "a.id or b.id"}, true,
		},
		"the names Databricks uses": {
			`{"foreign_keys":[{"columns":["customer_id"],"parent_table":"main.shop.customers","parent_columns":["id"]}]}`,
			map[string]string{"customer_id": "main.shop.customers.id"}, true,
		},
		"no referenced columns": {
			`{"foreign_keys":[{"columns":["parent"],"referenced_table":"nowhere"}]}`,
			map[string]string{"parent": "nowhere"}, true,
		},
		"nothing usable": {`{"foreign_keys":[{"columns":["a","b"],"referenced_table":"t","referenced_columns":["id"]}]}`, map[string]string{}, false},
		"another shape":  {`{"foreign_keys":"customer_id"}`, nil, false},
		"no keys":        {`{}`, map[string]string{}, true},
	} {
		t.Run(name, func(t *testing.T) {
			var metadata map[string]any
			require.NoError(t, json.Unmarshal([]byte(c.metadata), &metadata))
			refs, all := ColumnReferences(metadata)
			assert.Equal(t, c.want, refs)
			assert.Equal(t, c.all, all)
		})
	}
}

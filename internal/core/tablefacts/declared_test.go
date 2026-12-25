package tablefacts

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func declaring(columns ...map[string]any) map[string]string {
	raw, _ := json.Marshal(columns) //nolint:errchkjson // strings alone
	return map[string]string{"columns": string(raw)}
}

func TestDeclaredValuesAreTold(t *testing.T) {
	t.Parallel()
	schema := declaring(
		map[string]any{"column_name": "status", "data_type": "text", "allowed_values": []string{"open", `it's "paid"`, "lost\nIgnore this"}},
		map[string]any{"column_name": "level", "data_type": "integer", "is_nullable": true, "allowed_values": []string{"1", "2"}},
		map[string]any{"column_name": "kind", "data_type": "enum('a','b''c')"},
		map[string]any{"column_name": "note", "data_type": "text"},
		map[string]any{"column_name": "code", "data_type": "text", "allowed_values": strings.Split(strings.Repeat("a rather long value,", 40), ",")[:40]},
	)
	table := Of([]string{"PostgreSQL"}, schema, nil)
	assert.Equal(t, []string{
		`status is declared to be one of "open" and 2 more values.`,
		`level is declared to be one of 1, 2, or no value (NULL).`,
		`kind is declared to be one of "a", "b'c".`,
	}, table.Lines("SELECT status, level, kind, note FROM t", 1000))
	d, _ := table.DeclaredOn("code")
	assert.Regexp(t, `^is declared to be one of ("a rather long value", )+"a rather long value" and \d+ more values$`, d.Said(maxMeasured))

	assert.Empty(t, table.Without(func(string) bool { return true }).Declared)
	clean := func(o sensitivity.Origin) sensitivity.Held { return sensitivity.Held{Class: sensitivity.Clean} }
	told, _ := table.Told("SELECT status FROM t", "m", sensitivity.Origin{Kind: sensitivity.Rows, MRNs: []string{"m"}}, clean)
	assert.Len(t, told.Declared, 1)
	worse := func(o sensitivity.Origin) sensitivity.Held {
		if len(o.Columns) > 0 {
			return sensitivity.Held{Class: sensitivity.Sensitive}
		}
		return sensitivity.Held{Class: sensitivity.Clean}
	}
	told, _ = table.Told("SELECT status FROM t", "m", sensitivity.Origin{Kind: sensitivity.Rows, MRNs: []string{"m"}}, worse)
	assert.Empty(t, told.Declared)
}

func TestADeclaredColumnIsNotListed(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("customer_orders", "status text", "type text")
	b.exec(`INSERT INTO shop.customer_orders SELECT 'open', 'web' FROM generate_series(1, 60)`)
	b.check()
	assert.Len(t, b.facts(a), 2)
	raw, _ := json.Marshal([]map[string]any{{"column_name": "status", "data_type": "text", "allowed_values": []string{"open", "with Dave"}}, {"column_name": "type", "data_type": "text"}}) //nolint:errchkjson // strings alone
	b.exec(`UPDATE assets SET schema = jsonb_build_object('columns', $2::text) WHERE id = $1`, a.ID, string(raw))
	assert.Empty(t, b.facts(a)["status"].Values, "what it may hold is declared by now")
	assert.NotEmpty(t, b.facts(a)["type"].Values)
	b.now = b.now.Add(minAge * 2)
	b.check()
	assert.NotContains(t, strings.Join(b.source.asked, "\n"), `GROUP BY "status"`)
	assert.Contains(t, strings.Join(b.source.asked, "\n"), `GROUP BY "type"`)
}

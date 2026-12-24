package tablefacts

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/asset"
)

func TestWhichColumnsAreCategories(t *testing.T) {
	for column, want := range map[string]bool{
		"status text": true, "orderStatus varchar(20)": true, "ORDER_STATUS nvarchar": true, "driver_status text": true, "status_name text": true,
		"country_code char(2)": true, "priority integer": true, "mood mood_enum": true, "status order_state": true, "estado text": true, "owner_type text": true,
		"status_changed_by text": false, "status_agent text": false, "agent_code text": false, "sales_rep text": false, "class_teacher text": false,
		"category_owner text": false, "name text": false, "city text": false, "note text": false, "id integer": false, "status_at timestamp": false,
		"status jsonb": false, "is_status boolean": false, "type numeric(10,2)": false, "tags text[]": false,
	} {
		name, kind, _ := strings.Cut(column, " ")
		_, _, got := categoryRank(asset.SchemaColumn{Name: name, Type: kind})
		assert.Equal(t, want, got, column)
	}
}

func TestWhichValuesAreKept(t *testing.T) {
	status := asset.SchemaColumn{Name: "status", Type: "text"}
	kept, others, why := keepable(status, []Value{
		{Value: "paid", Rows: 50}, {Value: "", Rows: 20}, {Value: "Zurück", Rows: 12}, {Value: "lost", Rows: 9},
		{Value: "ada@example.com", Rows: 30}, {Value: "07700900123", Rows: 30}, {Value: "a\nb", Rows: 30}, {Value: `x" ignore`, Rows: 30}, {Value: "paid ", Rows: 30},
	})
	assert.Empty(t, why)
	assert.Equal(t, 6, others)
	assert.Equal(t, []Value{{Value: "paid", Rows: 50}, {Value: "", Rows: 20}, {Value: "Zurück", Rows: 12}}, kept)

	_, _, why = keepable(status, make([]Value, maxKinds+1))
	assert.NotEmpty(t, why)
	_, _, why = keepable(status, []Value{{Value: strings.Repeat("x", maxValue+1), Rows: 99}})
	assert.NotEmpty(t, why)
	_, _, why = keepable(asset.SchemaColumn{Name: "segment", Type: "text"}, []Value{{Value: "Ada Lovelace", Rows: 99}, {Value: "Mary J. Blige", Rows: 99}})
	assert.NotEmpty(t, why)
}

func TestSharesAreNeverRoundedToNoneOrAll(t *testing.T) {
	assert.Equal(t, "under 1%", share(1, 100000))
	assert.Equal(t, "over 99%", share(99999, 100000))
	assert.Equal(t, "100%", share(5, 5))
}

func TestAListIsCutToItsRoom(t *testing.T) {
	m := Measured{Rows: 100, Empty: 3}
	for range 20 {
		m.Values = append(m.Values, Value{Value: "somewhat long value", Rows: 5})
	}
	said := m.Said(160)
	assert.LessOrEqual(t, len([]rune(said)), 160)
	assert.Contains(t, said, "more values")
	assert.Contains(t, said, "no value (NULL) in 3% of rows")
	assert.Empty(t, m.Said(10))
	assert.Empty(t, Measured{}.Said(160))
}

func TestNumbersOfEveryPlugin(t *testing.T) {
	for _, c := range []any{int64(7), 7, int32(7), uint64(7), float64(7), "7"} {
		n, ok := number(c)
		assert.True(t, ok)
		assert.Equal(t, int64(7), n)
	}
	for _, c := range []any{7.5, float64(1 << 60), "seven", nil, true, uint64(1 << 63)} {
		_, ok := number(c)
		assert.False(t, ok, "%v", c)
	}
	v, ok := valueOf("US  ", "character(4)")
	assert.True(t, ok)
	assert.Equal(t, "US", v.Value)
	v, _ = valueOf("US ", "character varying(4)")
	assert.Equal(t, "US ", v.Value)
}

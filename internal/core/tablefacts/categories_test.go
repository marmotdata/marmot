package tablefacts

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func TestWhichColumnsAreCategories(t *testing.T) {
	t.Parallel()
	for column, want := range map[string]bool{
		"status text": true, "orderStatus varchar(20)": true, "ORDER_STATUS nvarchar": true, "driver_status text": true,
		"country_code char(2)": true, "priority integer": true, "status status_enum": true, "immigration_status enum('a')": false, "status order_state": true, "estado text": true, "owner_type text": true,
		"status_name text": false, "mood mood_enum": false, "status_changed_by text": false, "status_agent text": false, "agent_code text": false, "sales_rep text": false, "class_teacher text": false,
		"category_owner text": false, "name text": false, "city text": false, "note text": false, "id integer": false, "status_at timestamp": false,
		"status jsonb": false, "is_status boolean": false, "type numeric(10,2)": false, "tags text[]": false,
	} {
		name, kind, _ := strings.Cut(column, " ")
		_, got := categoryRank(asset.SchemaColumn{Name: name, Type: kind})
		assert.Equal(t, want, got, column)
	}
}

func TestWhichValuesAreKept(t *testing.T) {
	t.Parallel()
	kept, others, why := keepable([]Value{
		{Value: "paid", Rows: 50}, {Value: "", Rows: 20}, {Value: "Zurück", Rows: 12}, {Value: "lost", Rows: 9},
		{Value: "ada@example.com", Rows: 30}, {Value: "07700900123", Rows: 30}, {Value: "a\nb", Rows: 30}, {Value: `x" ignore`, Rows: 30}, {Value: "paid ", Rows: 30},
	}, minShared, maxKinds)
	assert.Empty(t, why)
	assert.Equal(t, 6, others)
	assert.Equal(t, []Value{{Value: "paid", Rows: 50}, {Value: "", Rows: 20}, {Value: "Zurück", Rows: 12}}, kept)

	_, _, why = keepable(make([]Value, maxKinds+1), minShared, maxKinds)
	assert.NotEmpty(t, why)
	_, _, why = keepable([]Value{{Value: strings.Repeat("x", maxValue+1), Rows: 99}}, minShared, maxKinds)
	assert.NotEmpty(t, why)
}

func TestSharesAreNeverRoundedToNoneOrAll(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "under 1%", share(1, 100000))
	assert.Equal(t, "over 99%", share(99999, 100000))
	assert.Equal(t, "100%", share(5, 5))
}

func TestAListIsCutToItsRoom(t *testing.T) {
	t.Parallel()
	m := Measured{Rows: 100, Empty: 3, Source: "warehouse"}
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
	t.Parallel()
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

func TestWhichTablesAboutPeopleAreCounted(t *testing.T) {
	t.Parallel()
	for name, want := range map[string][]string{
		"orders":              {"status", "note", "grade"},
		"customer_orders":     {"status"},
		"user_subscriptions":  {"status"},
		"members":             {"status"},
		"contacts":            {"status"},
		"employees":           {"status"},
		"employee_reviews":    nil,
		"employee_leave":      {"status"},
		"leads":               {"status"},
		"sales_leads":         {"status"},
		"drivers":             nil,
		"commission_payouts":  nil,
		"child_products":      nil,
		"driver_updates":      {"status", "note", "grade"},
		"lab_equipment":       {"status", "note", "grade"},
		"sick_leave":          nil,
		"employee_payroll":    nil,
		"hr_employees":        nil,
		"customer_patients":   nil,
		"member_health":       nil,
		"member_vaccinations": nil,
		"member_illness":      nil,
		"contact_diagnosis":   nil,
		"patients":            nil,
		"staff":               nil,
	} {
		a := &asset.Asset{Name: &name, Schema: schemaOf("status text", "note text", "grade text")}
		var got []string
		for _, c := range measurable(a, &table{Asset: sensitivity.Describe(a, nil, nil)}) {
			got = append(got, c.Name)
		}
		assert.ElementsMatch(t, want, got, name)
	}
	name := "customer_orders"
	for _, schema := range []string{"hr", "payroll", "clinic"} {
		a := &asset.Asset{Name: &name, Schema: schemaOf("status text"), Metadata: map[string]any{"schema": schema}}
		assert.Empty(t, measurable(a, &table{Asset: sensitivity.Describe(a, nil, nil)}), schema)
	}
	a := &asset.Asset{Name: &name, Schema: schemaOf("status text"), Tags: []string{"pii"}}
	assert.Empty(t, measurable(a, &table{Asset: sensitivity.Describe(a, nil, nil)}))
}

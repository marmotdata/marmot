package iglu

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The names below are the examples in Snowplow's "How schema definitions translate to the warehouse" reference: com.example/button_press and com.example/user at 1-0-0.
func TestWarehouseTargetsFollowSnowplowNaming(t *testing.T) {
	buttonPress := schemaFamily{Vendor: "com.example", Name: "button_press", Format: "jsonschema"}
	v100 := []schemaVer{{1, 0, 0}}
	tests := []struct {
		name string
		w    WarehouseConfig
		f    schemaFamily
		vs   []schemaVer
		want []warehouseTarget
	}{
		{
			name: "redshift gives each schema and model its own table in the atomic schema",
			w:    WarehouseConfig{Technology: "redshift", Database: "snowplow", Schema: "atomic"},
			f:    buttonPress, vs: v100,
			want: []warehouseTarget{{MRN: "mrn://asset/table/redshift/snowplow.atomic.com_example_button_press_1", Provider: "Redshift", Table: "com_example_button_press_1"}},
		},
		{
			name: "redshift user entity",
			w:    WarehouseConfig{Technology: "redshift", Database: "snowplow", Schema: "atomic", Zone: "rs"},
			f:    schemaFamily{Vendor: "com.example", Name: "user", Format: "jsonschema"}, vs: v100,
			want: []warehouseTarget{{MRN: "mrn://asset/table/redshift@rs/snowplow.atomic.com_example_user_1", Provider: "Redshift", Table: "com_example_user_1"}},
		},
		{
			name: "redshift has a table per model, and revisions share it",
			w:    WarehouseConfig{Technology: "redshift", Database: "dev", Schema: "atomic"},
			f:    buttonPress, vs: []schemaVer{{1, 0, 0}, {1, 1, 0}, {2, 0, 0}},
			want: []warehouseTarget{
				{MRN: "mrn://asset/table/redshift/dev.atomic.com_example_button_press_1", Provider: "Redshift", Table: "com_example_button_press_1"},
				{MRN: "mrn://asset/table/redshift/dev.atomic.com_example_button_press_2", Provider: "Redshift", Table: "com_example_button_press_2"},
			},
		},
		{
			name: "bigquery loader 2 names columns of events by model",
			w:    WarehouseConfig{Technology: "bigquery", Database: "acme-analytics", Schema: "atomic"},
			f:    buttonPress, vs: []schemaVer{{1, 0, 0}, {1, 0, 1}},
			want: []warehouseTarget{{MRN: "mrn://asset/table/bigquery/acme-analytics.atomic.events", Provider: "BigQuery", Table: "events",
				Columns: []string{"unstruct_event_com_example_button_press_1", "contexts_com_example_button_press_1"}}},
		},
		{
			name: "bigquery legacy column names carry the full version",
			w:    WarehouseConfig{Technology: "bigquery", Database: "p", Schema: "atomic", LegacyColumnNames: true},
			f:    schemaFamily{Vendor: "com.example", Name: "user", Format: "jsonschema"}, vs: []schemaVer{{1, 0, 0}, {1, 0, 1}},
			want: []warehouseTarget{{MRN: "mrn://asset/table/bigquery/p.atomic.events", Provider: "BigQuery", Table: "events",
				Columns: []string{"unstruct_event_com_example_user_1_0_0", "contexts_com_example_user_1_0_0", "unstruct_event_com_example_user_1_0_1", "contexts_com_example_user_1_0_1"}}},
		},
		{
			name: "snowflake upper-cases unquoted identifiers",
			w:    WarehouseConfig{Technology: "snowflake", Database: "snowplow", Schema: "atomic", Zone: "prod"},
			f:    buttonPress, vs: v100,
			want: []warehouseTarget{{MRN: "mrn://asset/table/snowflake@prod/snowplow.atomic.events", Provider: "Snowflake", Table: "EVENTS",
				Columns: []string{"UNSTRUCT_EVENT_COM_EXAMPLE_BUTTON_PRESS_1", "CONTEXTS_COM_EXAMPLE_BUTTON_PRESS_1"}}},
		},
		{
			name: "databricks lands in unity catalog",
			w:    WarehouseConfig{Technology: "databricks", Database: "main", Schema: "atomic"},
			f:    buttonPress, vs: v100,
			want: []warehouseTarget{{MRN: "mrn://asset/table/unity-catalog/main.atomic.events", Provider: "Unity Catalog", Table: "events",
				Columns: []string{"unstruct_event_com_example_button_press_1", "contexts_com_example_button_press_1"}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, warehouseTargets(tt.w, tt.f, tt.vs))
		})
	}
	assert.Nil(t, warehouseTargets(WarehouseConfig{}, buttonPress, v100))
}

func TestSnakeCase(t *testing.T) {
	for in, want := range map[string]string{
		"com.example":                    "com_example",
		"button_press":                   "button_press",
		"lastName":                       "last_name",
		"com.snowplowanalytics.snowplow": "com_snowplowanalytics_snowplow",
		"addToCart":                      "add_to_cart",
		"HTTPRequest":                    "http_request",
		"com.acme-corp":                  "com_acme_corp",
		"web_page2Load":                  "web_page2_load",
	} {
		assert.Equal(t, want, snakeCase(in), in)
	}
}

func TestWarehouseConfigValidate(t *testing.T) {
	w := WarehouseConfig{Technology: " Snowflake ", Database: "SNOWPLOW"}
	require.NoError(t, w.validate())
	assert.Equal(t, "snowflake", w.Technology)
	assert.Equal(t, "atomic", w.Schema)

	for _, bad := range []WarehouseConfig{
		{Database: "x"},
		{Technology: "oracle", Database: "x"},
		{Technology: "redshift"},
		{Technology: "snowflake", Database: "x", LegacyColumnNames: true},
	} {
		assert.Error(t, bad.validate(), "%+v", bad)
	}
	empty := WarehouseConfig{}
	assert.NoError(t, empty.validate())
}

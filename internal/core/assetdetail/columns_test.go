package assetdetail

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const orderColumns = `[{"column_name":"order_id","data_type":"int"},{"column_name":"customer_email","data_type":"text"},{"column_name":"total","data_type":"numeric"},{"column_name":"shipping.city","data_type":"text"}]`

func TestAFieldIsPlacedWhereTheAssetHasIt(t *testing.T) {
	table := map[string]string{"columns": orderColumns, "indexes": `[{"name":"orders_total_idx","columns":["total"]}]`}
	avro := map[string]string{
		"key":   `{"type":"record","name":"Key","fields":[{"name":"id","type":"string"}]}`,
		"value": `{"type":"record","name":"Order","fields":[{"name":"id","type":"string"},{"name":"customer","type":{"type":"record","name":"C","fields":[{"name":"email","type":"string"}]}}]}`,
	}
	for name, c := range map[string]struct {
		schema            map[string]string
		key, path         string
		want, refusedWith string
	}{
		"a column under its key":            {schema: table, key: "columns", path: "total", want: "columns"},
		"with no key":                       {schema: table, path: "total", want: "columns"},
		"with a key it does not have":       {schema: table, key: "public", path: "total", want: "columns"},
		"a letter wrong":                    {schema: table, path: "totl", refusedWith: "Did you mean total?"},
		"other capitals":                    {schema: table, key: "columns", path: "Order_ID", refusedWith: "Did you mean order_id"},
		"part of a name":                    {schema: table, path: "email", refusedWith: "Did you mean customer_email?"},
		"like none":                         {schema: map[string]string{"columns": orderColumns}, path: "warehouse", refusedWith: "The columns are customer_email, order_id, shipping.city, total."},
		"dots in its name":                  {schema: table, key: "columns", path: "shipping.city", want: "columns"},
		"as the schema tab names it":        {schema: table, key: "columns", path: "city", want: "columns"},
		"nested":                            {schema: avro, key: "value", path: "customer.email", want: "value"},
		"nested with no key":                {schema: avro, path: "customer.email", want: "value"},
		"in both of its schemas":            {schema: avro, path: "id", want: ""},
		"in the other of its schemas":       {schema: avro, key: "key", path: "customer", refusedWith: "The columns are id."},
		"properties":                        {schema: map[string]string{"json_schema": `{"type":"object","properties":{"id":{"type":"string"}}}`}, path: "ids", refusedWith: "Did you mean id?"},
		"properties from elsewhere":         {schema: map[string]string{"json_schema": `{"allOf":[{"$ref":"#/x"}],"properties":{"id":{}}}`}, path: "name", want: ""},
		"a key for each column":             {schema: map[string]string{"month": `{"type":"DATE"}`, "mrr_gbp": "NUMERIC"}, path: "month", want: ""},
		"a key for each column, but not it": {schema: map[string]string{"month": `{"type":"DATE"}`, "mrr_gbp": "NUMERIC"}, path: "mrr", refusedWith: "Did you mean mrr_gbp?"},
		"text that is no list":              {schema: map[string]string{"value": "syntax = \"proto3\";\nmessage Order { string id = 1; }"}, path: "anything", want: ""},
		"a view's SQL":                      {schema: map[string]string{"definition": "select id from orders"}, path: "anything", want: ""},
		"no schema":                         {path: "anything", key: "columns", want: "columns"},
		"an empty list":                     {schema: map[string]string{"columns": "[]"}, path: "anything", key: "columns", want: "columns"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := PlaceField(c.schema, c.key, c.path)
			if c.refusedWith != "" {
				require.ErrorIs(t, err, ErrInvalidInput)
				assert.Contains(t, err.Error(), c.refusedWith)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
}

func TestANoteOnAColumnTheAssetDoesNotHaveIsRefused(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by, schema) VALUES
		('a1', 'orders', 'mrn://asset/table/postgres/orders', 'Table', '{postgres}', 'ada', jsonb_build_object('columns', $1::text)),
		('a2', 'bare', 'mrn://asset/table/postgres/bare', 'Table', '{postgres}', 'ada', '{}')`, orderColumns)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, pii) VALUES ('a1', 'columns', 'dropped_since', true), ('a1', '', 'total', true)`)
	require.NoError(t, err)
	s := NewStore(db)
	note, no := "In grams", false
	set := func(asset, key, path string) error {
		return s.SetFieldAnnotation(t.Context(), asset, FieldAnnotationInput{Schema: key, Path: path, Description: &note}, "ada")
	}
	require.ErrorIs(t, set("a1", "", "order"), ErrInvalidInput)
	require.NoError(t, set("a1", "", "order_id"))
	require.NoError(t, set("a1", "", "total"))
	require.NoError(t, set("a2", "", "weight"))
	require.NoError(t, s.SetFieldAnnotation(t.Context(), "a1", FieldAnnotationInput{Schema: "columns", Path: "dropped_since", PII: &no}, "ada"), "markers on a column that is gone can be cleared")
	got, err := s.ListFieldAnnotations(t.Context(), "a1")
	require.NoError(t, err)
	at := map[string]string{}
	for _, a := range got {
		at[a.Path] = a.Schema
	}
	assert.Equal(t, map[string]string{"order_id": "columns", "total": ""}, at, "a note is kept where the schema shows it, and markers that were there stay under their key")
}

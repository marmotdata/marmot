package dremio

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDottedPathRoundTrip(t *testing.T) {
	for _, path := range [][]string{
		{"analytics", "orders"},
		{"@marmot", "scratch"},
		{"s3", "kelp-landing", "2026.parquet"},
		{"pg", `odd "name"`, "x y"},
	} {
		got, ok := splitDotted(dottedPath(path))
		assert.True(t, ok, dottedPath(path))
		assert.Equal(t, path, got)
		q, ok := splitDotted(qualifiedName(path))
		assert.True(t, ok)
		assert.Equal(t, path, q)
	}
	assert.Equal(t, `s3."2026.parquet"`, dottedPath([]string{"s3", "2026.parquet"}))
	assert.Equal(t, `"a"."b"`, qualifiedName([]string{"a", "b"}))
}

func TestSplitDottedRefusals(t *testing.T) {
	for _, s := range []string{"", ".a", "a.", "a..b", `"a`, `"a"b`, `a"b"`} {
		_, ok := splitDotted(s)
		assert.False(t, ok, s)
	}
}

func TestSplitDatasetList(t *testing.T) {
	got, ok := splitDatasetList(`[shop_pg.sales.orders, analytics.orders_enriched, s3."a, b.csv"]`)
	assert.True(t, ok)
	assert.Equal(t, [][]string{{"shop_pg", "sales", "orders"}, {"analytics", "orders_enriched"}, {"s3", "a, b.csv"}}, got)
	got, ok = splitDatasetList("[]")
	assert.True(t, ok)
	assert.Empty(t, got)
	_, ok = splitDatasetList("shop_pg.sales.orders")
	assert.False(t, ok)
}

func TestFieldTypeString(t *testing.T) {
	p, s := 10, 2
	assert.Equal(t, "DECIMAL(10, 2)", fieldType{Name: "DECIMAL", Precision: &p, Scale: &s}.String())
	assert.Equal(t, "STRUCT<a: INTEGER, b: LIST<VARCHAR>>", fieldType{Name: "STRUCT", SubSchema: []field{
		{Name: "a", Type: fieldType{Name: "INTEGER"}},
		{Name: "b", Type: fieldType{Name: "LIST", SubSchema: []field{{Name: "$data$", Type: fieldType{Name: "VARCHAR"}}}}},
	}}.String())
	assert.Equal(t, "TIMESTAMP", fieldType{Name: "TIMESTAMP"}.String())
}

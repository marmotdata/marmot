package spline

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHonestURIsKeepTheirAssets(t *testing.T) {
	for uri, want := range map[string][]string{
		"s3://b/x@v1": {"b"}, "s3://b/ana@home/x": {"b"}, "s3a://b/a b/c#1?x;y": {"b"}, "gs://b/year=2024/x:1": {"b"},
		"abfss://raw@store.dfs.core.windows.net/x@v1": {"raw"},
		"hive://shop/orders":                          {"shop", "orders"}, "hive:shop.orders": {"shop", "orders"}, "shop.orders": {"shop", "orders"},
		"delta:/srv/ana@home/orders": {"orders"}, "delta://b/tables/orders@v1": {"orders@v1"},
		"jdbc:postgresql://h:5432/shop:public.orders":            {"shop", "public", "orders"},
		"jdbc:postgresql://u:p4ss@h/shop:public.orders?user=a@b": {"shop", "public", "orders"},
		"jdbc:sqlserver://h;databaseName=shop:dbo.orders":        {"shop", "dbo", "orders"},
	} {
		ref, ok := parseDataSourceURI(uri)
		assert.True(t, ok, uri)
		assert.Equal(t, want, ref.Path, uri)
	}
}

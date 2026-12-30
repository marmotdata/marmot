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
		`jdbc:postgresql://h:5432/shop:public."or@ders"`:         {"shop", "public", `"or@ders"`},
		`jdbc:postgresql://u:p4ss@h:5432/shop:public."or@ders"`:  {"shop", "public", `"or@ders"`},
		`jdbc:postgresql://h/shop:public."or @ders"`:             {"shop", "public", `"or @ders"`},
		"jdbc:postgresql://h/shop:or@ders":                       {"shop", "public", "or@ders"},
		`jdbc:postgresql://h/shop?table="or@ders"`:               {"shop", "public", `"or@ders"`},
		"jdbc:oracle:thin:u/p4ss@//h:1521/shop:hr.or@ders":       {"shop", "hr", "or@ders"},
		"jdbc:oracle:thin:@//h:1521/shop:hr.or@ders":             {"shop", "hr", "or@ders"},
		"jdbc:oracle:thin:@h:1521/shop:hr.orders":                {"shop", "hr", "orders"},
		"jdbc:oracle:thin:@h/shop:hr.or@ders":                    {"shop", "hr", "or@ders"},
		"jdbc:oracle:thin:u/p4ss@h:1521/shop:hr.orders":          {"shop", "hr", "orders"},
		"jdbc:oracle:thin:u/p4/ss@h:1521/shop:hr.orders":         {"shop", "hr", "orders"},
		"jdbc:oracle:thin:u/p4ss@h:1521/shop?table=hr.or@ders":   {"shop", "hr", "or@ders"},
		"jdbc:sqlserver://h;databaseName=shop:dbo.or@ders":       {"shop", "dbo", "or@ders"},
	} {
		ref, ok := parseDataSourceURI(uri)
		assert.True(t, ok, uri)
		assert.Equal(t, want, ref.Path, uri)
	}
}

func TestAPasswordInAnAddressNamesNoTable(t *testing.T) {
	for _, uri := range []string{
		"jdbc:postgresql://u:pw/x@h:5432/db:public.orders",
		`jdbc:postgresql://u:pw/x@h:5432/db:public."or@ders"`,
		"jdbc:postgresql://u:pw?x@h:5432/db:public.orders",
		"jdbc:postgresql://u:12/x@h:5432/db:public.orders",
		"jdbc:postgresql://u:12/a:b@h/db",
		"jdbc:postgresql://u:12/a:b@h/db?table=orders",
		"jdbc:mysql://u:12?x@h/db:orders",
		"jdbc:oracle:thin:u/pw/x@//h:1521:q:hr.orders",
		"jdbc:oracle:thin:u/p w@h:1521/svc:hr.orders",
		"jdbc:oracle:thin:u/pw@h:1521/svc",
	} {
		ref, ok := parseDataSourceURI(uri)
		assert.False(t, ok, "%s: %v", uri, ref)
	}
}

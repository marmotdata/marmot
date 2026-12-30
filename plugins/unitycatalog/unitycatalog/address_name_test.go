package unitycatalog

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAddressName(t *testing.T) {
	// An address without a secret stays exactly as it is written
	for _, raw := range []string{
		"", "orders", "team:orders", "orders@v1", "team:orders/daily@v1", "ana@example.com", "/srv/ana@home",
		"https://h/x?page=1", "https://h/x?page=2#daily", "https://h/x;v=1", "https://h:8443/ana@home",
		"s3://raw/orders@v1.csv", "s3://raw/ana@home/a b/c#1?x;y", "s3://raw/year=2024/part=1", "dataset://team:orders", "dataset://team:orders/x@v1", "dataset://team:orders/x@prod", "x-team://a:b/ana@example.com",
		"abfss://raw@store.dfs.core.windows.net/orders?v=1", "hdfs://nn:8020/ana@home", "dbfs:/mnt/raw", "ssh://git@h/me/app",
		"postgres://h:5432/shop/public/orders", "jdbc:postgresql://h/shop?currentSchema=a", "jdbc:oracle:thin:@h:1521:XE",
		"https://h/x?code=US&key=orders", "https://h/x?q=50%25", "https://{host}/*", "*", "https://h/%zz",
	} {
		assert.Equal(t, raw, addressName(raw), "%q", raw)
	}
	for in, want := range map[string]string{
		"https://u:p4ss@h/x?page=1":                "https://h/x",
		"https://p4ss@h/x":                         "https://h/x",
		"s3n://KEY:p4ss@raw/orders":                "s3n://raw/orders",
		"s3n://KEY:p4/ss@raw/orders":               "",
		"s3n://KEY:44/p4ss@raw/orders":             "",
		"jdbc:teradata://h/USER=u,PASSWORD=44/p4":  "jdbc:teradata://h",
		"http://u:p4/ss@h:3100/x":                  "",
		"http://u:p4/ss@h":                         "",
		"http://ana.b:1234/p4ss@h:3100/x":          "",
		"//u:p4ss@h/x":                             "//h/x",
		"u:p4ss@h:5432/x":                          "h:5432/x",
		"https://h/x?page=1&token=p4ss#daily":      "https://h/x?page=1#daily",
		"https://h/x;v=1;token=p4ss?page=1":        "https://h/x;v=1?page=1",
		"abfss://raw@store.example.com/x?sig=p4ss": "abfss://raw@store.example.com/x",
		"jdbc:postgresql://h/shop?password=p4ss":   "jdbc:postgresql://h/shop",
		"jdbc:teradata://h/USER=u,PASSWORD=p4ss":   "jdbc:teradata://h",
		"jdbc:db2://h:5/shop:user=u;password=p4ss": "jdbc:db2://h:5/shop",
		"jdbc:oracle:thin:u/p4ss@h:1521:XE":        "jdbc:oracle:thin:@h:1521:XE",
	} {
		assert.Equal(t, want, addressName(in), "%q", in)
	}
}

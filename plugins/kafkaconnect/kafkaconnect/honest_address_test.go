package kafkaconnect

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHonestAddressesKeepTheirHost(t *testing.T) {
	for in, want := range map[string]string{"h": "h:9092", "H:9093": "h:9093", "[::1]:9092": "[::1]:9092", "${env:HOST}": "${env:host}", "": ""} {
		assert.Equal(t, want, hostPort(in, "", "9092"), "%q", in)
	}
	for in, want := range map[string][3]string{
		"jdbc:postgresql://h:5432/shop?user=a@example.com": {"h", "5432", "shop"},
		`jdbc:sqlserver://h\inst;databaseName=shop`:        {"h", "", "shop"},
		"jdbc:sqlserver://h;databaseName=shop;user=a@corp": {"h", "", "shop"},
		"jdbc:oracle:thin:@h:1521:XE":                      {"h", "1521", "XE"},
		"jdbc:oracle:thin:@//h:1521/shop":                  {"h", "1521", "shop"},
	} {
		conn, ok := parseJDBCURL(in)
		assert.True(t, ok, in)
		assert.Equal(t, want, [3]string{conn.host, conn.port, conn.database}, in)
	}
}

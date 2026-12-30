package nifi

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHonestAddressesKeepTheirHost(t *testing.T) {
	for in, want := range map[string]string{"h": "h:9092", "H:9093": "h:9093", "[::1]:9092": "[::1]:9092", "#{host}": "#{host}:9092", "": ""} {
		assert.Equal(t, want, hostWithDefault(in, "9092"), "%q", in)
	}
	for in, want := range map[string]jdbcEndpoint{
		"jdbc:postgresql://h/shop?user=a@example.com": {"h", "5432", "shop"},
		`jdbc:sqlserver://h\inst;databaseName=shop`:   {"h", "1433", "shop"},
		"jdbc:oracle:thin:@h:1521:XE":                 {"h", "1521", "XE"},
		"jdbc:oracle:thin:@//h/shop":                  {"h", "1521", "shop"},
	} {
		assert.Equal(t, want, parseJDBCURL(in), in)
	}
}

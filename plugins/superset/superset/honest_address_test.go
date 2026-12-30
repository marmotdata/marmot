package superset

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHonestConnectionsKeepTheirHost(t *testing.T) {
	for in, want := range map[string]string{
		`{"parameters": {"host": "H.example.com"}}`:                                "h.example.com:1433",
		`{"parameters": {"host": "h\\inst", "port": 1500}}`:                        `h\inst:1500`,
		`{"parameters": {"host": "tcp:h,1500"}}`:                                   "[tcp:h,1500]:1433",
		`{"sqlalchemy_uri": "mssql+pyodbc://sa:XXXXXXXXXX@h/shop?driver=ODBC+18"}`: "h:1433",
		`{"sqlalchemy_uri": "mssql+pymssql://h:1500/shop"}`:                        "h:1500",
	} {
		var conn databaseConnection
		require.NoError(t, json.Unmarshal([]byte(in), &conn))
		assert.Equal(t, want, connectionHost("mssql", &conn), in)
	}
}

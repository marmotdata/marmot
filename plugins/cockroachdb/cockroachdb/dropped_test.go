package cockroachdb

import (
	"context"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestADatabaseDroppedMeanwhileIsLeftOutAndOneThatCannotBeReadStays(t *testing.T) {
	looks, stillThere := 0, false
	port := fakeServer(t, func(database, sql string) fakeAnswer {
		switch {
		case strings.Contains(sql, "pg_catalog.pg_database"):
			looks++
			rows := [][]string{{"shop", "root"}}
			if looks == 1 || stillThere {
				rows = append(rows, []string{"passing", "root"})
			}
			return fakeAnswer{columns: []string{"datname", "owner"}, rows: rows}
		case database == "passing":
			return fakeAnswer{code: "3D000"}
		}
		return fakeAnswer{}
	})
	raw := pluginsdk.RawConfig{"host": "127.0.0.1", "port": port, "user": "root", "ssl_mode": "disable", "zone": "test"}
	names := func() []string {
		looks = 0
		result, err := (&Source{}).Discover(context.Background(), raw)
		require.NoError(t, err)
		var names []string
		for _, a := range result.Assets {
			names = append(names, *a.Name)
		}
		return names
	}
	assert.Equal(t, []string{"shop"}, names())
	stillThere = true
	assert.Equal(t, []string{"shop", "passing"}, names())
}

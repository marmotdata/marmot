package risingwave

import (
	"context"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestADatabaseDroppedMeanwhileIsLeftOutAndOneThatCannotBeReadFailsTheRun(t *testing.T) {
	looks, stillThere, midway := 0, false, false
	port := fakeServer(t, func(database, sql string) fakeAnswer {
		if strings.Contains(sql, "rw_catalog.rw_databases") {
			looks++
			rows := [][]string{{"dev", "root", "", "1", "1"}}
			if looks == 1 || stillThere {
				rows = append(rows, []string{"passing", "root", "", "1", "1"})
			}
			return fakeAnswer{columns: []string{"name", "owner", "resource_group", "barrier", "checkpoint"}, rows: rows}
		}
		if database == "passing" && (!midway || strings.Contains(sql, "rw_depend")) {
			return fakeAnswer{code: "XX000"}
		}
		return fakeAnswer{}
	})
	raw := pluginsdk.RawConfig{"host": "127.0.0.1", "port": port, "user": "root", "password": "x", "zone": "test"}
	for name, atConnect := range map[string]bool{"before it was connected to": true, "while it was read": false} {
		t.Run(name, func(t *testing.T) {
			midway = !atConnect
			looks, stillThere = 0, false
			result, err := (&Source{}).Discover(context.Background(), raw)
			require.NoError(t, err)
			require.Len(t, result.Assets, 1)
			assert.Equal(t, "dev", *result.Assets[0].Name)

			looks, stillThere = 0, true
			_, err = (&Source{}).Discover(context.Background(), raw)
			require.Error(t, err)
		})
	}
}

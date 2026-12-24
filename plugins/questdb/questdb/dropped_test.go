package questdb

import (
	"context"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The first look at tables() lists gone, later ones don't, while broken stays listed though it can't be read.
func TestATableDroppedMeanwhileIsLeftOutAndOneThatCannotBeReadStays(t *testing.T) {
	looks, listFails := 0, false
	port := fakeServer(t, func(_, sql string) fakeAnswer {
		switch {
		case strings.Contains(sql, "FROM tables()"):
			looks++
			names := [][]string{{"trades"}, {"broken"}}
			if looks == 1 {
				names = append(names, []string{"gone"})
			} else if listFails {
				return fakeAnswer{code: "00000"}
			}
			return fakeAnswer{columns: []string{"table_name"}, rows: names}
		case strings.Contains(sql, "'gone'"), strings.Contains(sql, "'broken'"):
			return fakeAnswer{code: "00000"}
		case strings.Contains(sql, "table_columns('trades')"):
			return fakeAnswer{columns: []string{"column", "type"}, rows: [][]string{{"price", "DOUBLE"}}}
		}
		return fakeAnswer{columns: []string{"partitions", "disk_size"}, rows: [][]string{{"1", "10"}}}
	})
	raw := pluginsdk.RawConfig{"host": "127.0.0.1", "port": port, "password": "quest", "include_statistics": false}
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
	assert.ElementsMatch(t, []string{"trades", "broken"}, names())

	listFails = true
	assert.ElementsMatch(t, []string{"trades", "broken", "gone"}, names(), "without a second list nothing counts as gone")
}

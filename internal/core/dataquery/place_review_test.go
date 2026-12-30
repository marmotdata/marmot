package dataquery

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A plugin reads its settings in any letter case and a number for a text, and what it was told to query it keeps to.
func TestADatabaseIsNamedHoweverTheSettingIsWritten(t *testing.T) {
	for _, plugin := range []string{"postgresql", "timescale"} {
		b := newServerBench(t, plugin)
		b.table("shop", "public", "orders")
		b.table("billing", "public", "invoices")
		configs := []map[string]any{{"Query_Database": b.real("{shop}")}, {"QUERY_DATABASE": b.real("{shop}")}, {"query_database": 2024.0}}
		if plugin == "timescale" {
			configs = append(configs, map[string]any{"Database": b.real("{shop}")}, map[string]any{"database": 2024.0})
		}
		for _, config := range configs {
			b.source.Config = config
			for _, statement := range []string{"SELECT v FROM invoices", "SELECT v FROM {billing}.public.invoices"} {
				_, err := b.ask(statement)
				require.Error(t, err, config)
				assert.NotContains(t, b.server.planned, b.real("{billing}"), config)
			}
		}
	}
}

package runs

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// holding returns the tables with a row that has word in it, wherever in the row that is.
func (e batchEnv) holding(t *testing.T, word string) []string {
	t.Helper()
	rows, err := e.pool.Query(t.Context(), `SELECT tablename FROM pg_tables WHERE schemaname = 'public' ORDER BY tablename`)
	require.NoError(t, err)
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	var holding []string
	for _, table := range tables {
		var n int
		require.NoError(t, e.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM `+pgx.Identifier{table}.Sanitize()+` t WHERE t::text ILIKE '%'||$1||'%'`, word).Scan(&n), table)
		if n > 0 {
			holding = append(holding, table)
		}
	}
	return holding
}

// What a source sends in an asset's fields replaces what it sent before everywhere it was stored, whether the field changes or is left out.
func TestBatchCreate_ReplacesAnAddressEverywhere(t *testing.T) {
	send := func(e batchEnv, metadata string) {
		code, _ := e.post(t, "warehouse", fmt.Sprintf(`{"assets":[{"name":"orders","mrn":%q,"type":"Table","providers":["PostgreSQL"],"metadata":%s,"sources":[{"name":"PostgreSQL","properties":%s}]}]}`, ordersMRN, metadata, metadata))
		require.Equal(t, http.StatusOK, code)
	}
	for name, next := range map[string]string{"changed": `{"url":"http://h:3100","team":"shop"}`, "left out": `{"team":"shop"}`} {
		t.Run(name, func(t *testing.T) {
			e := newBatchEnv(t)
			send(e, `{"url":"http://u:oldcanary@h:3100","team":"shop"}`)
			require.Contains(t, e.holding(t, "oldcanary"), "assets")
			send(e, next)
			assert.Empty(t, e.holding(t, "oldcanary"))
		})
	}
}

// An address in an asset's MRN is another matter: the next run brings the asset under its new MRN, and the records of earlier runs keep the old one.
func TestBatchCreate_ReplacesAnAddressInAnMRN(t *testing.T) {
	send := func(e batchEnv, name string) {
		code, _ := e.post(t, "warehouse", fmt.Sprintf(`{"assets":[{"name":%q,"mrn":"mrn://asset/table/postgresql/%s","type":"Table","providers":["PostgreSQL"]}]}`, name, name))
		require.Equal(t, http.StatusOK, code)
	}
	e := newBatchEnv(t)
	send(e, "u:oldcanary@h.orders")
	send(e, "h.orders")
	assert.ElementsMatch(t, []string{"removed_assets", "run_checkpoints", "run_entities"}, e.holding(t, "oldcanary"))
}

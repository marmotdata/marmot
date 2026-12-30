package tablefacts

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAllThatWasFoundIsToldAsOnEachTable(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	var doing []Doing
	held := 0
	b.source.answer = func(string) error {
		doing = append(doing, *b.checker.Doing())
		return b.db.QueryRow(context.Background(), `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database()) AND objsubid = 1 AND (classid::bigint << 32) | objid::bigint = $1`, CountingLock("shop")).Scan(&held)
	}
	assert.Nil(t, b.checker.Doing())
	b.check()
	assert.Nil(t, b.checker.Doing(), "it is over")
	assert.Equal(t, 1, held)
	assert.Contains(t, doing, Doing{Source: "shop", Tables: []string{b.orders.ID}})
	assert.Contains(t, doing, Doing{Source: "shop", Joining: true, Tables: []string{b.orders.ID, b.customers.ID}})
	require.NoError(t, b.db.QueryRow(context.Background(), `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database()) AND objsubid = 1 AND (classid::bigint << 32) | objid::bigint = $1`, CountingLock("shop")).Scan(&held))
	assert.Zero(t, held)

	joins, err := b.reader.AllJoins(t.Context(), allBut())
	require.NoError(t, err)
	require.Len(t, joins, 1, "the shops may match by chance, which nobody is told")
	assert.Equal(t, b.orders.ID, joins[0].From.ID)
	assert.Equal(t, b.told()["customer_id"], joins[0].KnownJoin)
	assert.False(t, joins[0].Personal)
	joins, err = b.reader.AllJoins(t.Context(), allBut(*b.customers.MRN))
	require.NoError(t, err)
	assert.Empty(t, joins, "both ends must be seen")

	counted, err := b.reader.CountedTables(t.Context())
	require.NoError(t, err)
	require.Len(t, counted, 1, "one holds only ids and the rows of the other are about people")
	assert.Equal(t, b.orders.ID, counted[0].ID)
	b.now = b.now.Add(toldAge + 1)
	counted, err = b.reader.CountedTables(t.Context())
	require.NoError(t, err)
	assert.Empty(t, counted, "too long ago")

	b.exec(`UPDATE ingestion_schedules SET check_tables = false`)
	joins, err = b.reader.AllJoins(t.Context(), allBut())
	require.NoError(t, err)
	assert.Empty(t, joins, "switched off")
}

func TestAGuessNamesTheLineThatConfirmsIt(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("readings", "kind text", "report_year integer", "value numeric")
	b.exec(`INSERT INTO shop.readings SELECT k, y, y * 7919 % 5003 FROM generate_series(2010, 2022) y, unnest(ARRAY['north', 'nord']) k, generate_series(1, 5)`)
	b.check()
	hidden, err := b.reader.Guesses(t.Context(), allBut(*a.MRN), 5)
	require.NoError(t, err)
	assert.Empty(t, hidden)
	guesses, err := b.reader.Guesses(t.Context(), allBut(), 5)
	require.NoError(t, err)
	require.Len(t, guesses, 1)
	assert.Equal(t, "kind", guesses[0].Column)
	require.NoError(t, b.reader.Confirm(t.Context(), a, allBut(), guesses[0].Line, "Ada"))
	guesses, err = b.reader.Guesses(t.Context(), allBut(), 5)
	require.NoError(t, err)
	assert.Empty(t, guesses)
}

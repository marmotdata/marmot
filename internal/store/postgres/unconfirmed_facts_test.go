package postgres_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const suggestionsMigration = 126

func TestGoingBackLeavesNoUnconfirmedFactBehind(t *testing.T) {
	pool := pgtest.TempDB(t)
	exec(t, pool, `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by, is_stub) VALUES
		('kept', 'kept', 'mrn://asset/fact/marmot/kept', 'Fact', '{Marmot}', '{}', 'test', FALSE),
		('waits', 'waits', 'mrn://asset/fact/marmot/waits', 'Fact', '{Marmot}', '{}', 'test', TRUE)`)
	exec(t, pool, `INSERT INTO knowledge_entries (asset_id, kind, status, confirm_by) VALUES ('kept', 'fact', 'in_review', NULL), ('waits', 'fact', 'in_review', CURRENT_DATE)`)
	migrateTo(t, pool, suggestionsMigration-1)

	var left string
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT string_agg(asset_id || ':' || state_rank, ',') FROM knowledge_entries`).Scan(&left))
	assert.Equal(t, "kept:1", left)
	before := catalog(t, pool)
	migrateTo(t, pool, 0)
	migrateTo(t, pool, suggestionsMigration-1)
	requireSameCatalog(t, before, catalog(t, pool), "up and down again")
}

package dataquery

import (
	"context"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// What may be read in a day holds however many statements begin at the same moment.
func TestADayOfBigQueryHoldsForStatementsBesideEachOther(t *testing.T) {
	f, checks := checking(t)
	checkDialects[testPluginID] = checkDialects["bigquery"]
	f.runner.plan = &pluginsdk.QueryPlan{ReferencedMRNs: []string{ordersMRN}, EstimatedBytes: 200 << 20}
	var wg sync.WaitGroup
	var mu sync.Mutex
	ran := 0
	for range 12 {
		wg.Go(func() {
			budget := int64(CheckBudget)
			if _, err := checks.RunCheck(context.Background(), "warehouse", "SELECT count(*) FROM orders", 5, &budget, checkedOrders); err == nil {
				mu.Lock()
				ran++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	t.Logf("%d of 12 ran", ran)
	require.Positive(t, ran)
	assert.LessOrEqual(t, ran*200<<20, CheckBudget, "%d statements of 200 MB ran", ran)
}

// The day is one of UTC whatever the time zone of the database's connections.
func TestADayOfBigQueryIsTheSameInEveryTimeZone(t *testing.T) {
	db := pgtest.TempDB(t)
	repo := NewPostgresRepository(db)
	var id string
	require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable) VALUES ('shop', 'bigquery', '{}', '', true, true) RETURNING id`).Scan(&id))
	origin := OriginTableCheck
	require.NoError(t, repo.CreateQuery(t.Context(), &Query{PrincipalType: PrincipalMarmot, PrincipalID: PrincipalMarmot, AuditSubject: PrincipalMarmot, Client: PrincipalMarmot, Origin: &origin, SourceID: &id, SourceName: "shop", Statement: "SELECT 1", Decision: DecisionAllowed, Status: StatusRunning, MayRead: CheckBudget}))
	_, err := db.Exec(t.Context(), `SET timezone = 'Pacific/Auckland'`)
	require.NoError(t, err)
	read, err := checksReadToday(t.Context(), db, id)
	require.NoError(t, err)
	assert.Equal(t, int64(CheckBudget), read)
}

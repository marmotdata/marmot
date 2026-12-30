package dataquery

import (
	"context"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// The whole way: twelve servers' checks at once, a start after them, and another source beside them.
func TestADayHoldsOverTheServiceAndPostgres(t *testing.T) {
	f, _ := checking(t)
	checkDialects[testPluginID] = checkDialects["bigquery"]
	f.runner.plan = &pluginsdk.QueryPlan{ReferencedMRNs: []string{ordersMRN}, EstimatedBytes: 200<<20 - 5}
	db := pgtest.TempDB(t)
	for i, s := range []string{"warehouse", "other"} {
		var id string
		require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable) VALUES ($1, 'bigquery', '{}', '', true, true) RETURNING id`, s).Scan(&id))
		if i == 1 {
			cp := *f.sources.sources["warehouse"]
			cp.Name = s
			f.sources.sources[s] = &cp
		}
		f.sources.sources[s].ID = id
	}
	assets := &fakeAssets{byMRN: f.assets.byMRN}
	server := func() Checks {
		return NewService(NewPostgresRepository(db), f.sources, assets, f.runner, &countTrigger{}, nil, Options{QueryTimeout: time.Minute, MaxRowsDefault: 100, MaxRowsCap: 1000}).(Checks) //nolint:forcetypeassert // the test is of this
	}
	var mu sync.Mutex
	ran := map[string]int{}
	refused := map[error]int{}
	var wg sync.WaitGroup
	for i := range 40 {
		source := []string{"warehouse", "other"}[i%2]
		wg.Go(func() {
			budget := int64(CheckBudget)
			_, err := server().RunCheck(context.Background(), source, "SELECT count(*) FROM orders", 5, &budget, checkedOrders)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ran[source]++
				assert.Equal(t, int64(CheckBudget-200<<20), budget)
			} else {
				refused[err]++
				assert.Equal(t, int64(CheckBudget), budget, "a refused statement costs nothing")
			}
		})
	}
	wg.Wait()
	assert.Equal(t, map[string]int{"warehouse": 5, "other": 5}, ran)
	assert.Equal(t, map[error]int{ErrCheckBudget: 30}, refused)
	budget := int64(CheckBudget)
	_, err := server().RunCheck(context.Background(), "warehouse", "SELECT count(*) FROM orders", 5, &budget, checkedOrders)
	assert.ErrorIs(t, err, ErrCheckBudget, "after a restart")
	var lines int
	require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM data_queries`).Scan(&lines))
	assert.Equal(t, 10, lines, "only what ran is in the log")
}

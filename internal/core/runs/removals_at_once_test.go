package runs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
)

// A removal keeps a connection until it is done, so as many at once as there are connections would each wait for one more, and so would everybody else.
func TestAsManyRemovalsAsConnectionsAllEnd(t *testing.T) {
	t.Parallel()
	const connections = 4
	e := newNotReadEnv(t)
	var warned []string
	for i := range connections + 1 {
		e.pipeline, e.owner = fmt.Sprintf("p%d", i), fmt.Sprintf("schedule:%d", i)
		node := lab("node", e.pipeline)
		e.harvest(t, harvest{assets: []CreateAssetInput{node, lab("vm", e.pipeline+"-1"), lab("vm", e.pipeline+"-2")}})
		e.harvest(t, harvest{assets: []CreateAssetInput{node}})
		last, _, err := e.service.ListRuns(t.Context(), e.pipeline, 1, 0)
		require.NoError(t, err)
		warned = append(warned, last[0].ID)
	}
	cfg := e.pool.Config()
	cfg.MaxConns = connections
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	assets := asset.NewService(asset.NewPostgresRepository(pool, recorderStub{}))
	service := NewService(NewPostgresRepository(pool), assets, lineage.NewService(lineage.NewPostgresRepository(pool), assets), nil, nil, recorderStub{})
	ended := make(chan error, len(warned))
	for _, id := range warned {
		go func() {
			_, err := service.RemoveMissing(context.WithoutCancel(t.Context()), id, "ana")
			ended <- err
		}()
	}
	patience := time.After(time.Minute)
	for range warned {
		select {
		case err := <-ended:
			require.NoError(t, err)
		case <-patience:
			// So that the test ends.
			_, _ = e.pool.Exec(t.Context(), `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database() AND state = 'idle in transaction'`)
			t.Fatal("they wait for each other")
		}
	}
	pool.Close()
	assert.False(t, e.has(t, labMRN("vm", "p0-1")))
}

func TestAViewerReadsNoConnectionDetailInWhatIsMissing(t *testing.T) {
	const said = "etl_admin may not list the tables at db7.corp.example:5433"
	config := plugin.RawPluginConfig{"host": "db7.corp.example", "user": "etl_admin"}
	stored := &plugin.MissingAssets{Count: 3, Reasons: []string{said}, Warnings: []string{said}}
	run := &plugin.Run{Config: config, Summary: &plugin.RunSummary{Missing: stored}}
	RedactRunForViewer(run)
	job := &JobRun{Config: config, Missing: stored}
	RedactJobRunConfig(job)
	for _, missing := range []*plugin.MissingAssets{run.Summary.Missing, job.Missing} {
		assert.Equal(t, 3, missing.Count)
		assert.Equal(t, []string{"[redacted] may not list the tables at [redacted]"}, missing.Reasons)
		assert.Equal(t, missing.Reasons, missing.Warnings)
	}
	assert.Equal(t, []string{said}, stored.Reasons, "whoever manages pipelines reads it whole")
}

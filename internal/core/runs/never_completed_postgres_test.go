package runs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// A script may send its catalog a part at a time and never say that a run is done, or say that it failed. Only a run that went well may tell later ones what there was.
func TestAScriptThatNeverCompletesItsRunsKeepsEveryPart(t *testing.T) {
	for _, says := range []plugin.RunStatus{"", plugin.StatusFailed, plugin.StatusCancelled} {
		e := newDocsTestEnv(t)
		svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
		s := NewScheduler(svc, e.service, nil, plugin.GetRegistry(), nil, nil)
		sent := []string{}
		for _, part := range []string{"customers", "orders", "stock"} {
			job, run := e.fromOutside(t, svc, false, "0 seconds")
			gone, err := e.service.ProcessEntities(t.Context(), run.RunID, tablesNamed(part), nil, nil, nil, nil, "described", "postgresql")
			require.NoError(t, err)
			assert.Empty(t, gone.StaleEntitiesRemoved)
			sent = append(sent, part)
			assert.Equal(t, sent, e.names(t), "it says %q", says)
			if says != "" {
				require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, says, nil, ""))
			}
			e.aDayLater(t)
			s.endAbandonedRuns(t.Context())
			job, _ = e.outcome(t, svc, job.ID)
			assert.Equal(t, JobStatusRunning, job.Status)
		}
	}
}

func (e *docsTestEnv) aDayLater(t *testing.T) {
	t.Helper()
	for _, sql := range []string{
		`UPDATE ingestion_job_runs SET created_at = created_at - INTERVAL '25 hours', started_at = started_at - INTERVAL '25 hours', updated_at = updated_at - INTERVAL '25 hours', finished_at = finished_at - INTERVAL '25 hours'`,
		`UPDATE runs SET started_at = started_at - INTERVAL '25 hours', completed_at = completed_at - INTERVAL '25 hours'`,
	} {
		_, err := e.pool.Exec(t.Context(), sql)
		require.NoError(t, err)
	}
}

// A run of marmot ingest that died says what it left behind to the next marmot ingest, and never to a script that sends under the same name.
func TestWhatAnIngestThatDiedLeftIsNotRemovedByAScript(t *testing.T) {
	e := newDocsTestEnv(t)
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	s := NewScheduler(svc, e.service, nil, plugin.GetRegistry(), nil, nil)
	send := func(signs bool, names ...string) *plugin.Run {
		_, run := e.fromOutside(t, svc, signs, "0 seconds")
		_, err := e.service.ProcessEntities(t.Context(), run.RunID, tablesNamed(names...), nil, nil, nil, nil, "described", "postgresql")
		require.NoError(t, err)
		return run
	}
	send(true, "customers", "orders")
	e.aDayLater(t)
	s.endAbandonedRuns(t.Context())
	send(false, "stock")
	assert.Equal(t, []string{"customers", "orders", "stock"}, e.names(t))
	send(true, "customers")
	assert.Equal(t, []string{"customers", "stock"}, e.names(t))
}

// What a script sent too stays, though marmot ingest sent it last and died, and the next one does not find it.
func TestWhatAScriptSentIsNotGoneWithAnIngestThatDied(t *testing.T) {
	for _, completes := range []bool{false, true} {
		e := newDocsTestEnv(t)
		svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
		s := NewScheduler(svc, e.service, nil, plugin.GetRegistry(), nil, nil)
		send := func(signs bool, names ...string) *plugin.Run {
			_, run := e.fromOutside(t, svc, signs, "0 seconds")
			edges := []LineageInput{}
			if len(names) > 1 {
				edges = append(edges, LineageInput{Source: "mrn://asset/table/postgresql/" + names[0], Target: "mrn://asset/table/postgresql/" + names[1], Type: "FEEDS"})
			}
			_, err := e.service.ProcessEntities(t.Context(), run.RunID, tablesNamed(names...), edges, nil, nil, nil, "described", "postgresql")
			require.NoError(t, err)
			return run
		}
		send(false, "customers", "script-only")
		send(true, "customers", "script-only", "ingest-only")
		e.aDayLater(t)
		s.endAbandonedRuns(t.Context())
		next := send(true, "customers")
		if completes {
			require.NoError(t, e.service.CompleteRun(t.Context(), next.RunID, plugin.StatusCompleted, nil, ""))
			send(true, "customers")
		}
		assert.Equal(t, []string{"customers", "script-only"}, e.names(t))
		var edges int
		require.NoError(t, e.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM lineage_edges`).Scan(&edges))
		assert.Equal(t, 1, edges)
	}
}

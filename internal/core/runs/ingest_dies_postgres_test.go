package runs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// fromOutside starts a run as marmot ingest does, of which nothing was heard for as long as ago.
func (e *docsTestEnv) fromOutside(t *testing.T, svc *ScheduleService, signs bool, ago string) (*JobRun, *plugin.Run) {
	t.Helper()
	run, err := e.service.StartRunAs(t.Context(), "described", "postgresql", "tester", "user:1", nil)
	require.NoError(t, err)
	job, err := svc.CreateCLIJobRun(t.Context(), "described", "postgresql", run.ID, "tester")
	require.NoError(t, err)
	if signs {
		require.NoError(t, svc.RenewIngest(t.Context(), run.RunID))
	}
	e.sleptFor(t, job.ID, ago)
	return job, run
}

func TestAnIngestThatDiedIsEndedAndOneWithoutSignsIsLeftAlone(t *testing.T) {
	for _, tc := range []struct {
		name             string
		signs, cancelled bool
		ago, want        string
		told             int
	}{
		{"it gave signs lately", true, false, "14 minutes", "running running", 0},
		{"it gave signs", true, false, "16 minutes", "failed failed", 2},
		{"it gave signs until it was cancelled", true, true, "16 minutes", "cancelled cancelled", 2},
		{"it never gave a sign for long", false, false, "90 days", "running running", 0},
		{"it never gave a sign and was cancelled", false, true, "90 days", "cancelled running", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, heard := newDocsTestEnv(t), &told{}
			svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
			svc.SetFinishObserver(heard)
			e.service.SetCompletionObserver(heard)
			e.service.SetFinishObserver(heard)
			job, run := e.fromOutside(t, svc, tc.signs, "0 seconds")
			if tc.cancelled {
				require.NoError(t, svc.CancelJobRun(t.Context(), job.ID))
			}
			e.sleptFor(t, job.ID, tc.ago)
			NewScheduler(svc, e.service, nil, plugin.GetRegistry(), nil, nil).endAbandonedRuns(t.Context())
			job, run = e.outcome(t, svc, job.ID)
			assert.Equal(t, tc.want, job.Status+" "+string(run.Status))
			assert.Len(t, heard.pipelines, tc.told)
			if job.Status == JobStatusFailed {
				assert.Equal(t, silentRun, run.ErrorMessage)
				require.NotNil(t, job.ErrorMessage)
				assert.Equal(t, silentRun, *job.ErrorMessage)
			}
		})
	}
}

func TestAnIngestIsNotEndedWhileTheServerWritesWhatItSent(t *testing.T) {
	e := newDocsTestEnv(t)
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	s := NewScheduler(svc, e.service, nil, plugin.GetRegistry(), nil, nil)
	job, run := e.fromOutside(t, svc, true, "20 minutes")
	stop := svc.KeepIngest(t.Context(), run.RunID)
	s.endAbandonedRuns(t.Context())
	stop()
	job, _ = e.outcome(t, svc, job.ID)
	assert.Equal(t, JobStatusRunning, job.Status)
}

func tablesNamed(names ...string) (assets []CreateAssetInput) {
	for _, name := range names {
		mrn := "mrn://asset/table/postgresql/" + name
		assets = append(assets, CreateAssetInput{Name: name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}})
	}
	return assets
}

// A killed job is often started again at once, while the one that died still counts as running.
func TestWhatAnIngestThatDiedWroteIsPutRightThoughAnotherRanBeforeItWasEnded(t *testing.T) {
	for _, tc := range []struct {
		between bool
		ago     string
	}{{false, "16 minutes"}, {true, "16 minutes"}, {false, "25 hours"}, {true, "25 hours"}} {
		e := newDocsTestEnv(t)
		svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
		s := NewScheduler(svc, e.service, nil, plugin.GetRegistry(), nil, nil)
		finished := func(names ...string) {
			_, run := e.fromOutside(t, svc, true, "0 seconds")
			_, err := e.service.ProcessEntities(t.Context(), run.RunID, tablesNamed(names...), nil, nil, nil, nil, "described", "postgresql")
			require.NoError(t, err)
			require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, nil, ""))
		}
		finished("orders")
		job, run := e.fromOutside(t, svc, true, "0 seconds")
		_, err := e.service.ProcessEntities(t.Context(), run.RunID, tablesNamed("orders", "gone"), nil, nil, nil, nil, "described", "postgresql")
		require.NoError(t, err)
		if tc.between {
			finished("orders", "new")
		}
		e.sleptFor(t, job.ID, tc.ago)
		s.endAbandonedRuns(t.Context())
		finished("orders", "new")
		assert.Equal(t, []string{"new", "orders"}, e.names(t), "%+v", tc)
	}
}

// A laptop that wakes up sends what it read long ago.
func TestARunThatWasEndedWritesNothingMore(t *testing.T) {
	e := newDocsTestEnv(t)
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	_, run := e.fromOutside(t, svc, true, "16 minutes")
	NewScheduler(svc, e.service, nil, plugin.GetRegistry(), nil, nil).endAbandonedRuns(t.Context())
	e.run(t, "described", "user:1", tablesNamed("orders"), nil, nil)
	_, err := e.service.ProcessEntities(t.Context(), run.RunID, tablesNamed("old"), nil, nil, nil, nil, "described", "postgresql")
	require.ErrorIs(t, err, ErrInvalidStatus)
	require.ErrorIs(t, svc.RenewIngest(t.Context(), run.RunID), ErrJobRunNotActive)
	assert.Equal(t, []string{"orders"}, e.names(t))
	require.ErrorIs(t, svc.RenewIngest(t.Context(), "no-such-run"), ErrJobRunNotFound)
}

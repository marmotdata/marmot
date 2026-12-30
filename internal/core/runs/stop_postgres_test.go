package runs

import (
	"context"
	"fmt"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
)

// slowWrite takes a while over every asset it notes.
type slowWrite struct{ Repository }

func (r slowWrite) AddCheckpoint(ctx context.Context, run string, c *plugin.RunCheckpoint) error {
	time.Sleep(50 * time.Millisecond)
	return r.Repository.AddCheckpoint(ctx, run, c)
}

// slowly makes every asset a run writes take a while.
func (e *docsTestEnv) slowly() {
	assets := asset.NewService(asset.NewPostgresRepository(e.pool, recorderStub{}))
	e.service = NewService(slowWrite{NewPostgresRepository(e.pool)}, assets, e.lineage, nil, e.docs, recorderStub{})
}

func (e *docsTestEnv) names(t *testing.T) []string {
	t.Helper()
	rows, err := e.pool.Query(t.Context(), `SELECT name FROM assets WHERE NOT is_stub ORDER BY name`)
	require.NoError(t, err)
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		names = append(names, name)
	}
	return names
}

func (e *docsTestEnv) outcome(t *testing.T, svc *ScheduleService, id string) (*JobRun, *plugin.Run) {
	t.Helper()
	job, err := svc.GetJobRun(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, job.PluginRunID)
	run, err := e.service.GetRun(t.Context(), *job.PluginRunID)
	require.NoError(t, err)
	return job, run
}

func requireStopped(t *testing.T, job *JobRun, run *plugin.Run) {
	t.Helper()
	assert.Equal(t, JobStatusFailed, job.Status)
	require.NotNil(t, job.ErrorMessage)
	assert.Equal(t, stoppedRun, *job.ErrorMessage)
	assert.Equal(t, plugin.StatusFailed, run.Status)
	assert.Equal(t, stoppedRun, run.ErrorMessage)
}

func TestAStoppedServerEndsTheRunThatReads(t *testing.T) {
	e := newDocsTestEnv(t)
	heard := &told{}
	e.service.SetFinishObserver(heard)
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	s := startServer(t, e, svc, 5*time.Minute)
	p, job, _ := running(t, e, svc, "test-stopped-reading")

	began := time.Now()
	s.Stop()
	assert.Less(t, time.Since(began), 3*time.Second, "there is nothing to wait for")
	ended, run := e.outcome(t, svc, job.ID)
	requireStopped(t, ended, run)
	assert.Equal(t, []string{p.Name}, heard.pipelines, "told once")
	assert.Empty(t, e.names(t))
	_, err := svc.CreateJobRun(t.Context(), &p.ID, "somebody")
	assert.NoError(t, err)
	s.Stop()
}

func TestAStoppedServerEndsTheRunOfAPluginThatDoesNotListen(t *testing.T) {
	e := newDocsTestEnv(t)
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	s := startServer(t, e, svc, 5*time.Minute)
	s.finishWriting = 200 * time.Millisecond
	gate, asked := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(gate) })
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: "test-deaf"}, deafSource{asked: asked, gate: gate})
	p, err := svc.CreateSchedule(t.Context(), "deaf", "test-deaf", map[string]any{}, "", true, false, false, nil)
	require.NoError(t, err)
	job, err := svc.CreateJobRun(t.Context(), &p.ID, "somebody")
	require.NoError(t, err)
	<-asked
	s.Stop()
	ended, run := e.outcome(t, svc, job.ID)
	requireStopped(t, ended, run)
}

// deafSource goes on whatever it is told.
type deafSource struct{ asked, gate chan struct{} }

func (deafSource) Validate(raw plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return raw, nil
}

func (s deafSource) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	close(s.asked)
	<-s.gate
	return &plugin.DiscoveryResult{}, nil
}

func TestAStoppedServerLetsAWriteFinishAndTheNextRunMendsOneItCuts(t *testing.T) {
	many := make([]string, 30)
	for i := range many {
		many[i] = fmt.Sprintf("table-%02d", i)
	}
	for _, tc := range []struct {
		name string
		time time.Duration
		cut  bool
	}{{"enough time", 20 * time.Second, false}, {"too little time", 300 * time.Millisecond, true}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newDocsTestEnv(t)
			e.slowly()
			svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
			s := startServer(t, e, svc, 5*time.Minute)
			s.finishWriting = tc.time
			p, job, source := running(t, e, svc, "test-stopped-writing")
			ended := func(id string) func() bool {
				return func() bool {
					job, err := svc.GetJobRun(t.Context(), id)
					require.NoError(t, err)
					return job.FinishedAt != nil
				}
			}
			gate := source.gateNow()
			source.set(nil, append([]string{"orders-too"}, many...)...)
			close(gate)
			require.Eventually(t, ended(job.ID), 20*time.Second, 20*time.Millisecond)
			require.Equal(t, []string{"orders"}, e.names(t))

			job, err := svc.CreateJobRun(t.Context(), &p.ID, "somebody")
			require.NoError(t, err)
			require.Eventually(t, func() bool { return len(e.names(t)) > 4 }, 20*time.Second, 10*time.Millisecond)
			s.Stop()
			stopped, run := e.outcome(t, svc, job.ID)
			if !tc.cut {
				assert.Equal(t, JobStatusSucceeded, stopped.Status)
				assert.Equal(t, plugin.StatusCompleted, run.Status)
				assert.Len(t, e.names(t), 31)
				return
			}
			requireStopped(t, stopped, run)
			assert.Less(t, len(e.names(t)), 31)

			// Most of what was written is gone from the source by the next run, and what was there before too.
			source.set(nil, "table-00")
			next := startServer(t, e, svc, 5*time.Minute)
			t.Cleanup(next.Stop)
			job, err = svc.CreateJobRun(t.Context(), &p.ID, "somebody")
			require.NoError(t, err, "no waiting for the lease")
			require.Eventually(t, ended(job.ID), 20*time.Second, 20*time.Millisecond)
			assert.Equal(t, []string{"table-00"}, e.names(t))
		})
	}
}

func TestWhatARunCutShortWroteIsPutBackByTheNext(t *testing.T) {
	t.Parallel()
	const mrn = "mrn://asset/table/postgresql/"
	for _, tc := range []struct{ name, before, after string }{{"same name", "orders", "orders"}, {"renamed", "a-orders", "z-orders"}, {"renamed the other way", "z-orders", "a-orders"}} {
		for _, status := range []plugin.RunStatus{plugin.StatusFailed, plugin.StatusCancelled} {
			t.Run(tc.name+" "+string(status), func(t *testing.T) {
				e := newDocsTestEnv(t)
				described := func(name, text string) []CreateAssetInput {
					is := mrn + name
					return []CreateAssetInput{{Name: "orders", MRN: &is, PreviousMRNs: []string{mrn + tc.before}, Type: "Table", Providers: []string{"PostgreSQL"}, Description: &text}}
				}
				e.run(t, "described", "schedule:1", described(tc.before, "before"), nil, nil)
				extra := described("extra", "extra")
				extra[0].Name, extra[0].PreviousMRNs = "extra", nil
				e.cutShort(t, "schedule:1", status, append(described(tc.after, "changed"), extra...))
				e.run(t, "described", "schedule:1", described(tc.after, "before"), nil, nil)
				var text string
				require.NoError(t, e.pool.QueryRow(t.Context(), `SELECT string_agg(description, ',') FROM assets`).Scan(&text))
				assert.Equal(t, "before", text)
			})
		}
	}
}

// cutShort is a run of the pipeline described that wrote this much before it ended in the middle.
func (e *docsTestEnv) cutShort(t *testing.T, owner string, status plugin.RunStatus, assets []CreateAssetInput) {
	t.Helper()
	cut, err := e.service.StartRunAs(t.Context(), "described", "postgresql", "tester", owner, plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = e.service.ProcessEntities(t.Context(), cut.RunID, assets, nil, nil, nil, nil, "described", "postgresql")
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(t.Context(), cut.RunID, status, nil, stoppedRun))
}

func TestARunNeverRemovesWhatAnotherOwnersFailedRunWrote(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	named := func(name string) []CreateAssetInput {
		mrn := "mrn://asset/table/postgresql/" + name
		return []CreateAssetInput{{Name: name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}}}
	}
	e.run(t, "described", "user:1", named("mine"), nil, nil)
	e.cutShort(t, "user:2", plugin.StatusFailed, named("theirs"))
	e.run(t, "described", "user:1", named("mine"), nil, nil)
	assert.Equal(t, []string{"mine", "theirs"}, e.names(t))
}

func TestTheTermsOfARunCutShortGoWithTheNext(t *testing.T) {
	t.Parallel()
	f := newGlossaryFixture(t)
	f.mustRun(t, "glossary", "glossaryfile", batch{terms: terms("Revenue")})
	ctx, cut := context.WithCancel(t.Context())
	cut()
	run, err := f.svc.StartRunAs(t.Context(), "glossary", "glossaryfile", "tester", "schedule:glossary", plugin.RawPluginConfig{})
	require.NoError(t, err)
	// Its time is up once the terms are written, and before the first asset.
	service := NewService(cutAtBaseline{f.svc.(*service).repo}, f.assets, f.lineage, f.glossary, nil, recorderStub{})
	mrn := "mrn://asset/table/postgresql/a"
	_, err = service.ProcessEntities(ctx, run.RunID, []CreateAssetInput{{Name: "a", MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}}}, nil, nil, nil, terms("Revenue", "Churn"), "glossary", "glossaryfile")
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, f.svc.CompleteRun(t.Context(), run.RunID, plugin.StatusFailed, nil, stoppedRun))
	require.True(t, f.live(t, "Churn"))
	f.mustRun(t, "glossary", "glossaryfile", batch{terms: terms("Revenue")})
	assert.False(t, f.live(t, "Churn"))
	assert.True(t, f.live(t, "Revenue"))
}

// cutAtBaseline reads what a run needs before it writes although its time is up.
type cutAtBaseline struct{ Repository }

func (r cutAtBaseline) GetByRunID(ctx context.Context, id string) (*plugin.Run, error) {
	return r.Repository.GetByRunID(context.WithoutCancel(ctx), id)
}

func (r cutAtBaseline) RemovalGoesOn(ctx context.Context, run *plugin.Run) (bool, error) {
	return r.Repository.RemovalGoesOn(context.WithoutCancel(ctx), run)
}

func (r cutAtBaseline) GetLastRunCheckpoints(ctx context.Context, pipeline, source, owner, run string) (map[string]*plugin.RunCheckpoint, string, error) {
	return r.Repository.GetLastRunCheckpoints(context.WithoutCancel(ctx), pipeline, source, owner, run)
}

func TestTheRunOfAPipelineDeletedJustBeforeTheStopIsEndedToo(t *testing.T) {
	e := newDocsTestEnv(t)
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	s := startServer(t, e, svc, 5*time.Minute)
	p, job, _ := running(t, e, svc, "test-deleted-then-stopped")
	_, run := e.outcome(t, svc, job.ID)
	require.NoError(t, svc.DeleteSchedule(t.Context(), p.ID))
	s.Stop()
	run, err := e.service.GetRun(t.Context(), run.ID)
	require.NoError(t, err)
	assert.Equal(t, plugin.StatusCancelled, run.Status)
}

// cutAfter ends the time to write once so many entities are noted.
type cutAfter struct {
	Repository
	left *int
	cut  context.CancelFunc
}

func (r cutAfter) noted() {
	if *r.left--; *r.left == 0 {
		r.cut()
	}
}

func (r cutAfter) AddCheckpoint(ctx context.Context, run string, c *plugin.RunCheckpoint) error {
	r.noted()
	return r.Repository.AddCheckpoint(ctx, run, c)
}

func (r cutAfter) QueueRecord(b *pgx.Batch, run string, entity *RunEntity, c *plugin.RunCheckpoint) {
	r.noted()
	r.Repository.QueueRecord(b, run, entity, c)
}

func TestAWriteThatIsCutStopsBetweenTwoEntitiesAndNeverCountsAsDone(t *testing.T) {
	t.Parallel()
	mrns := []string{"mrn://asset/table/postgresql/a", "mrn://asset/table/postgresql/b", "mrn://asset/table/postgresql/c"}
	var assets []CreateAssetInput
	for i := range mrns {
		assets = append(assets, CreateAssetInput{Name: mrns[i][len(mrns[i])-1:], MRN: &mrns[i], Type: "Table", Providers: []string{"PostgreSQL"}})
	}
	edges := []LineageInput{{Source: mrns[0], Target: mrns[1], Type: "feeds"}, {Source: mrns[1], Target: mrns[2], Type: "feeds"}}
	docs := []DocumentationInput{{AssetMRN: mrns[0], Content: "a", Type: "readme"}, {AssetMRN: mrns[1], Content: "b", Type: "readme"}}
	for after := 1; after <= len(assets)+len(edges)+len(docs); after++ {
		e := newDocsTestEnv(t)
		ctx, cut := context.WithCancel(t.Context())
		left := after
		service := NewService(cutAfter{NewPostgresRepository(e.pool), &left, cut}, asset.NewService(asset.NewPostgresRepository(e.pool, recorderStub{})), e.lineage, nil, e.docs, recorderStub{})
		run, err := service.StartRunAs(t.Context(), "cut", "postgresql", "tester", "user:1", plugin.RawPluginConfig{})
		require.NoError(t, err)
		_, err = service.ProcessEntities(ctx, run.RunID, assets, edges, docs, nil, nil, "cut", "postgresql")
		require.ErrorIs(t, err, context.Canceled, "after %d", after)
		var noted, written int
		require.NoError(t, e.pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM run_checkpoints), (SELECT count(*) FROM assets WHERE NOT is_stub) + (SELECT count(*) FROM lineage_edges) + (SELECT count(*) FROM documentation)`).Scan(&noted, &written))
		want := after
		if after == len(assets)+1 {
			// The links are written together, so a run that is cut among them stops after the last.
			want = len(assets) + len(edges)
		}
		assert.Equal(t, want, noted)
		assert.Equal(t, want, written, "all that was written is noted")
	}
}

func TestWhatARunCutShortWroteIsRememberedWhileTheSourceIsAway(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	named := func(names ...string) (assets []CreateAssetInput) {
		for _, name := range names {
			mrn := "mrn://asset/table/postgresql/" + name
			assets = append(assets, CreateAssetInput{Name: name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}})
		}
		return assets
	}
	e.run(t, "described", "schedule:1", named("kept"), nil, nil)
	e.cutShort(t, "schedule:1", plugin.StatusFailed, named("kept", "first"))
	// The one after it ends before it gets to what is gone.
	ctx, cut := context.WithCancel(t.Context())
	left := 1
	service := NewService(cutAfter{NewPostgresRepository(e.pool), &left, cut}, asset.NewService(asset.NewPostgresRepository(e.pool, recorderStub{})), e.lineage, nil, e.docs, recorderStub{})
	second, err := service.StartRunAs(t.Context(), "described", "postgresql", "tester", "schedule:1", plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = service.ProcessEntities(ctx, second.RunID, named("second", "kept"), nil, nil, nil, nil, "described", "postgresql")
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, service.CompleteRun(t.Context(), second.RunID, plugin.StatusFailed, nil, stoppedRun))
	require.Equal(t, []string{"first", "kept", "second"}, e.names(t))
	for range 12 {
		run, err := e.service.StartRunAs(t.Context(), "described", "postgresql", "tester", "schedule:1", plugin.RawPluginConfig{})
		require.NoError(t, err)
		require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, plugin.StatusFailed, nil, "connection refused"))
	}
	// A run that finds nothing keeps what the ones cut short wrote too, and hands it on.
	empty, err := e.service.StartRunAs(t.Context(), "described", "postgresql", "tester", "schedule:1", plugin.RawPluginConfig{})
	require.NoError(t, err)
	response, err := e.service.ProcessEntities(ReadInFull(t.Context()), empty.RunID, nil, nil, nil, nil, nil, "described", "postgresql")
	require.NoError(t, err)
	require.Len(t, response.Warnings, 1)
	assert.Contains(t, response.Warnings[0], "kept the 3 assets it knew")
	require.NoError(t, e.service.CompleteRun(t.Context(), empty.RunID, plugin.StatusCompleted, nil, ""))
	require.Equal(t, []string{"first", "kept", "second"}, e.names(t))
	e.run(t, "described", "schedule:1", named("kept"), nil, nil)
	assert.Equal(t, []string{"kept"}, e.names(t))
}

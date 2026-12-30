package suggest

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

type recorderStub struct{ metrics.Recorder }

func (recorderStub) RecordDBQuery(context.Context, string, time.Duration, bool) {}

type env struct {
	t         *testing.T
	db        *pgxpool.Pool
	runs      runs.Service
	schedules *runs.ScheduleService
	suggest   *Service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := pgtest.TempDB(t)
	assets := asset.NewService(asset.NewPostgresRepository(db, recorderStub{}))
	manifest, err := install.CoreManifest()
	require.NoError(t, err)
	e := &env{
		t: t, db: db,
		runs:      runs.NewService(runs.NewPostgresRepository(db), assets, lineage.NewService(lineage.NewPostgresRepository(db), assets), nil, assetdocs.NewService(assetdocs.NewPostgresRepository(db)), recorderStub{}),
		schedules: runs.NewScheduleService(runs.NewSchedulePostgresRepository(db)),
		suggest:   NewService(db, manifest, Here{}),
	}
	// The server these tests run on is no part of the hosts they make up.
	e.suggest.answers = func(context.Context) (ownDatabase, error) { return ownDatabase{}, nil }
	e.runs.SetFinishObserver(e.suggest)
	return e
}

func (e *env) connect(name, plugin string, config map[string]any) *runs.Schedule {
	e.t.Helper()
	s, err := e.schedules.CreateSchedule(e.t.Context(), name, plugin, config, "", true, false, false, nil)
	require.NoError(e.t, err)
	return s
}

// ran is a container as the Docker plugin sends it.
func ran(name, image string, more map[string]any) runs.CreateAssetInput {
	mrn := "mrn://asset/container/docker/nas." + name
	metadata := map[string]any{"host": "nas", "image": image, "state": "running", "privileged": false}
	for k, v := range more {
		metadata[k] = v
	}
	return runs.CreateAssetInput{Name: name, MRN: &mrn, Type: "Container", Providers: []string{"Docker"}, Metadata: metadata}
}

func port(p string) map[string]any { return map[string]any{"ports": []any{p}} }

// scan is a run of a pipeline that finds these and ends as status.
func (e *env) scan(name, owner string, status plugin.RunStatus, found ...runs.CreateAssetInput) {
	e.t.Helper()
	ctx := e.t.Context()
	run, err := e.runs.StartRunAs(ctx, name, "docker", "tester", owner, plugin.RawPluginConfig{})
	require.NoError(e.t, err)
	// The scheduler writes nothing for a run that failed.
	if status == plugin.StatusCompleted {
		_, err = e.runs.ProcessEntities(ctx, run.RunID, found, nil, nil, nil, nil, name, "docker")
		require.NoError(e.t, err)
	}
	require.NoError(e.t, e.runs.CompleteRun(ctx, run.RunID, status, &plugin.RunSummary{}, ""))
}

func (e *env) list() []string {
	e.t.Helper()
	all, err := e.suggest.List(e.t.Context())
	require.NoError(e.t, err)
	out := []string{}
	for _, s := range all {
		out = append(out, s.PluginID+" "+s.Address)
	}
	return out
}

func (e *env) eventually(want ...string) {
	e.t.Helper()
	if want == nil {
		want = []string{}
	}
	require.EventuallyWithT(e.t, func(c *assert.CollectT) { assert.Equal(c, want, e.list()) }, 10*time.Second, 20*time.Millisecond)
}

func TestConnectingDockerOffersItsDatabases(t *testing.T) {
	e := newEnv(t)
	docker := e.connect("containers", "docker", map[string]any{"host": "/var/run/docker.sock"})
	owner := "schedule:" + docker.ID
	db, cache := ran("shop-db", "postgres:17", port("5432:5432/tcp")), ran("cache", "redis:8", port("6379:6379/tcp"))
	app := ran("shop", "example/shop:4", port("8080:8080/tcp"))

	assert.Empty(t, e.list(), "nothing before the first run")
	e.scan("containers", owner, plugin.StatusCompleted, db, cache, app)
	e.eventually("postgresql localhost:5432", "redis localhost:6379")

	// Connected: gone at once, without another run.
	warehouse := e.connect("shop", "postgresql", map[string]any{"host": "localhost", "port": 5432})
	assert.Equal(t, []string{"redis localhost:6379"}, e.list())
	require.NoError(t, e.schedules.DeleteSchedule(t.Context(), warehouse.ID))
	assert.Len(t, e.list(), 2, "back once the pipeline is deleted")

	// Ignored: not back after three runs, nor when it goes and comes back.
	all, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	require.NoError(t, e.suggest.Ignore(t.Context(), all[0].ID, "alice", false))
	require.ErrorIs(t, e.suggest.Ignore(t.Context(), all[0].ID, "alice", false), ErrNotFound)
	for range 3 {
		e.scan("containers", owner, plugin.StatusCompleted, db, cache, app)
	}
	e.scan("containers", owner, plugin.StatusCompleted, cache)
	e.scan("containers", owner, plugin.StatusCompleted, db, cache, ran("new-db", "postgres:18", port("5434:5432/tcp")))
	e.eventually("postgresql localhost:5434", "redis localhost:6379")

	// Removed: gone after the next run.
	e.scan("containers", owner, plugin.StatusCompleted, db, app)
	e.eventually()

	// The pipeline's clues go with it, and what was ignored stays.
	e.scan("containers", owner, plugin.StatusCompleted, db, cache)
	e.eventually("redis localhost:6379")
	require.NoError(t, e.schedules.DeleteSchedule(t.Context(), docker.ID))
	assert.Empty(t, e.list())
	var left int
	require.NoError(t, e.db.QueryRow(t.Context(), `SELECT count(*) FROM source_clues WHERE kind = 'ignored'`).Scan(&left))
	assert.Equal(t, 1, left)
}

func TestWhatLeavesNoClue(t *testing.T) {
	e := newEnv(t)
	docker := e.connect("containers", "docker", map[string]any{"host": "/var/run/docker.sock"})
	owner := "schedule:" + docker.ID
	published := func(more map[string]any) map[string]any {
		more["ports"] = []any{"5432:5432/tcp"}
		return more
	}
	db := ran("shop-db", "postgres:17", port("5432:5432/tcp"))

	e.scan("containers", "user:1", plugin.StatusCompleted, db)
	e.scan("containers", owner, plugin.StatusCompleted,
		ran("stopped", "postgres:17", published(map[string]any{"state": "exited"})),
		ran("test", "postgres:17", published(map[string]any{"label_names": []any{"org.testcontainers", "org.testcontainers.lang"}})),
		ran("odd", "postgres:17", map[string]any{"ports": "5432:5432/tcp"}),
		ran("cache", "redis:8", port("6379:6379/tcp")),
	)
	e.eventually("redis localhost:6379")

	// A run that failed says nothing about what is still there.
	e.scan("containers", owner, plugin.StatusFailed, db)
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, []string{"redis localhost:6379"}, e.list())
}

// A database that someone catalogs with the CLI is connected, though Marmot has no pipeline for it.
func TestWhatTheCLICatalogsIsConnected(t *testing.T) {
	e := newEnv(t)
	docker := e.connect("containers", "docker", map[string]any{"host": "tcp://nas.example.com:2376"})
	e.scan("containers", "schedule:"+docker.ID, plugin.StatusCompleted, ran("shop-db", "postgres:17", port("5432:5432/tcp")))
	e.eventually("postgresql nas.example.com:5432")

	run, err := e.runs.StartRunAs(t.Context(), "shop", "postgresql", "tester", "user:1", nil)
	require.NoError(t, err)
	_, err = e.db.Exec(t.Context(), `UPDATE runs SET config = '{"host": "nas.example.com", "password": "********"}' WHERE run_id = $1`, run.RunID)
	require.NoError(t, err)
	assert.Len(t, e.list(), 1, "a run that has not succeeded connects nothing")
	require.NoError(t, e.runs.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, nil, ""))
	assert.Empty(t, e.list())
}

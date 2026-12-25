package runs

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// oneByOne refuses to write links together, so a run writes each by itself.
type oneByOne struct{ lineage.Service }

func (oneByOne) DeclareLineages(context.Context, []lineage.Declared, string, func(*pgx.Batch, []lineage.Declaration)) ([]lineage.Declaration, error) {
	return nil, errors.New("one by one")
}

// singles counts the links that were not written together.
type singles struct {
	lineage.Service
	single int
}

func (s *singles) DeclareLineage(ctx context.Context, source, target, kind, job, by string, columns []lineage.ColumnEdge) (lineage.DeclareOutcome, error) {
	s.single++
	return s.Service.DeclareLineage(ctx, source, target, kind, job, by, columns)
}

func linkService(pool *pgxpool.Pool, wrap func(lineage.Service) lineage.Service) (Service, asset.Service, lineage.Service) {
	assets := asset.NewService(asset.NewPostgresRepository(pool, recorderStub{}))
	edges := wrap(lineage.NewService(lineage.NewPostgresRepository(pool), assets))
	return NewService(NewPostgresRepository(pool), assets, edges, nil, nil, recorderStub{}), assets, edges
}

func tableMRN(name string) string { return "mrn://asset/table/postgresql/" + name }

func stringsOf(t *testing.T, pool *pgxpool.Pool, query string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), query)
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return out
}

// What two pipelines leave behind over several runs is the same whether their links are written together or one by one: links they share, links sent twice, taken off, gone, waiting for an asset, of an asset to itself, with columns and jobs, under a partitioned table and by an earlier name.
func TestLinksWrittenTogetherAreThoseWrittenOneByOne(t *testing.T) {
	t.Parallel()
	const tables = 14
	for seed := range uint64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			var left [2][]string
			for way, wrap := range []func(lineage.Service) lineage.Service{
				func(s lineage.Service) lineage.Service { return s },
				func(s lineage.Service) lineage.Service { return oneByOne{s} },
			} {
				pool, rnd := pgtest.TempDB(t), rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // a repeatable test
				service, assets, edges := linkService(pool, wrap)
				var said []string
				for round := range 7 {
					var sent []CreateAssetInput
					// The last tables come only later, so links wait for them.
					for i := range min(tables, 9+round) {
						in := tableInput(fmt.Sprintf("t%d", i))
						if i < 3 {
							in.Metadata = map[string]any{"partition_key": "day"}
						}
						sent = append(sent, in)
					}
					var links []LineageInput
					for range 40 {
						l := LineageInput{Type: []string{"DEPENDS_ON", "CONTAINS", "FEEDS", ""}[rnd.IntN(4)]}
						l.Source = tableMRN(fmt.Sprintf("t%d", rnd.IntN(tables)))
						l.Target = "mrn://table/postgresql/" + fmt.Sprintf("t%d", rnd.IntN(tables))
						if rnd.IntN(4) == 0 {
							l.JobMRN = tableMRN("t1")
						}
						if rnd.IntN(3) == 0 {
							l.ColumnLineage = []lineage.ColumnEdge{{FromColumns: []string{fmt.Sprint(rnd.IntN(2))}, ToColumn: "id"}}
						}
						links = append(links, l)
					}
					if rnd.IntN(3) == 0 {
						links = append(links, LineageInput{Source: "no mrn", Target: tableMRN("t1")}, LineageInput{Target: tableMRN("t1")})
					}
					out, _ := processRun(t, service, []string{"one", "two"}[round%2], sent, links)
					for _, l := range out.Lineage {
						said = append(said, fmt.Sprint(round, l.Source, l.Target, l.Type, l.Status, l.Error))
					}
					// A person draws one and takes one off.
					a, b := tableMRN(fmt.Sprintf("t%d", rnd.IntN(8))), tableMRN("t8")
					if a != b {
						_, err := edges.CreateDirectLineage(t.Context(), a, b, "DEPENDS_ON", "")
						require.NoError(t, err)
					}
					if edge, err := edges.FindEdge(t.Context(), tableMRN("t1"), tableMRN("t2"), "DEPENDS_ON"); err == nil && edge != nil {
						require.NoError(t, edges.DeleteDirectLineage(t.Context(), edge.ID))
					}
					if round == 4 {
						merged, err := assets.GetByMRN(t.Context(), tableMRN("t7"))
						require.NoError(t, err)
						require.NoError(t, assets.MoveMRN(t.Context(), merged.ID, tableMRN("t7-moved"), "test"))
					}
				}
				left[way] = slices.Concat(said,
					stringsOf(t, pool, `SELECT concat_ws('|', source_mrn, target_mrn, type, origin, job_mrn, declared_by, column_lineage) FROM lineage_edges ORDER BY 1`),
					stringsOf(t, pool, `SELECT concat_ws('|', ev.event_type, ev.event_data) FROM lineage_edges e JOIN lineage_events ev USING (event_id) ORDER BY 1`),
					stringsOf(t, pool, `SELECT concat_ws('|', r.pipeline_name, row_number() OVER (PARTITION BY c.entity_mrn ORDER BY r.started_at), c.entity_mrn, c.operation, c.source_fields) FROM run_checkpoints c JOIN runs r ON r.id = c.run_id ORDER BY 1`),
					stringsOf(t, pool, `SELECT concat_ws('|', row_number() OVER (PARTITION BY c.entity_mrn ORDER BY r.started_at), c.entity_mrn, c.entity_name, c.status) FROM run_entities c JOIN runs r ON r.id = c.run_id ORDER BY 1`),
					stringsOf(t, pool, `SELECT concat_ws('|', a.mrn, ARRAY(SELECT t.mrn FROM unnest(p.tables) x JOIN assets t ON t.id = x ORDER BY 1)) FROM asset_partitions p JOIN assets a ON a.id = p.asset_id ORDER BY 1`))
			}
			require.NotEmpty(t, left[0])
			assert.Equal(t, left[1], left[0])
		})
	}
}

// manyLinks is a run of a schema with n tables that each depend on the one before.
func manyLinks(n int) (assets []CreateAssetInput, links []LineageInput) {
	for i := range n + 1 {
		assets = append(assets, tableInput(fmt.Sprintf("t%d", i)))
		if i > 0 {
			links = append(links, LineageInput{Source: tableMRN(fmt.Sprintf("t%d", i-1)), Target: tableMRN(fmt.Sprintf("t%d", i)), Type: "DEPENDS_ON"})
		}
	}
	return assets, links
}

// Somebody who changes an asset or a link while the run writes loses nothing, and the run does not wait for them with its own locks held.
func TestWhatSomebodyHoldsIsWrittenByItself(t *testing.T) {
	t.Parallel()
	for name, hold := range map[string]string{
		"an asset that goes":  `SELECT 1 FROM assets WHERE mrn = 'mrn://asset/table/postgresql/t5' FOR UPDATE`,
		"a link that changes": `UPDATE lineage_edges SET last_seen_at = now() WHERE source_mrn = 'mrn://asset/table/postgresql/t3'`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := pgtest.TempDB(t)
			counted := &singles{}
			service, _, edges := linkService(pool, func(s lineage.Service) lineage.Service { counted.Service = s; return counted })
			assets, links := manyLinks(8)
			processRun(t, service, "one", assets, links[:4])
			require.Zero(t, counted.single)

			held, err := pool.Begin(t.Context())
			require.NoError(t, err)
			defer func() { _ = held.Rollback(context.Background()) }()
			_, err = held.Exec(t.Context(), hold)
			require.NoError(t, err)
			run, err := service.StartRun(t.Context(), "two", "postgresql", "tester", plugin.RawPluginConfig{})
			require.NoError(t, err)
			done := make(chan error, 1)
			go func() {
				_, err := service.ProcessEntities(context.Background(), run.RunID, nil, links, nil, nil, nil, "two", "postgresql")
				done <- err
			}()
			// The links nobody holds are there while the run waits for the held one.
			require.Eventually(t, func() bool {
				edge, err := edges.FindEdge(context.Background(), tableMRN("t6"), tableMRN("t7"), "DEPENDS_ON")
				return err == nil && edge != nil
			}, 20*time.Second, 20*time.Millisecond)
			select {
			case err := <-done:
				t.Fatalf("the run went on without the link that is held: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			require.NoError(t, held.Commit(t.Context()))
			require.NoError(t, <-done)
			assert.NotZero(t, counted.single)
			assert.Len(t, stringsOf(t, pool, `SELECT id::text FROM lineage_edges WHERE declared_by = 'two'`), 8)
		})
	}
}

// What a person saves on an asset does not wait for the links written at it.
func TestASaveDoesNotWaitForLinks(t *testing.T) {
	t.Parallel()
	pool := pgtest.TempDB(t)
	service, assets, _ := linkService(pool, func(s lineage.Service) lineage.Service { return s })
	tables, _ := manyLinks(2)
	processRun(t, service, "one", tables, nil)
	saved, err := assets.GetByMRN(t.Context(), tableMRN("t1"))
	require.NoError(t, err)
	during := false
	_, err = lineage.NewPostgresRepository(pool).DeclareLineages(t.Context(), []lineage.Declared{{Source: tableMRN("t0"), Target: tableMRN("t1"), Type: "DEPENDS_ON"}}, "one", func(*pgx.Batch, []lineage.Declaration) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_, err := assets.Update(ctx, saved.ID, asset.UpdateInput{UserDescription: ptr("Mine")})
		require.NoError(t, err)
		during = true
	})
	require.NoError(t, err)
	assert.True(t, during)
}

// A batch and the run's record of it are written together or not at all, and the next run brings the rest.
func TestLinksAndTheirRecordStayTogetherWhenARunIsCutOff(t *testing.T) {
	t.Parallel()
	pool := pgtest.TempDB(t)
	assets, links := manyLinks(linksAtOnce + 20)
	ctx, cut := context.WithCancel(t.Context())
	cutting := &cutAfterBatch{cut: cut}
	service, _, _ := linkService(pool, func(s lineage.Service) lineage.Service { cutting.Service = s; return cutting })
	run, err := service.StartRun(t.Context(), "one", "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = service.ProcessEntities(ctx, run.RunID, assets, links, nil, nil, nil, "one", "postgresql")
	require.ErrorContains(t, err, "cut short")
	require.NoError(t, service.CompleteRun(t.Context(), run.RunID, plugin.StatusFailed, &plugin.RunSummary{}, "cut"))
	count := func(q string) string { return stringsOf(t, pool, q)[0] }
	assert.Equal(t, fmt.Sprint(linksAtOnce), count(`SELECT count(*)::text FROM lineage_edges`))
	assert.Equal(t, fmt.Sprint(linksAtOnce), count(`SELECT count(*)::text FROM run_checkpoints WHERE entity_type = 'lineage'`))
	assert.Equal(t, fmt.Sprint(linksAtOnce), count(`SELECT count(*)::text FROM run_entities WHERE entity_type = 'lineage'`))

	cutting.cut = func() {}
	processRun(t, service, "one", assets, links)
	assert.Equal(t, fmt.Sprint(len(links)), count(`SELECT count(*)::text FROM lineage_edges`))
}

type cutAfterBatch struct {
	lineage.Service
	cut func()
}

func (c *cutAfterBatch) DeclareLineages(ctx context.Context, edges []lineage.Declared, by string, alongside func(*pgx.Batch, []lineage.Declaration)) ([]lineage.Declaration, error) {
	defer c.cut()
	return c.Service.DeclareLineages(ctx, edges, by, alongside)
}

// Runs that send the same links in another order, merges and deletions at once: every link is there once, none at an asset that is gone, and nobody is told of a deadlock.
func TestLinksOfRunsAtOnceBesideMerges(t *testing.T) {
	t.Parallel()
	pool := pgtest.TempDB(t)
	service, assets, _ := linkService(pool, func(s lineage.Service) lineage.Service { return s })
	tables, links := manyLinks(120)
	for i := range 40 {
		tables = append(tables, tableInput(fmt.Sprintf("old%d", i)))
		links = append(links, LineageInput{Source: tableMRN(fmt.Sprintf("old%d", i)), Target: tableMRN("t0"), Type: "CONTAINS"},
			LineageInput{Source: tableMRN("t100"), Target: tableMRN(fmt.Sprintf("old%d", i)), Type: "DEPENDS_ON"})
	}
	processRun(t, service, "first", tables, links[:60])
	ids := func(name string) string {
		a, err := assets.GetByMRN(t.Context(), tableMRN(name))
		require.NoError(t, err)
		return a.ID
	}
	var pairs [][2]string
	for i := range 40 {
		pairs = append(pairs, [2]string{ids(fmt.Sprintf("old%d", i)), ids(fmt.Sprintf("t%d", i))})
	}
	before := deadlocks(t, pool)
	repo := asset.NewPostgresRepository(pool, recorderStub{})
	var wg sync.WaitGroup
	for n := range 4 {
		wg.Go(func() {
			mixed := slices.Clone(links)
			rnd := rand.New(rand.NewPCG(uint64(n), 2)) //nolint:gosec // a repeatable test
			for range 4 {
				rnd.Shuffle(len(mixed), func(i, j int) { mixed[i], mixed[j] = mixed[j], mixed[i] })
				name := fmt.Sprintf("p%d", n)
				run, err := service.StartRun(context.Background(), name, "postgresql", "tester", plugin.RawPluginConfig{})
				if assert.NoError(t, err) {
					_, err = service.ProcessEntities(context.Background(), run.RunID, nil, mixed, nil, nil, nil, name, "postgresql")
					assert.NoError(t, err)
				}
			}
		})
	}
	wg.Go(func() {
		for _, p := range pairs {
			assert.NoError(t, repo.MergeAssets(context.Background(), p[0], p[1]))
		}
	})
	wg.Wait()
	assert.Equal(t, before, deadlocks(t, pool))
	assert.Empty(t, stringsOf(t, pool, `SELECT source_mrn || ' ' || target_mrn FROM lineage_edges e WHERE NOT EXISTS (SELECT 1 FROM assets WHERE mrn = e.source_mrn) OR NOT EXISTS (SELECT 1 FROM assets WHERE mrn = e.target_mrn)`))
	assert.Len(t, stringsOf(t, pool, `SELECT DISTINCT source_mrn || target_mrn FROM lineage_edges WHERE type = 'DEPENDS_ON' AND target_mrn LIKE '%/t%' AND source_mrn LIKE '%/t%'`), 160)
}

func deadlocks(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	time.Sleep(1200 * time.Millisecond) // the server's counts lag by a second
	return stringsOf(t, pool, `SELECT deadlocks::text FROM pg_stat_database WHERE datname = current_database()`)[0]
}

// A link that another pipeline declared and whose columns differ is taken over without a wait for whoever merges, moves or deletes one of its assets, who waits for the link's own row and would be the victim of a deadlock.
func TestTakingALinkOverWithItsColumnsWaitsForNobody(t *testing.T) {
	t.Parallel()
	pool := pgtest.TempDB(t)
	service, _, _ := linkService(pool, func(s lineage.Service) lineage.Service { return s })
	assets, links := manyLinks(2)
	processRun(t, service, "one", assets, links)
	merge, err := pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = merge.Rollback(context.Background()) }()
	_, err = merge.Exec(t.Context(), `SELECT 1 FROM assets WHERE mrn = $1 FOR UPDATE`, tableMRN("t0"))
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, err = lineage.NewPostgresRepository(pool).DeclareLineages(ctx, []lineage.Declared{{Source: tableMRN("t0"), Target: tableMRN("t1"), Type: "DEPENDS_ON",
		ColumnLineage: []lineage.ColumnEdge{{FromColumns: []string{"a"}, ToColumn: "b"}}}}, "two", nil)
	assert.NoError(t, err, "the batch waits for the asset while it holds the link")
}

// A person who deletes an asset while a run writes links at it gets it deleted, and no error.
func TestAnAssetIsDeletedBesideTheLinksWrittenAtIt(t *testing.T) {
	t.Parallel()
	pool := pgtest.TempDB(t)
	service, assets, _ := linkService(pool, func(s lineage.Service) lineage.Service { return s })
	tables, _ := manyLinks(2)
	processRun(t, service, "one", tables, nil)
	gone, err := assets.GetByMRN(t.Context(), tableMRN("t1"))
	require.NoError(t, err)
	deleted := make(chan error, 1)
	_, err = lineage.NewPostgresRepository(pool).DeclareLineages(t.Context(), []lineage.Declared{{Source: tableMRN("t0"), Target: tableMRN("t1"), Type: "DEPENDS_ON"}}, "one", func(*pgx.Batch, []lineage.Declaration) {
		go func() { deleted <- assets.Delete(context.Background(), gone.ID) }()
		require.Eventually(t, func() bool {
			var waits bool
			return pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waits) == nil && waits
		}, 10*time.Second, 5*time.Millisecond)
	})
	require.NoError(t, err)
	assert.NoError(t, <-deleted)
}

// A job that cannot be a name fails the link that names it, and none of the others.
func TestALinkWithABadJobFailsAlone(t *testing.T) {
	t.Parallel()
	pool := pgtest.TempDB(t)
	service, _, _ := linkService(pool, func(s lineage.Service) lineage.Service { return s })
	assets, links := manyLinks(5)
	links[2].JobMRN = "mrn://asset/job/airflow/a\x00b"
	run, err := service.StartRun(t.Context(), "one", "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	out, err := service.ProcessEntities(t.Context(), run.RunID, assets, links, nil, nil, nil, "one", "postgresql")
	require.NoError(t, err)
	for i, l := range out.Lineage {
		want := StatusCreated
		if i == 2 {
			want = StatusFailed
		}
		assert.Equal(t, want, l.Status, "link %d", i)
	}
}

// A run that is cut stops soon also among links that are written one by one, such as those of a table to its partitions.
func TestARunThatIsCutStopsAmongLinksWrittenByThemselves(t *testing.T) {
	t.Parallel()
	pool := pgtest.TempDB(t)
	ctx, cut := context.WithCancel(t.Context())
	defer cut()
	counted := &cutAfterOne{cut: cut}
	service, _, _ := linkService(pool, func(s lineage.Service) lineage.Service { counted.Service = s; return counted })
	assets, links := manyLinks(60)
	assets[0].Metadata = map[string]any{"partition_key": "day"}
	for i := range links {
		links[i].Source, links[i].Type = tableMRN("t0"), "CONTAINS"
	}
	run, err := service.StartRun(t.Context(), "one", "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = service.ProcessEntities(ctx, run.RunID, assets, links, nil, nil, nil, "one", "postgresql")
	require.ErrorContains(t, err, "cut short")
	assert.Equal(t, 1, counted.after, "links written after the cut")
}

type cutAfterOne struct {
	lineage.Service
	cut   func()
	after int
}

func (c *cutAfterOne) DeclareLineage(ctx context.Context, source, target, kind, job, by string, columns []lineage.ColumnEdge) (lineage.DeclareOutcome, error) {
	c.cut()
	c.after++
	return c.Service.DeclareLineage(ctx, source, target, kind, job, by, columns)
}

type toldEdges []string

func (e *toldEdges) LineageChanged(_ context.Context, source, target string, added bool) {
	*e = append(*e, fmt.Sprint(source, " ", target, " ", added))
}

// Only links that are new are told, once each, and a run that sends the same again tells nothing.
func TestOnlyNewLinksAreTold(t *testing.T) {
	t.Parallel()
	service, _, edges := linkService(pgtest.TempDB(t), func(s lineage.Service) lineage.Service { return s })
	var told toldEdges
	edges.SetEdgeObserver(&told)
	assets, links := manyLinks(3)
	processRun(t, service, "one", assets, links[:2])
	require.Len(t, told, 2)
	processRun(t, service, "two", assets, append(links, links[2]))
	assert.Equal(t, toldEdges{
		tableMRN("t0") + " " + tableMRN("t1") + " true", tableMRN("t1") + " " + tableMRN("t2") + " true", tableMRN("t2") + " " + tableMRN("t3") + " true",
	}, told)
}

// A link that exists is declared again without a read of every other link.
func TestAnExistingLinkIsDeclaredWithoutReadingTheOthers(t *testing.T) {
	t.Parallel()
	cfg := pgtest.TempDB(t).Config().Copy()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	const links = 20000
	_, err = pool.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT gen_random_uuid()::text, 't' || g, 'mrn://asset/table/postgresql/t' || g, 'Table', '{PostgreSQL}', 'tester' FROM generate_series(0, $1::int) g`, links)
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(), `WITH ev AS (INSERT INTO lineage_events (event_time, event_type, event_data) VALUES (now(), 'DIRECT', '{}') RETURNING event_id)
		INSERT INTO lineage_edges (source_mrn, target_mrn, event_id, type, origin, declared_by) SELECT 'mrn://asset/table/postgresql/t' || g, 'mrn://asset/table/postgresql/t' || g + 1, event_id, 'DEPENDS_ON', 'declared', 'one' FROM ev, generate_series(0, $1::int - 1) g`, links)
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(), `ANALYZE lineage_edges`)
	require.NoError(t, err)
	read := func() int {
		_, err := pool.Exec(t.Context(), `SELECT pg_stat_force_next_flush()`)
		require.NoError(t, err)
		_, err = pool.Exec(t.Context(), `SELECT 1`)
		require.NoError(t, err)
		n, err := strconv.Atoi(stringsOf(t, pool, `SELECT seq_tup_read::text FROM pg_stat_user_tables WHERE relname = 'lineage_edges'`)[0])
		require.NoError(t, err)
		return n
	}
	before := read()
	repo := lineage.NewPostgresRepository(pool)
	for _, by := range []string{"one", "two", ""} {
		_, err = repo.CreateDeclaredLineage(t.Context(), tableMRN("t5"), tableMRN("t6"), "DEPENDS_ON", "", by, []lineage.ColumnEdge{{FromColumns: []string{"a"}, ToColumn: "b"}})
		require.NoError(t, err)
	}
	assert.Zero(t, read()-before, "links read one after another to change one link three times")
}

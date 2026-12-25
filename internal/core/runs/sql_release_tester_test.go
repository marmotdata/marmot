package runs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// This file uses nothing of the change itself, so it also compiles on the release before it: SQL_RELEASE_BINARY is a test binary built there, which TestSQLTester_Model runs for the runs made after going back.

// sqlHeard notes which fields of which asset people and agents are told of.
type sqlHeard struct {
	mu             sync.Mutex
	people, agents []sqlToldOf
}

type sqlToldOf struct {
	Name   string
	Fields []string
}

func (o *sqlHeard) OnAssetUpdated(_ context.Context, a *asset.Asset, _ string, fields []string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.people = append(o.people, sqlToldOf{*a.Name, fields})
}
func (o *sqlHeard) OnAssetDeleted(context.Context, *asset.Asset) {}
func (o *sqlHeard) AssetCreated(context.Context, *asset.Asset)   {}
func (o *sqlHeard) AssetUpdated(_ context.Context, a *asset.Asset, fields []string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.agents = append(o.agents, sqlToldOf{*a.Name, fields})
}
func (o *sqlHeard) AssetDeleted(context.Context, *asset.Asset) {}

// oneRun is a run as another binary can make it.
type oneRun struct {
	Pipeline, Owner string
	End             plugin.RunStatus
	Unsure          bool // the plugin doesn't say what it could not read
	Assets          []CreateAssetInput
	Edges           []LineageInput
	Parts           []NotReadInput
}

type runOutcome struct {
	Status map[string]string // by the asset's name
	Agents []sqlToldOf
	People []sqlToldOf
}

func makeRun(ctx context.Context, svc Service, news *sqlHeard, r oneRun) (runOutcome, *ProcessAssetsResponse, error) {
	*news = sqlHeard{}
	out := runOutcome{Status: map[string]string{}}
	run, err := svc.StartRunAs(ctx, r.Pipeline, "proxmox", "tester", r.Owner, plugin.RawPluginConfig{})
	if err != nil {
		return out, nil, err
	}
	read := ReadInFull(ctx)
	if r.Unsure {
		read = ctx
	}
	response, err := svc.ProcessEntities(read, run.RunID, r.Assets, r.Edges, nil, nil, nil, r.Pipeline, "proxmox", r.Parts...)
	if err != nil {
		return out, nil, err
	}
	for _, a := range response.Assets {
		out.Status[a.Name] = a.Status
	}
	out.Agents, out.People = news.agents, news.people
	return out, response, svc.CompleteRun(ctx, run.RunID, r.End, &plugin.RunSummary{Warnings: response.Warnings}, "")
}

func runsOn(pool *pgxpool.Pool) (Service, asset.Service, *sqlHeard) {
	recorder, news := recorderStub{}, &sqlHeard{}
	assets := asset.NewService(asset.NewPostgresRepository(pool, recorder))
	assets.SetNotificationObserver(news)
	assets.AddChangeObserver(news)
	links := lineage.NewService(lineage.NewPostgresRepository(pool), assets)
	return NewService(NewPostgresRepository(pool), assets, links, glossary.NewService(glossary.NewPostgresRepository(pool, recorder)), nil, recorder), assets, news
}

// TestSQLTester_OneRun makes the run in the file SQL_RUN on the database SQL_RUN_DSN, for the model test of another release.
func TestSQLTester_OneRun(t *testing.T) {
	file := os.Getenv("SQL_RUN")
	if file == "" {
		t.Skip("SQL_RUN not set")
	}
	raw, err := os.ReadFile(file) //nolint:gosec // G304: the test that started this one named it
	require.NoError(t, err)
	var r oneRun
	require.NoError(t, json.Unmarshal(raw, &r))
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("SQL_RUN_DSN"))
	require.NoError(t, err)
	defer pool.Close()
	svc, _, news := runsOn(pool)
	out, _, err := makeRun(ctx, svc, news, r)
	require.NoError(t, err)
	raw, err = json.Marshal(out)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file+".out", raw, 0o600)) //nolint:gosec // G703: our own file
}

// statements counts what is sent to the database, which other work on the machine doesn't change.
type statements struct{ n atomic.Int64 }

func (c *statements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}
func (c *statements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestSQLTester_Cost times runs over SQL_COST views with SQL, or with SQL_COST_OF=owners those of a pipeline that gets another name or owner. Run it here and on the parent commit.
func TestSQLTester_Cost(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("SQL_COST"))
	if n == 0 {
		t.Skip("SQL_COST not set")
	}
	ctx := context.Background()
	config, counted := pgtest.TempDB(t).Config(), &statements{}
	config.ConnConfig.Tracer = counted
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	defer pool.Close()
	svc, _, news := runsOn(pool)
	make := func(withSQL bool, edition string) oneRun {
		r := oneRun{Pipeline: "lab", Owner: "schedule:1", End: plugin.StatusCompleted}
		language := "sql"
		for d := range 10 {
			r.Assets = append(r.Assets, lab("database", fmt.Sprintf("d%d", d)))
		}
		for i := range n {
			a := lab("view", fmt.Sprintf("v%d", i))
			a.Metadata = map[string]interface{}{"rows": i, "owner": "sales"}
			if withSQL {
				q := fmt.Sprintf("SELECT o.id, o.total, c.name FROM orders_%d o JOIN customers c ON c.id = o.customer_id WHERE o.day > now() - interval '30 days' -- %s", i, edition)
				a.Query, a.QueryLanguage = &q, &language
			}
			r.Assets = append(r.Assets, a)
			r.Edges = append(r.Edges, edge("CONTAINS", labMRN("database", fmt.Sprintf("d%d", i%10)), *a.MRN))
		}
		return r
	}
	timed := func(what string, r oneRun) {
		start, before := time.Now(), counted.n.Load()
		_, _, err := makeRun(ctx, svc, news, r)
		require.NoError(t, err)
		fmt.Printf("COST %-42s %7d ms %7d statements\n", what, time.Since(start).Milliseconds(), counted.n.Load()-before)
	}
	strip := func() {
		_, err := pool.Exec(ctx, `UPDATE run_checkpoints SET source_fields = source_fields[1:1]`)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `VACUUM ANALYZE`)
		require.NoError(t, err)
	}
	timed("creating them", make(true, "a"))
	if os.Getenv("SQL_COST_OF") == "owners" {
		as := func(pipeline, owner string) oneRun {
			r := make(true, "a")
			r.Pipeline, r.Owner = pipeline, owner
			return r
		}
		const schedule = "schedule:00000000-0000-0000-0000-0000000000aa"
		for _, w := range [][2]string{{"owned", ""}, {"owned", ""}, {"owned", "user:1"}, {"owned", "user:1"}, {"owned", "user:1/home"}, {"owned", "user:1/home"}, {"named", schedule}, {"named", schedule}, {"renamed", schedule}, {"renamed", schedule}} {
			timed(fmt.Sprintf("%s as %q", w[0], strings.Replace(w[1], schedule, "schedule", 1)), as(w[0], w[1]))
		}
		return
	}
	strip()
	timed("first run after the upgrade, same SQL", make(true, "a"))
	for range 5 {
		timed("unchanged", make(true, "a"))
	}
	strip()
	timed("first run after the upgrade, other SQL", make(true, "b"))
	for range 3 {
		timed("no SQL could be read", make(false, ""))
	}
	timed("every SQL changed", make(true, "c"))
	_, err = pool.Exec(ctx, `INSERT INTO asset_contributions (asset_id, writer, role, fields)
		SELECT id, 'api:service_account:1', 'manual', '{"query": "select 1", "query_language": "sql"}' FROM assets WHERE type = 'view'`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE assets SET query = 'select 1', query_language = 'sql' WHERE type = 'view'`)
	require.NoError(t, err)
	for range 3 {
		timed("unchanged, someone above has other SQL", make(true, "c"))
	}
	for range 2 {
		timed("not read, someone above has other SQL", make(false, ""))
	}
}

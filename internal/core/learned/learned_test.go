package learned

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/suggest"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

var (
	noon    = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	admin   = auth.NewServiceAccountPrincipal("admin", "admin", nil, []string{"assets:view", "assets:manage", "ingestion:view"})
	reader  = auth.NewServiceAccountPrincipal("reader", "reader", nil, []string{"assets:view"})
	visitor = auth.NewUserPrincipal(&user.User{ID: "v", Username: "anonymous"})
)

// allBut sees everything but some things.
type allBut []string

func (h allBut) Sees(_ context.Context, _ auth.Principal, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = !slices.Contains(h, id)
	}
	return out, nil
}

func (h allBut) SeesEverything(context.Context, auth.Principal) (bool, error) {
	return len(h) == 0, nil
}

// found is what was measured, as given.
type found struct {
	joins    []tablefacts.LearnedJoin
	counted  []tablefacts.CountedTable
	spans    map[string]tablefacts.Span
	guesses  []tablefacts.LearnedGuess
	replaced []tablefacts.ReplacedTable
	doing    *tablefacts.Doing
	asked    atomic.Int32
	slow     time.Duration
}

func (f *found) AllJoins(context.Context, tablefacts.Sees) ([]tablefacts.LearnedJoin, error) {
	f.asked.Add(1)
	time.Sleep(f.slow)
	return f.joins, nil
}

func (f *found) CountedTables(context.Context) ([]tablefacts.CountedTable, error) {
	return slices.Clone(f.counted), nil
}

func (f *found) Spans(context.Context, []string) (map[string]tablefacts.Span, error) {
	return f.spans, nil
}

func (f *found) Guesses(context.Context, tablefacts.Sees, int) ([]tablefacts.LearnedGuess, error) {
	return f.guesses, nil
}

func (f *found) AllReplaced(context.Context, tablefacts.Sees) ([]tablefacts.ReplacedTable, error) {
	return f.replaced, nil
}

func (f *found) Doing() *tablefacts.Doing { return f.doing }

type bench struct {
	*testing.T
	db    *pgxpool.Pool
	facts *found
	event string
}

func newBench(t *testing.T) *bench {
	t.Helper()
	t.Parallel()
	return &bench{T: t, db: pgtest.TempDB(t), facts: &found{}}
}

func (b *bench) exec(sql string, args ...any) {
	b.Helper()
	_, err := b.db.Exec(b.Context(), sql, args...)
	require.NoError(b, err)
}

func (b *bench) add(ids ...string) {
	b.Helper()
	for _, id := range ids {
		b.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1::text, 'the ' || $1::text, 'mrn://asset/table/postgresql/' || $1::text, 'Table', '{PostgreSQL}', 'test')`, id)
	}
}

func (b *bench) link(from, kind, to, origin string) {
	b.Helper()
	if b.event == "" {
		b.event = uuid.NewString()
		b.exec(`INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ($1, now(), 'COMPLETE', '{}')`, b.event)
	}
	b.exec(`INSERT INTO lineage_edges (event_id, source_mrn, target_mrn, type, origin, created_at) VALUES ($1, 'mrn://asset/table/postgresql/' || $2::text, 'mrn://asset/table/postgresql/' || $3::text, $4, $5, $6)`, b.event, from, to, kind, origin, noon.Add(-time.Hour))
}

func (b *bench) service(hidden ...string) *Service {
	s := allBut(hidden)
	return New(b.db, s, user.NewPostgresRepository(b.db), b.facts, assetlinks.New(b.db, s), b.facts)
}

func (b *bench) of(s *Service, viewer auth.Principal, person bool) *Learned {
	b.Helper()
	got, err := s.Of(b.Context(), viewer, person)
	require.NoError(b, err)
	return got
}

func thing(id string) *asset.Asset { return &asset.Asset{ID: id} }

// shop has two tables that a join was found between, a third nobody but some may see, and what else there may be.
func (b *bench) shop() {
	b.Helper()
	b.add("orders", "customers", "pay", "shop")
	b.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by, is_stub) VALUES ('stub', 'stub', 'mrn://asset/table/postgresql/stub', 'Table', '{}', 'test', true)`)
	b.link("shop", "CONTAINS", "orders", "declared")
	b.link("orders", "FOREIGN_KEY", "pay", "declared")
	b.link("orders", "READS", "customers", "observed")
	b.facts.joins = []tablefacts.LearnedJoin{
		{From: thing("orders"), KnownJoin: tablefacts.KnownJoin{Columns: []string{"customer_id"}, To: thing("customers"), ToColumns: []string{"id"}, Values: 150, ValuesFound: 149, CheckedAt: noon}},
		{From: thing("orders"), Personal: true, KnownJoin: tablefacts.KnownJoin{Columns: []string{"email"}, To: thing("customers"), ToColumns: []string{"email"}, Values: 9, ValuesFound: 9, CheckedAt: noon.Add(-time.Minute)}},
	}
	b.facts.counted = []tablefacts.CountedTable{{ID: "orders", At: noon}, {ID: "pay", At: noon}}
	b.facts.guesses = []tablefacts.LearnedGuess{{Table: thing("orders"), Line: "abc", Column: "kind", At: noon}}
	b.facts.replaced = []tablefacts.ReplacedTable{{ID: "pay", Replaced: &asset.Replaced{ReplacedBy: asset.ReplacedBy{ID: "orders", SaidAt: noon.Add(-2 * time.Hour)}}}}
}

func TestWhatWasLearnedIsCountedAndNamed(t *testing.T) {
	b := newBench(t)
	b.shop()
	got := b.of(b.service(), admin, true)
	assert.Equal(t, 4, got.Things)
	assert.Equal(t, 2, got.Links)
	assert.Equal(t, 1, got.Contained)
	assert.Equal(t, Joins{Proved: 2}, got.Joins)
	assert.Equal(t, 2, got.Counted)
	assert.Equal(t, 1, got.Replaces)
	require.NotNil(t, got.LastLearnedAt)
	assert.True(t, noon.Equal(*got.LastLearnedAt))
	assert.False(t, got.Working)
	assert.Equal(t, []Doing{}, got.Now)
	require.Len(t, got.Newest, 3)
	all, some := int64(150), int64(149)
	assert.Equal(t, Item{
		What: WhatJoin, Of: "the orders", ID: "orders", MRN: "mrn://asset/table/postgresql/orders", With: "the customers", WithID: "customers", WithMRN: "mrn://asset/table/postgresql/customers",
		Standing: StandingFact, At: noon, Columns: []string{"customer_id"}, ToColumns: []string{"id"}, Values: &all, ValuesFound: &some,
	}, got.Newest[0])
	assert.Nil(t, got.Newest[1].Values, "a column about one person")
	assert.Nil(t, got.Newest[1].ValuesFound)
	assert.Equal(t, WhatReplaces, got.Newest[2].What)
	assert.Equal(t, []string{"orders", "pay", StandingLikely}, []string{got.Newest[2].ID, got.Newest[2].WithID, got.Newest[2].Standing}, "nobody confirmed it")
	require.Len(t, got.ToConfirm, 1)
	assert.Equal(t, "abc", got.ToConfirm[0].Line)
	assert.True(t, *got.ToConfirm[0].MayConfirm)

	s := b.service()
	assert.Empty(t, b.of(s, admin, false).ToConfirm, "a model may read this answer")
	assert.False(t, *b.of(s, reader, true).ToConfirm[0].MayConfirm)
	assert.True(t, *b.of(s, admin, true).ToConfirm[0].MayConfirm, "kept for all, yet each with their own right")
}

func TestAJoinIsAskedAboutAndToldAsWhoSaidSo(t *testing.T) {
	b := newBench(t)
	b.shop()
	said := tablefacts.Confirmed{By: "Ana", At: noon.Add(time.Hour)}
	join := tablefacts.KnownJoin{Columns: []string{"pay_id"}, To: thing("pay"), ToColumns: []string{"id"}, Values: 60, ValuesFound: 60, Doubt: tablefacts.DoubtCountsUp, Guess: true, CheckedAt: noon}
	unnumbered := join
	unnumbered.Values, unnumbered.ValuesFound = 0, 0
	b.facts.guesses = append(b.facts.guesses, tablefacts.LearnedGuess{Table: thing("orders"), Line: "j1", At: noon, Join: &join}, tablefacts.LearnedGuess{Table: thing("orders"), Line: "j2", At: noon, Join: &unnumbered})
	b.facts.joins[0].Confirmed, b.facts.joins[0].Proved = &said, true
	b.facts.joins[1].Confirmed = &said
	got := b.of(b.service(), admin, true)
	assert.Equal(t, Joins{Proved: 1, Confirmed: 1}, got.Joins, "one that a count shows too needs nobody's word")
	assert.Equal(t, &said, got.Newest[0].Confirmed)
	assert.True(t, said.At.Equal(got.Newest[0].At), "it was learned when they said so")
	assert.Nil(t, got.Newest[1].Confirmed)
	require.Len(t, got.ToConfirm, 3)
	q := got.ToConfirm[1]
	assert.Equal(t, []string{WhatJoin, "the orders", "the pay", StandingLikely, "j1", tablefacts.DoubtCountsUp}, []string{q.What, q.Of, q.With, q.Standing, q.Line, q.Doubt})
	assert.Equal(t, int64(60), *q.Values)
	assert.True(t, *q.MayConfirm)
	assert.Nil(t, got.ToConfirm[2].Values, "a column about one person")
	agent := b.of(b.service(), admin, false)
	assert.Empty(t, agent.ToConfirm)
	assert.Contains(t, agent.Said(), "People said of 1 more join that no source declares")
	assert.NotContains(t, strings.Join(agent.Named(strconv.Quote), " "), "Ana")
}

func TestAJoinThatIsInDisputeIsNoFactOnHome(t *testing.T) {
	b := newBench(t)
	b.shop()
	b.facts.joins[1].Confirmed, b.facts.joins[1].Against = &tablefacts.Confirmed{By: "Ana", At: noon.Add(time.Hour)}, true
	got := b.of(b.service(), admin, true)
	assert.Equal(t, Joins{Proved: 1}, got.Joins)
	assert.False(t, slices.ContainsFunc(got.Newest, func(i Item) bool { return i.Confirmed != nil }), "nothing here says that something speaks against it")
	assert.NotContains(t, strings.Join(b.of(b.service(), admin, false).Named(strconv.Quote), " "), "A person said that this is right")
}

func TestOnlyWhatIsSeenIsCounted(t *testing.T) {
	b := newBench(t)
	b.shop()
	got := b.of(b.service("pay"), admin, true)
	assert.Equal(t, 3, got.Things)
	assert.Equal(t, 1, got.Links)
	assert.Equal(t, 1, got.Counted)
	assert.Zero(t, got.Replaces)

	got = b.of(b.service(), visitor, true)
	assert.Equal(t, 4, got.Things)
	assert.Zero(t, got.Joins.Proved+got.Counted+got.Replaces+len(got.ToConfirm)+len(got.Newest))
}

func TestLinksBetweenSystemsAreCounted(t *testing.T) {
	b := newBench(t)
	b.add("dashboard", "database")
	b.exec(`INSERT INTO asset_contributions (asset_id, writer, role) VALUES ('dashboard', 'w', 'native'), ('database', 'w', 'native')`)
	b.exec(`WITH i AS (INSERT INTO asset_identifiers (asset_id, writer, relation, evidence, kind, value, standing) VALUES ('dashboard', 'w', 'served_by', 'address', 'host', 'db:5432', 1), ('database', 'w', '', '', 'host', 'db:5432', 1) RETURNING id, relation)
		INSERT INTO asset_links (pointer_id, answer_id, made_at) SELECT p.id, a.id, $1 FROM i p, i a WHERE p.relation <> '' AND a.relation = ''`, noon)
	got := b.of(b.service(), reader, false)
	assert.Equal(t, 1, got.BetweenSystems)
	assert.Equal(t, 1, got.Links)
	require.Len(t, got.Newest, 1)
	assert.Equal(t, WhatLink, got.Newest[0].What)
	assert.Equal(t, 0, b.of(b.service("database"), reader, false).Links)
}

func TestNothingConnected(t *testing.T) {
	b := newBench(t)
	got := b.of(b.service(), admin, true)
	assert.Equal(t, &Learned{Now: []Doing{}, Newest: []Item{}, ToConfirm: []Item{}}, got)
}

func TestNowIsWhatRuns(t *testing.T) {
	b := newBench(t)
	b.add("orders", "customers")
	b.exec(`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true), ('wiki', 'confluence', '{}', '', true, false, true)`)
	run := func(status string, more string) {
		b.exec(`INSERT INTO ingestion_job_runs (schedule_id, status, started_at, extracting_at, writing_at, updated_at) SELECT id, $1, now(), `+more+` FROM ingestion_schedules WHERE name = 'wiki'`, status)
	}
	run("pending", "NULL, NULL, now()")
	b.exec(`UPDATE ingestion_job_runs SET status = 'failed'`)
	run("running", "now(), NULL, now() - interval '10 minutes'")
	b.exec(`UPDATE ingestion_job_runs SET status = 'failed' WHERE updated_at < now() - interval '5 minutes'`)
	assert.Empty(t, b.of(b.service(), admin, false).Now, "waiting, over or cut off")
	run("running", "now(), NULL, now()")
	assert.Equal(t, []Doing{{Doing: Reading, Of: "wiki"}}, b.of(b.service(), admin, false).Now)
	b.exec(`UPDATE ingestion_job_runs SET writing_at = now() WHERE status = 'running'`)
	got := b.of(b.service(), admin, false)
	assert.Equal(t, []Doing{{Doing: Writing, Of: "wiki"}}, got.Now)
	assert.True(t, got.Working)
	assert.Empty(t, b.of(b.service(), reader, false).Now, "who may not view pipelines")
	b.exec(`UPDATE ingestion_job_runs SET status = 'succeeded'`)

	conn, err := b.db.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	lock := func(id int64) {
		_, err := conn.Exec(t.Context(), `SELECT pg_advisory_lock($1)`, id)
		require.NoError(t, err)
	}
	lock(tablefacts.CountingLock("shop"))
	assert.Equal(t, []Doing{{Doing: Counting, Of: "shop"}}, b.of(b.service(), admin, false).Now, "another server counts")
	b.facts.doing = &tablefacts.Doing{Source: "shop", Joining: true, Tables: []string{"orders", "customers"}}
	want := Doing{Doing: Joining, Of: "the orders", ID: "orders", MRN: "mrn://asset/table/postgresql/orders", With: "the customers", WithID: "customers", WithMRN: "mrn://asset/table/postgresql/customers"}
	assert.Equal(t, []Doing{want}, b.of(b.service(), admin, false).Now)
	assert.Equal(t, []Doing{want}, b.of(b.service(), reader, false).Now, "who may view the tables")
	assert.Equal(t, []Doing{{Doing: Counting, Of: "shop"}}, b.of(b.service("customers"), admin, false).Now, "a table that is hidden is not named")
	assert.Empty(t, b.of(b.service("customers"), reader, false).Now)
	assert.Empty(t, b.of(b.service(), visitor, false).Now)
	b.facts.doing = nil
	_, err = conn.Exec(t.Context(), `SELECT pg_advisory_unlock_all()`)
	require.NoError(t, err)

	lock(background.GenerateLockID("land-places"))
	assert.Equal(t, []Doing{{Doing: Placing}}, b.of(b.service(), admin, false).Now)
	b.exec(`DELETE FROM land_changed`)
	assert.Empty(t, b.of(b.service(), admin, false).Now, "looked, and there was nothing to place")
}

func TestManyWhoAskAreAnsweredFromOneCount(t *testing.T) {
	b := newBench(t)
	b.shop()
	b.facts.slow = 100 * time.Millisecond
	s := b.service()
	var all sync.WaitGroup
	for i := range 40 {
		viewer := auth.NewServiceAccountPrincipal(strconv.Itoa(i), "n", nil, []string{"assets:view"})
		all.Go(func() {
			got, err := s.Of(context.Background(), viewer, false)
			assert.NoError(t, err)
			assert.Equal(t, 4, got.Things)
		})
	}
	all.Wait()
	assert.Equal(t, int32(1), b.facts.asked.Load())
	hides := b.service("pay")
	b.of(hides, admin, false)
	b.of(hides, reader, false)
	assert.Equal(t, int32(3), b.facts.asked.Load(), "each their own where not everything is seen")
}

func TestAnErrorIsNotKept(t *testing.T) {
	var k kept
	_, err := k.get(t.Context(), "a", func(context.Context) (*Learned, error) { return nil, errors.New("down") })
	require.Error(t, err)
	got, err := k.get(t.Context(), "a", func(context.Context) (*Learned, error) { return &Learned{Things: 1}, nil })
	require.NoError(t, err)
	assert.Equal(t, 1, got.Things)
	for i := range 2 * maxKept {
		_, err := k.get(t.Context(), strconv.Itoa(i), func(context.Context) (*Learned, error) { return &Learned{}, nil })
		require.NoError(t, err)
	}
	assert.LessOrEqual(t, len(k.of), maxKept)
}

type wanted struct{ asked atomic.Int32 }

func (w *wanted) WouldHelp(context.Context) (*suggest.WouldHelp, error) {
	w.asked.Add(1)
	return &suggest.WouldHelp{ID: "x", PluginID: "googledrive", Name: "Google Drive", Things: 340, Hosts: []string{"docs.google.com"}, Readable: 212}, nil
}

func TestASourceThatWouldHelpIsToldOnlyToWhoMayConnectItAndSeesAll(t *testing.T) {
	b := newBench(t)
	b.shop()
	said := func(s *Service, viewer auth.Principal, person bool) string {
		out, err := json.Marshal(b.of(s, viewer, person))
		require.NoError(t, err)
		return string(out)
	}
	whole := auth.NewServiceAccountPrincipal("w", "w", nil, []string{"assets:view", "assets:manage", "ingestion:manage"})
	w := &wanted{}
	require.NotNil(t, b.of(b.service().WithWanted(w), whole, true).WouldHelp)
	require.Equal(t, int32(1), w.asked.Load())

	connects := auth.NewServiceAccountPrincipal("c", "c", nil, []string{"ingestion:manage"})
	for name, c := range map[string]struct {
		viewer auth.Principal
		person bool
		hidden []string
	}{
		"a model that asks for an administrator":     {viewer: whole},
		"an administrator some assets are closed to": {viewer: whole, person: true, hidden: []string{"pay"}},
		"who may change assets and not connect":      {viewer: admin, person: true},
		"who may only view":                          {viewer: reader, person: true},
		"who may connect and not view":               {viewer: connects, person: true},
		"a visitor":                                  {viewer: visitor, person: true},
	} {
		assert.Equal(t, said(b.service(c.hidden...), c.viewer, c.person), said(b.service(c.hidden...).WithWanted(w), c.viewer, c.person), name)
	}
	assert.Equal(t, int32(1), w.asked.Load(), "nor is it read for them")
}

package runs

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Written by a tester who did not write the change.

type lossEnv struct {
	*trial
	terms *glossary.PostgresRepository
}

func newLossEnv(t *testing.T) *lossEnv {
	t.Helper()
	pool, recorder := pgtest.TempDB(t), recorderStub{}
	assets := asset.NewService(asset.NewPostgresRepository(pool, recorder))
	edges := lineage.NewService(lineage.NewPostgresRepository(pool), assets)
	docs := assetdocs.NewService(assetdocs.NewPostgresRepository(pool))
	terms := glossary.NewPostgresRepository(pool, recorder)
	return &lossEnv{terms: terms, trial: &trial{assets: assets, docsTestEnv: &docsTestEnv{pool: pool, lineage: edges, docs: docs,
		service: NewService(NewPostgresRepository(pool), assets, edges, glossary.NewService(terms), docs, recorder)}}}
}

type lossRun struct {
	pipeline, source, owner string
	status                  plugin.RunStatus
	full                    bool
	config                  plugin.RawPluginConfig
	terms                   []GlossaryTermInput
	notRead                 []NotReadInput
}

func (e *lossEnv) go_(t *testing.T, o lossRun, s sent) *ProcessAssetsResponse {
	t.Helper()
	ctx := context.Background()
	if o.pipeline == "" {
		o.pipeline = "lab"
	}
	if o.source == "" {
		o.source = "proxmox"
	}
	if o.owner == "" {
		o.owner = "schedule:1"
	}
	if o.owner == "none" {
		o.owner = ""
	}
	if o.status == "" {
		o.status = plugin.StatusCompleted
	}
	if o.config == nil {
		o.config = plugin.RawPluginConfig{}
	}
	run, err := e.service.StartRunAs(ctx, o.pipeline, o.source, "tester", o.owner, o.config)
	require.NoError(t, err)
	process := ctx
	if o.full {
		process = ReadInFull(ctx)
	}
	r, err := e.service.ProcessEntities(process, run.RunID, s.assets, s.edges, s.docs, nil, o.terms, o.pipeline, o.source, o.notRead...)
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(ctx, run.RunID, o.status, &plugin.RunSummary{Warnings: r.Warnings}, ""))
	return r
}

func (e *lossEnv) here(t *testing.T, names ...string) []string {
	t.Helper()
	var out []string
	for _, n := range names {
		if e.has(t, at(n)) {
			out = append(out, n)
		}
	}
	return out
}

func (e *lossEnv) remove(t *testing.T, n string) {
	t.Helper()
	a, err := e.assets.GetByMRN(context.Background(), at(n))
	require.NoError(t, err)
	require.NoError(t, e.assets.Delete(context.Background(), a.ID))
}

func (e *lossEnv) termLive(t *testing.T, name string) bool {
	t.Helper()
	_, err := e.terms.GetByName(context.Background(), name)
	return err == nil
}

// shopFull is one database with a schema and two tables and a second database with one table.
func shopFull() sent {
	return things([]string{"db/shop", "schema/s", "table/a", "table/b", "db/crm", "table/c"},
		[2]string{"db/shop", "schema/s"}, [2]string{"schema/s", "table/a"}, [2]string{"schema/s", "table/b"}, [2]string{"db/crm", "table/c"})
}

func shopLost() sent {
	return things([]string{"db/shop", "db/crm", "table/c"}, [2]string{"db/crm", "table/c"})
}

func TestLoss_ARunThatFindsNothingKeepsThePipelinesTerms(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{terms: terms("Revenue", "Churn")}, sent{})
	require.True(t, e.termLive(t, "Revenue"))
	r := e.go_(t, lossRun{}, sent{})
	assert.True(t, e.termLive(t, "Revenue"), "a glossary pipeline that found nothing at all lost its terms")
	assert.NotEmpty(t, r.Warnings)
}

func TestLoss_ARunThatFindsNothingKeepsLinksAndDocumentsOnOthersAssets(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{pipeline: "other"}, things([]string{"table/a", "table/b"}))
	e.go_(t, lossRun{}, sent{
		edges: []LineageInput{edge("DEPENDS_ON", at("table/a"), at("table/b"))},
		docs:  []DocumentationInput{{AssetMRN: at("table/a"), Type: "readme", Content: "# A"}},
	})
	require.True(t, e.edgeExists(t, at("table/a"), at("table/b")))
	require.Len(t, e.stored(t, at("table/a")), 1)
	r := e.go_(t, lossRun{}, sent{})
	assert.True(t, e.edgeExists(t, at("table/a"), at("table/b")), "lost the link")
	assert.Len(t, e.stored(t, at("table/a")), 1, "lost the document")
	assert.NotEmpty(t, r.Warnings)
}

// The same, for a pipeline that also has an asset of its own, which is kept.
func TestLoss_ARunThatFindsNothingKeepsLinksBetweenOthersAssetsBesidesItsOwn(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{pipeline: "other"}, things([]string{"table/a", "table/b"}))
	s := things([]string{"job/j"})
	s.edges = []LineageInput{edge("DEPENDS_ON", at("table/a"), at("table/b")), edge("DEPENDS_ON", at("table/a"), at("job/j"))}
	s.docs = []DocumentationInput{{AssetMRN: at("table/a"), Type: "readme", Content: "# A"}, {AssetMRN: at("job/j"), Type: "readme", Content: "# J"}}
	e.go_(t, lossRun{terms: terms("Revenue")}, s)
	e.go_(t, lossRun{}, sent{})
	assert.True(t, e.has(t, at("job/j")))
	assert.True(t, e.edgeExists(t, at("table/a"), at("job/j")))
	assert.Len(t, e.stored(t, at("job/j")), 1)
	assert.True(t, e.termLive(t, "Revenue"))
	assert.True(t, e.edgeExists(t, at("table/a"), at("table/b")), "lost the link between two assets of another pipeline")
	assert.Len(t, e.stored(t, at("table/a")), 1, "lost the document on an asset of another pipeline")
}

func TestLoss_IDsWordsLinksDocumentsAndTermsAcrossManyLostRuns(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	ctx := context.Background()
	full := shopFull()
	full.edges = append(full.edges, edge("FOREIGN_KEY", at("table/a"), at("table/c")))
	full.docs = []DocumentationInput{{AssetMRN: at("table/a"), Type: "readme", Content: "# A"}, {AssetMRN: at("db/shop"), Type: "readme", Content: "# Shop"}}
	for i := range full.assets {
		full.assets[i].Terms = []string{"Revenue"}
	}
	e.go_(t, lossRun{terms: terms("Revenue")}, full)
	before, err := e.assets.GetByMRN(ctx, at("table/a"))
	require.NoError(t, err)
	_, err = e.assets.Update(ctx, before.ID, asset.UpdateInput{UserDescription: ptr("Ask Ana")})
	require.NoError(t, err)
	for i := range 12 {
		s := shopLost()
		if i%3 == 2 {
			s = sent{}
		}
		e.go_(t, lossRun{}, s)
		if i%4 == 1 {
			e.go_(t, lossRun{status: plugin.StatusFailed}, sent{})
			e.go_(t, lossRun{status: plugin.StatusCancelled}, shopLost())
		}
	}
	after, err := e.assets.GetByMRN(ctx, at("table/a"))
	require.NoError(t, err)
	assert.Equal(t, before.ID, after.ID)
	assert.Equal(t, "Ask Ana", *after.UserDescription)
	assert.Len(t, e.stored(t, at("table/a")), 1)
	assert.True(t, e.termLive(t, "Revenue"))
	for _, l := range [][2]string{{"db/shop", "schema/s"}, {"schema/s", "table/a"}, {"table/a", "table/c"}} {
		assert.True(t, e.edgeExists(t, at(l[0]), at(l[1])), "%v", l)
	}
	r := e.go_(t, lossRun{terms: terms("Revenue")}, full)
	assert.Empty(t, r.Warnings)
	assert.Zero(t, r.LineageDeleted+r.DocumentationDeleted)
	assert.Len(t, e.stored(t, at("db/shop")), 1)
}

func TestLoss_ACommunityPluginsFailedUpdateLosesNothing(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, approvals{"alice/foo": allCapabilities})
	ctx := context.Background()
	pool := f.svc.(*service).repo.(*PostgresRepository).db
	s := batch{assets: []CreateAssetInput{lab("db", "shop"), lab("table", "a")}, edges: []LineageInput{edge("CONTAINS", at("db/shop"), at("table/a"))}}
	_, _, err := f.run(t, "p", "alice/foo", s)
	require.NoError(t, err)
	a, err := f.assets.GetByMRN(ctx, at("table/a"))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `CREATE TRIGGER refuse BEFORE INSERT OR UPDATE ON asset_contributions FOR EACH ROW WHEN (NEW.asset_id = '`+a.ID+`') EXECUTE FUNCTION refuse()`)
	require.NoError(t, err)
	s.assets[1].Metadata = map[string]any{"rows": 2}
	r, _, err := f.run(t, "p", "alice/foo", s)
	require.NoError(t, err)
	assert.Equal(t, StatusFailed, statusesOf(r)[at("table/a")])
	assert.Empty(t, r.StaleEntitiesRemoved, "the source still has it")
	found, err := f.assets.GetByMRNs(ctx, []string{at("table/a")})
	require.NoError(t, err)
	assert.NotNil(t, found[at("table/a")])
}

// The schema is another pipeline's asset; this pipeline only links through it.
func TestLoss_NestedThingsBelowAnAssetThePipelineOnlyLinksTo(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{pipeline: "other"}, things([]string{"schema/s"}))
	e.go_(t, lossRun{}, things([]string{"db/shop", "table/a", "db/crm"}, [2]string{"db/shop", "schema/s"}, [2]string{"schema/s", "table/a"}))
	r := e.go_(t, lossRun{}, things([]string{"db/shop", "db/crm"}))
	assert.True(t, e.has(t, at("table/a")), "it sat in shop, by way of the schema")
	assert.NotEmpty(t, r.Warnings)
}

// The filter starts to leave the schema out while the database can't be read.
func TestLoss_BelowAHolderTheFilterLeavesOut(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{}, shopFull())
	config := plugin.RawPluginConfig{"filter": map[string]any{"exclude": []string{"^s$"}}}
	for i := range 3 {
		e.go_(t, lossRun{config: config}, shopLost())
		assert.Equal(t, []string{"table/a", "table/b"}, e.here(t, "schema/s", "table/a", "table/b"), "run %d", i+1)
	}
}

// Everything the run sent was unusable, so it found nothing.
func TestLoss_ARunWhoseAssetsAreAllUnusable(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{}, shopFull())
	bad := lab("db", "shop")
	bad.Providers = nil
	e.go_(t, lossRun{}, sent{assets: []CreateAssetInput{bad}})
	assert.Len(t, e.here(t, "db/shop", "schema/s", "table/a", "table/b", "db/crm", "table/c"), 6)
}

// A run that has only something to add to another source's asset, which isn't there.
func TestLoss_ARunThatOnlySendsAttachOnlyAssets(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{}, shopFull())
	attach := lab("bucket", "x")
	attach.AttachOnly = true
	e.go_(t, lossRun{}, sent{assets: []CreateAssetInput{attach}})
	assert.Len(t, e.here(t, "db/shop", "schema/s", "table/a", "table/b", "db/crm", "table/c"), 6)
}

// firstOwned runs an earlier owner's full run, then the new owner's runs, and drops table/a for good at the end.
func TestLoss_TheFirstRunOfAnOwnerFindsADatabaseEmpty(t *testing.T) {
	t.Parallel()
	dropped := things([]string{"db/shop", "schema/s", "table/b", "db/crm", "table/c"},
		[2]string{"db/shop", "schema/s"}, [2]string{"schema/s", "table/b"}, [2]string{"db/crm", "table/c"})
	for name, owners := range map[string][2]string{"ownerless": {"none", "schedule:1"}, "zone": {"user:1", "user:1/work"}} {
		for _, first := range []string{"good", "empty", "nothing"} {
			t.Run(name+"/"+first, func(t *testing.T) {
				e := newLossEnv(t)
				z := func(s sent) sent {
					if name == "zone" {
						return zoned(s, "work")
					}
					return s
				}
				m := func(n string) string {
					if name == "zone" {
						return inZone(at(n), "work")
					}
					return at(n)
				}
				e.go_(t, lossRun{owner: owners[0]}, shopFull())
				old, err := e.assets.GetByMRN(context.Background(), at("table/a"))
				require.NoError(t, err)
				o := lossRun{owner: owners[1]}
				switch first {
				case "good":
					e.go_(t, o, z(shopFull()))
				case "empty":
					r := e.go_(t, o, z(shopLost()))
					t.Logf("first run's warnings: %q", r.Warnings)
					r = e.go_(t, o, z(shopLost()))
					t.Logf("second run's warnings: %q", r.Warnings)
				case "nothing":
					e.go_(t, o, sent{})
					e.go_(t, o, sent{})
				}
				require.True(t, e.has(t, at("table/a")), "kept")
				e.go_(t, o, z(shopFull()))
				now, err := e.assets.GetByMRN(context.Background(), m("table/a"))
				require.NoError(t, err)
				assert.Equal(t, old.ID, now.ID, "same asset")
				r := e.go_(t, o, z(dropped))
				assert.False(t, e.has(t, m("table/a")), "gone from a source that was read, yet it stays")
				t.Logf("last warnings: %q", r.Warnings)
				e.go_(t, o, z(shopLost()))
				assert.True(t, e.has(t, m("table/b")))
			})
		}
	}
}

// A table moves out of a schema that stays unread into another, and is then really dropped from there. A move into a container of another type, such as from a schema to a database that has none, isn't told from being in both, so there it stays until the old one can be read.
func TestRubbish_WhatMovedOutOfAnUnreadHolderGoesWhenDropped(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	crm := func(tables ...string) sent {
		s := things([]string{"db/shop", "db/crm", "schema/s2", "table/c"}, [2]string{"db/crm", "schema/s2"}, [2]string{"schema/s2", "table/c"})
		for _, n := range tables {
			s.assets = append(s.assets, lab("table", strings.TrimPrefix(n, "table/")))
			s.edges = append(s.edges, edge("CONTAINS", at("schema/s2"), at(n)))
		}
		return s
	}
	e.go_(t, lossRun{}, shopFull())
	e.go_(t, lossRun{}, crm("table/a"))
	assert.False(t, e.edgeExists(t, at("schema/s"), at("table/a")), "it is in s2 now, not in both")
	e.go_(t, lossRun{}, crm())
	assert.False(t, e.has(t, at("table/a")), "s2 was read and no longer has it")
	assert.Equal(t, []string{"schema/s", "table/b"}, e.here(t, "schema/s", "table/b"))
}

func TestLoss_APersonsWordThatItIsGoneOutlivesAFailedRun(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{}, shopFull())
	e.go_(t, lossRun{}, shopLost())
	e.remove(t, "table/a")
	e.go_(t, lossRun{status: plugin.StatusFailed}, shopLost())
	e.go_(t, lossRun{}, shopLost())
	assert.Equal(t, []string{"schema/s", "table/b"}, e.here(t, "schema/s", "table/a", "table/b"))
}

func TestDeleted_AKeptTableDoesNotComeBack(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{}, shopFull())
	e.go_(t, lossRun{}, shopLost())
	e.remove(t, "table/a")
	for range 3 {
		e.go_(t, lossRun{}, shopLost())
		e.go_(t, lossRun{}, sent{})
		assert.Equal(t, []string{"schema/s", "table/b"}, e.here(t, "schema/s", "table/a", "table/b"))
	}
}

// The database is deleted while the source is fine, for another reason than that its tables are gone. The run after finds it unreadable.
func TestDeleted_AContainerDeletedThenReadWellThenLost(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{}, shopFull())
	e.remove(t, "db/shop")
	e.go_(t, lossRun{}, shopFull())
	e.go_(t, lossRun{}, shopLost())
	assert.Len(t, e.here(t, "schema/s", "table/a", "table/b"), 3)
}

func TestLoss_AMergedContainerStillKeepsWhatItHeld(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	ctx := context.Background()
	e.go_(t, lossRun{}, shopFull())
	e.go_(t, lossRun{pipeline: "import"}, things([]string{"db/shop-old"}))
	loser, err := e.assets.GetByMRN(ctx, at("db/shop"))
	require.NoError(t, err)
	winner, err := e.assets.GetByMRN(ctx, at("db/shop-old"))
	require.NoError(t, err)
	_, err = e.assets.Merge(ctx, loser.ID, winner.ID)
	require.NoError(t, err)
	for range 2 {
		e.go_(t, lossRun{}, shopLost())
		assert.Len(t, e.here(t, "schema/s", "table/a", "table/b"), 3)
	}
}

// An upgrade gives every asset a new MRN in the same run that can't read the database.
func TestLoss_AnUpgradeThatChangesMRNsWhileADatabaseIsUnread(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	ctx := context.Background()
	e.go_(t, lossRun{}, shopFull())
	old, err := e.assets.GetByMRN(ctx, at("table/a"))
	require.NoError(t, err)
	renamed := func(s sent) sent {
		out := sent{}
		next := func(m string) string { return strings.Replace(m, "/proxmox/", "/proxmox/v2.", 1) }
		for _, a := range s.assets {
			m := next(*a.MRN)
			a.PreviousMRNs = []string{*a.MRN}
			a.MRN = &m
			out.assets = append(out.assets, a)
		}
		for _, l := range s.edges {
			out.edges = append(out.edges, edge(l.Type, next(l.Source), next(l.Target)))
		}
		return out
	}
	for range 3 {
		r := e.go_(t, lossRun{}, renamed(shopLost()))
		assert.Len(t, r.Warnings, 1)
	}
	e.go_(t, lossRun{}, renamed(shopFull()))
	now, err := e.assets.GetByMRN(ctx, at("table/v2.a"))
	require.NoError(t, err)
	assert.Equal(t, old.ID, now.ID)
	var n int
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT count(*) FROM assets`).Scan(&n))
	assert.Equal(t, 6, n)
}

func TestLoss_AnUnreadPartAndAnEmptiedContainerInOneRun(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{}, shopFull())
	for range 3 {
		r := e.go_(t, lossRun{notRead: []NotReadInput{{Under: at("db/crm"), Reason: "crm timed out."}}}, things([]string{"db/shop", "db/crm"}))
		assert.Len(t, e.here(t, "schema/s", "table/a", "table/b", "table/c"), 4)
		assert.Len(t, r.Warnings, 2, "%q", r.Warnings)
	}
	r := e.go_(t, lossRun{}, shopFull())
	assert.Empty(t, r.Warnings)
}

func TestLoss_CyclesAndSharedChildren(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	full := things([]string{"db/x", "db/y", "group/g", "group/h", "table/t", "db/z"},
		[2]string{"db/x", "group/g"}, [2]string{"group/g", "group/h"}, [2]string{"group/h", "group/g"}, [2]string{"db/x", "db/x"},
		[2]string{"group/h", "table/t"}, [2]string{"db/y", "table/t"})
	e.go_(t, lossRun{}, full)
	for range 3 {
		e.go_(t, lossRun{}, things([]string{"db/x", "db/y", "db/z"}))
		assert.Len(t, e.here(t, "group/g", "group/h", "table/t"), 3)
	}
	// Deleting the cycle's holder says nothing of the cycle, nor of the shared table.
	e.remove(t, "db/x")
	e.go_(t, lossRun{}, things([]string{"db/x", "db/y", "db/z"}))
	assert.Len(t, e.here(t, "group/g", "group/h", "table/t"), 3)
}

// By design: only containers found empty are covered. This records what still goes.
func TestByDesign_WhatTheRuleDoesNotCover(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		sends sent
		gone  []string
	}{
		"one table of two left":        {things([]string{"db/shop", "schema/s", "table/a", "db/crm", "table/c"}, [2]string{"db/shop", "schema/s"}, [2]string{"schema/s", "table/a"}, [2]string{"db/crm", "table/c"}), []string{"table/b"}},
		"the database left out":        {things([]string{"db/crm", "table/c"}, [2]string{"db/crm", "table/c"}), []string{"db/shop", "schema/s", "table/a", "table/b"}},
		"renamed and unread":           {things([]string{"db/shop2", "db/crm", "table/c"}, [2]string{"db/crm", "table/c"}), []string{"db/shop", "schema/s", "table/a", "table/b"}},
		"another thing in it was read": {things([]string{"db/shop", "view/v", "db/crm", "table/c"}, [2]string{"db/shop", "view/v"}, [2]string{"db/crm", "table/c"}), []string{"schema/s", "table/a", "table/b"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLossEnv(t)
			e.go_(t, lossRun{}, shopFull())
			r := e.go_(t, lossRun{}, tc.sends)
			assert.ElementsMatch(t, tc.gone, func() (out []string) {
				for _, n := range tc.gone {
					if !e.has(t, at(n)) {
						out = append(out, n)
					}
				}
				return
			}())
			t.Logf("warnings: %q", r.Warnings)
		})
	}
}

// Not new: it is the same with everything read in full.
func TestRubbish_WhatOnlyAFailedRunWrote(t *testing.T) {
	t.Parallel()
	for _, full := range []bool{false, true} {
		e := newLossEnv(t)
		e.go_(t, lossRun{full: full}, shopFull())
		more := shopFull()
		more.assets = append(more.assets, lab("table", "new"))
		more.edges = append(more.edges, edge("CONTAINS", at("schema/s"), at("table/new")))
		e.go_(t, lossRun{full: full, status: plugin.StatusFailed}, more)
		e.go_(t, lossRun{full: full}, shopFull())
		t.Logf("full=%v: written by a failed run only, still there: %v", full, e.has(t, at("table/new")))
	}
}

// An ordinary day: the last table of a schema is dropped, or a setting that leaves tables out is turned on.
func TestNag_TheLastTableDroppedWarnsOnEveryRun(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	ctx := context.Background()
	e.go_(t, lossRun{}, shopFull())
	db, err := e.assets.GetByMRN(ctx, at("db/crm"))
	require.NoError(t, err)
	_, err = e.assets.Update(ctx, db.ID, asset.UpdateInput{UserDescription: ptr("Owned by sales")})
	require.NoError(t, err)
	s := things([]string{"db/shop", "schema/s", "table/a", "table/b", "db/crm"}, [2]string{"db/shop", "schema/s"}, [2]string{"schema/s", "table/a"}, [2]string{"schema/s", "table/b"})
	warned := 0
	for range 10 {
		warned += len(e.go_(t, lossRun{}, s).Warnings)
	}
	t.Logf("%d warnings in 10 runs, table/c still there: %v", warned, e.has(t, at("table/c")))
	// Deleting the table itself is enough too, and keeps the database's words.
	e.remove(t, "table/c")
	assert.Empty(t, e.go_(t, lossRun{}, s).Warnings)
	now, err := e.assets.GetByMRN(ctx, at("db/crm"))
	require.NoError(t, err)
	assert.Equal(t, "Owned by sales", *now.UserDescription)
}

// ---- a random model ----

// world is a source of three levels: databases in the source itself, groups in databases and tables in either. A thing may sit in two holders.
type world struct{ in map[string]map[string]bool }

func (w *world) holds(h string) []string {
	var out []string
	for c, hs := range w.in {
		if hs[h] {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

func (w *world) drop(x string) {
	for _, c := range w.holds(x) {
		delete(w.in[c], x)
		if len(w.in[c]) == 0 {
			w.drop(c)
		}
	}
	delete(w.in, x)
}

func (w *world) names(kinds ...string) []string {
	var out []string
	for n := range w.in {
		if len(kinds) == 0 || slices.Contains(kinds, n[:indexSlash(n)]) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// read is what a plugin finds when listing the given holders fails and it says nothing about it.
func (w *world) read(fails map[string]bool) (sent, map[string]map[string]bool) {
	found := map[string]map[string]bool{}
	var edges [][2]string
	queue := w.holds("")
	for _, d := range queue {
		found[d] = map[string]bool{}
	}
	done := map[string]bool{}
	for ; len(queue) > 0; queue = queue[1:] {
		h := queue[0]
		if done[h] {
			continue
		}
		done[h] = true
		if fails[h] {
			continue
		}
		for _, c := range w.holds(h) {
			if found[c] == nil {
				found[c] = map[string]bool{}
			}
			found[c][h] = true
			edges = append(edges, [2]string{h, c})
			queue = append(queue, c)
		}
	}
	names := make([]string, 0, len(found))
	for n := range found {
		names = append(names, n)
	}
	sort.Strings(names)
	return things(names, edges...), found
}

type reader struct {
	pipeline string
	last     map[string]map[string]bool // where it last saw each thing it has not seen dropped
}

func TestModel_NothingTheSourceStillHasIsLost(t *testing.T) {
	t.Parallel()
	seeds, steps := 5, 40
	if n, err := strconv.Atoi(os.Getenv("EMPTY_SEEDS")); err == nil {
		seeds = n
	}
	first, _ := strconv.Atoi(os.Getenv("EMPTY_FIRST"))
	var runsDone, lostRuns, exempt, keptSeen atomic.Int64
	t.Cleanup(func() {
		t.Logf("%d runs, %d with something unread, %d with a warning; %d assets lost after they moved into a holder that was not read", runsDone.Load(), lostRuns.Load(), keptSeen.Load(), exempt.Load())
	})
	for seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewSource(int64(seed) + int64(first) + 1)) //nolint:gosec // G404: a history that can be told again
			e := newLossEnv(t)
			w := &world{in: map[string]map[string]bool{}}
			next := 0
			add := func(kind string, holders ...string) {
				next++
				n := fmt.Sprintf("%s/%d", kind, next)
				w.in[n] = map[string]bool{}
				for _, h := range holders {
					w.in[n][h] = true
				}
			}
			pick := func(from []string) string {
				if len(from) == 0 {
					return ""
				}
				return from[r.Intn(len(from))]
			}
			for range 3 {
				add("db", "")
			}
			for range 4 {
				add("group", pick(w.names("db")))
			}
			for range 8 {
				add("table", pick(w.names("db", "group")))
			}
			readers := []*reader{{pipeline: "one", last: map[string]map[string]bool{}}, {pipeline: "two", last: map[string]map[string]bool{}}}
			ids := map[string]string{}
			var history []string
			note := func(f string, a ...any) { history = append(history, fmt.Sprintf(f, a...)) }
			// orphans are written by a failed run and by no completed one since. Nothing withdraws those, which was so before this change; see TestRubbish_WhatOnlyAFailedRunWrote.
			orphans := map[string]bool{}
			said := map[string]bool{} // what a person said is gone, until it is read again
			for range steps {
				switch r.Intn(9) {
				case 0:
					if x := pick(w.names("group", "table")); x != "" {
						w.drop(x)
						note("drop %s", x)
					}
				case 1:
					add("table", pick(w.names("db", "group")))
				case 2:
					if x, h := pick(w.names("table")), pick(w.names("db", "group")); x != "" {
						w.in[x] = map[string]bool{h: true}
						note("move %s to %s", x, h)
					}
				case 3:
					if x, h := pick(w.names("table")), pick(w.names("db", "group")); x != "" {
						w.in[x][h] = true
						note("%s also in %s", x, h)
					}
				case 4:
					if x := pick(w.names("db", "group", "table")); x != "" && r.Intn(2) == 0 && e.has(t, at(x)) {
						e.remove(t, x)
						note("person deletes %s", x)
						queue := []string{x}
						for ; len(queue) > 0; queue = queue[1:] {
							if said[queue[0]] {
								continue
							}
							said[queue[0]] = true
							queue = append(queue, w.holds(queue[0])...)
							for _, rd := range readers {
								for c, hs := range rd.last {
									if hs[queue[0]] {
										queue = append(queue, c)
									}
								}
							}
						}
					}
				}
				rd := readers[r.Intn(2)]
				fails := map[string]bool{}
				if r.Intn(3) > 0 {
					for _, h := range w.names("db", "group") {
						fails[h] = r.Intn(4) == 0
					}
				}
				s, found := w.read(fails)
				if r.Intn(8) == 0 {
					s, found, fails[""] = sent{}, map[string]map[string]bool{}, true
				}
				status := plugin.StatusCompleted
				failed := r.Intn(10) == 0
				if failed {
					status = plugin.StatusFailed
				}
				before := e.here(t, w.names()...)
				resp := e.go_(t, lossRun{pipeline: rd.pipeline, status: status}, s)
				runsDone.Add(1)
				var failing []string
				for h, f := range fails {
					if f {
						failing = append(failing, h)
					}
				}
				sort.Strings(failing)
				note("%s reads, failing %q, status %s -> removed %d warnings %q", rd.pipeline, failing, status, len(resp.StaleEntitiesRemoved), resp.Warnings)
				if len(failing) > 0 {
					lostRuns.Add(1)
				}
				if len(resp.Warnings) > 0 {
					keptSeen.Add(1)
				}
				for n := range found {
					delete(said, n)
				}
				// Safety: what the source has and the catalog had is still there, unless it moved since into a holder that was not read, or a person said it is gone.
				movedInto := func(n string) bool {
					for x := range w.in[n] {
						if x != "" && !rd.last[n][x] {
							return true
						}
					}
					return len(rd.last[n]) != len(w.in[n])
				}
				var gapped func(n string) bool
				gapped = func(n string) bool {
					if movedInto(n) {
						return true
					}
					for h := range w.in[n] {
						if h != "" && found[h] == nil && gapped(h) {
							return true
						}
					}
					return false
				}
				for _, n := range before {
					if e.has(t, at(n)) {
						id := mustID(t, e.assets, at(n))
						if old := ids[n]; old != "" && !said[n] {
							require.Equal(t, old, id, "%s is another asset\n%s", n, strings.Join(history, "\n"))
						}
						ids[n] = id
						continue
					}
					delete(ids, n)
					if said[n] {
						continue
					}
					if gapped(n) {
						exempt.Add(1)
						continue
					}
					t.Fatalf("%s is lost\n%s", n, strings.Join(history, "\n"))
				}
				for n, hs := range found {
					if failed {
						orphans[rd.pipeline+n] = true
					} else {
						delete(orphans, rd.pipeline+n)
					}
					// Only a completed run tells the next one where a thing was.
					if !failed {
						rd.last[n] = hs
					}
					ids[n] = mustID(t, e.assets, at(n))
				}
				for n := range rd.last {
					if w.in[n] == nil && len(failing) == 0 {
						delete(rd.last, n)
					}
				}
			}
			// Liveness: every holder gets something, both pipelines read everything, and only what is there stays.
			for _, h := range w.names("db", "group") {
				if len(w.holds(h)) == 0 {
					add("table", h)
				}
			}
			for _, rd := range readers {
				s, _ := w.read(nil)
				resp := e.go_(t, lossRun{pipeline: rd.pipeline}, s)
				require.Empty(t, resp.Warnings, "a good run says nothing\n%s", strings.Join(history, "\n"))
			}
			rows, err := e.pool.Query(context.Background(), `SELECT mrn FROM assets`)
			require.NoError(t, err)
			defer rows.Close()
			var left []string
			for rows.Next() {
				var m string
				require.NoError(t, rows.Scan(&m))
				left = append(left, m)
			}
			var want []string
			for _, n := range w.names() {
				want = append(want, at(n))
			}
			left = slices.DeleteFunc(left, func(m string) bool {
				n := strings.Replace(strings.TrimPrefix(m, "mrn://asset/"), "/proxmox/", "/", 1)
				orphan := w.in[n] == nil && (orphans["one"+n] || orphans["two"+n])
				if orphan {
					t.Logf("%s was written only by a failed run and stays", n)
				}
				return orphan
			})
			require.ElementsMatch(t, want, left, "rubbish or a loss\n%s", strings.Join(history, "\n"))
		})
	}
}

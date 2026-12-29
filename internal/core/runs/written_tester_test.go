package runs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Written by a tester who did not write the change. People write through the services the pages, the REST API and the MCP tools call.

const (
	anaID    = "00000000-0000-0000-0000-000000000001"
	orderID  = "00000000-0000-0000-0000-000000000002"
	financeT = "00000000-0000-0000-0000-000000000003"
)

type wordsEnv struct {
	t       *testing.T
	db      *pgxpool.Pool
	svc     Service
	assets  asset.Service
	teams   *team.Service
	pages   *docs.Service
	columns *assetdetail.Store
	notes   *notes.Service
	ana     auth.Principal
}

func newWordsEnv(t *testing.T) *wordsEnv {
	t.Helper()
	db := pgtest.TempDB(t)
	for _, q := range []string{
		`INSERT INTO users (id, username, name) VALUES ('` + anaID + `', 'ana', 'Ana')`,
		`INSERT INTO teams (id, name) VALUES ('` + financeT + `', 'finance')`,
		`INSERT INTO glossary_terms (id, name, definition) VALUES ('` + orderID + `', 'Order', 'An order')`,
	} {
		_, err := db.Exec(t.Context(), q)
		require.NoError(t, err)
	}
	assets := asset.NewService(asset.NewPostgresRepository(db, recorderStub{}))
	edges := lineage.NewService(lineage.NewPostgresRepository(db), assets)
	terms := glossary.NewService(glossary.NewPostgresRepository(db, recorderStub{}))
	svc := NewService(NewPostgresRepository(db), assets, edges, terms, nil, recorderStub{})
	e := &wordsEnv{t: t, db: db, svc: svc, assets: assets,
		teams: team.NewService(team.NewPostgresRepository(db)), pages: docs.NewService(docs.NewPostgresRepository(db)), columns: assetdetail.NewStore(db),
		ana: auth.NewUserPrincipal(&user.User{ID: anaID, Username: "ana", Name: "Ana"})}
	e.notes = notes.New(assets, knowledge.NewService(knowledge.NewPostgresRepository(db)), e.pages, e.teams)
	return e
}

type wordsRun struct {
	pipeline, source, owner string
	status                  plugin.RunStatus
	notRead                 []NotReadInput
}

func (e *wordsEnv) run(r wordsRun, assets ...CreateAssetInput) *ProcessAssetsResponse {
	e.t.Helper()
	if r.pipeline == "" {
		r.pipeline = "p"
	}
	if r.source == "" {
		r.source = "postgresql"
	}
	if r.status == "" {
		r.status = plugin.StatusCompleted
	}
	run, err := e.svc.StartRunAs(e.t.Context(), r.pipeline, r.source, "tester", r.owner, plugin.RawPluginConfig{})
	require.NoError(e.t, err)
	out, err := e.svc.ProcessEntities(sending(e.t.Context(), assets), run.RunID, assets, nil, nil, nil, nil, r.pipeline, r.source, r.notRead...)
	require.NoError(e.t, err)
	require.NoError(e.t, e.svc.CompleteRun(e.t.Context(), run.RunID, r.status, &plugin.RunSummary{Warnings: out.Warnings}, ""))
	return out
}

func (e *wordsEnv) find(m string) *asset.Asset {
	e.t.Helper()
	found, err := e.assets.GetByMRNs(e.t.Context(), []string{m})
	require.NoError(e.t, err)
	return found[m]
}

func (e *wordsEnv) exec(q string, args ...any) {
	e.t.Helper()
	_, err := e.db.Exec(e.t.Context(), q, args...)
	require.NoError(e.t, err)
}

func (e *wordsEnv) count(q string, args ...any) (n int) {
	e.t.Helper()
	require.NoError(e.t, e.db.QueryRow(e.t.Context(), q, args...).Scan(&n))
	return n
}

func whTable(name string) CreateAssetInput {
	return tableAt("mrn://asset/table/postgresql/wh.raw." + name)
}

func ptr[T any](v T) *T { return &v }

// humanWords is each way a person writes on an asset, and how many rows hold it afterwards.
var humanWords = []struct {
	name  string
	write func(e *wordsEnv, a *asset.Asset) error
	held  string
}{
	{"description", func(e *wordsEnv, a *asset.Asset) error {
		_, err := e.assets.Update(e.t.Context(), a.ID, asset.UpdateInput{UserDescription: ptr("Refunds are left out")})
		return err
	}, `SELECT count(*) FROM assets WHERE id = $1 AND user_description = 'Refunds are left out'`},
	{"person", func(e *wordsEnv, a *asset.Asset) error {
		return e.teams.AddAssetOwner(e.t.Context(), a.ID, "user", anaID)
	}, `SELECT count(*) FROM asset_owners WHERE asset_id = $1`},
	{"team", func(e *wordsEnv, a *asset.Asset) error {
		return e.teams.AddAssetOwner(e.t.Context(), a.ID, "team", financeT)
	}, `SELECT count(*) FROM asset_owners WHERE asset_id = $1`},
	{"term", func(e *wordsEnv, a *asset.Asset) error {
		return e.assets.AddTerms(e.t.Context(), a.ID, []string{orderID}, "user", anaID)
	}, `SELECT count(*) FROM asset_terms WHERE asset_id = $1`},
	{"columnnote", func(e *wordsEnv, a *asset.Asset) error {
		return e.columns.SetFieldAnnotation(e.t.Context(), a.ID, assetdetail.FieldAnnotationInput{Path: "total", Description: ptr("In pence")}, "ana")
	}, `SELECT count(*) FROM asset_field_annotations WHERE asset_id = $1`},
	{"columnpii", func(e *wordsEnv, a *asset.Asset) error {
		return e.columns.SetFieldAnnotation(e.t.Context(), a.ID, assetdetail.FieldAnnotationInput{Path: "email", PII: ptr(true)}, "ana")
	}, `SELECT count(*) FROM asset_field_annotations WHERE asset_id = $1`},
	{"columnterm", func(e *wordsEnv, a *asset.Asset) error {
		return e.columns.SetFieldAnnotation(e.t.Context(), a.ID, assetdetail.FieldAnnotationInput{Path: "total", TermIDs: &[]string{orderID}}, "ana")
	}, `SELECT count(*) FROM asset_field_terms WHERE asset_id = $1`},
	{"page", func(e *wordsEnv, a *asset.Asset) error {
		_, err := e.pages.CreatePage(e.t.Context(), docs.EntityTypeAsset, *a.MRN, docs.CreatePageInput{Title: "How it is made", Content: ptr("From the till")}, ptr(anaID))
		return err
	}, `SELECT count(*) FROM doc_pages p JOIN assets a ON a.mrn = p.entity_id WHERE a.id = $1`},
	{"note", func(e *wordsEnv, a *asset.Asset) error {
		_, err := e.notes.Create(e.t.Context(), e.ana, notes.CreateInput{Kind: "guide", Title: "About " + a.ID, Content: "Read this", Links: []knowledge.LinkInput{{TargetID: a.ID}}, Via: "mcp"})
		return err
	}, `SELECT count(*) FROM knowledge_links WHERE target_id = $1`},
	{"tag", func(e *wordsEnv, a *asset.Asset) error {
		_, err := e.assets.AddTag(e.t.Context(), a.ID, "month-end")
		return err
	}, `SELECT count(*) FROM assets WHERE id = $1 AND 'month-end' = ANY(tags)`},
}

func allTables(edit ...func(*CreateAssetInput)) []CreateAssetInput {
	out := []CreateAssetInput{whTable("plain")}
	for _, w := range humanWords {
		out = append(out, whTable(w.name))
	}
	for i := range out {
		for _, f := range edit {
			f(&out[i])
		}
	}
	return out
}

func TestTester_WordsOutliveEveryWayOfWithdrawing(t *testing.T) {
	t.Parallel()
	stays := whTable("stays")
	send := func(r wordsRun) func(*wordsEnv) { return func(e *wordsEnv) { e.run(r, allTables()...) } }
	for name, route := range map[string]struct {
		first, gone func(*wordsEnv)
		// again is the run that finds them again, by a source that had sent them.
		again wordsRun
	}{
		"a run that no longer finds them": {send(wordsRun{}), func(e *wordsEnv) { e.run(wordsRun{}, stays) }, wordsRun{}},
		"an empty run":                    {send(wordsRun{owner: "user:1/home"}), func(e *wordsEnv) { e.run(wordsRun{owner: "user:1/home"}) }, wordsRun{owner: "user:1/home"}},
		"a failed run, then a good one": {send(wordsRun{}), func(e *wordsEnv) {
			e.run(wordsRun{status: plugin.StatusFailed}, stays)
			e.run(wordsRun{}, stays)
		}, wordsRun{}},
		"a cancelled run, then a good one": {send(wordsRun{}), func(e *wordsEnv) {
			e.run(wordsRun{status: plugin.StatusCancelled}, stays)
			e.run(wordsRun{}, stays)
		}, wordsRun{}},
		"a part unread, then read": {send(wordsRun{}), func(e *wordsEnv) {
			e.run(wordsRun{notRead: []NotReadInput{{Type: "table", Reason: "No access."}}}, stays)
			e.run(wordsRun{}, stays)
		}, wordsRun{}},
		"a deleted pipeline": {send(wordsRun{}), func(e *wordsEnv) {
			_, err := e.svc.DestroyPipeline(e.t.Context(), "p")
			require.NoError(e.t, err)
		}, wordsRun{}},
		"a pipeline deleted with two owners and two sources": {func(e *wordsEnv) {
			e.run(wordsRun{owner: "user:1"}, allTables()...)
			e.run(wordsRun{owner: "user:2"}, allTables()...)
			e.run(wordsRun{source: "trino", owner: "user:2"}, allTables()...)
		}, func(e *wordsEnv) {
			_, err := e.svc.DestroyPipeline(e.t.Context(), "p")
			require.NoError(e.t, err)
		}, wordsRun{owner: "user:1"}},
		"two pipelines, one after the other": {func(e *wordsEnv) {
			e.run(wordsRun{}, allTables()...)
			e.run(wordsRun{pipeline: "q"}, allTables()...)
		}, func(e *wordsEnv) {
			e.run(wordsRun{}, stays)
			e.run(wordsRun{pipeline: "q"}, stays)
		}, wordsRun{}},
		"an owner that takes over ownerless runs": {send(wordsRun{}), func(e *wordsEnv) {
			e.run(wordsRun{owner: "schedule:1"}, allTables()...)
			e.run(wordsRun{owner: "schedule:1"}, stays)
		}, wordsRun{owner: "schedule:1"}},
		"an owner that gets a zone": {send(wordsRun{owner: "user:1"}), func(e *wordsEnv) {
			e.run(wordsRun{owner: "user:1/home"}, allTables()...)
			e.run(wordsRun{owner: "user:1/home"}, stays)
			e.run(wordsRun{owner: "user:1"}, stays)
		}, wordsRun{owner: "user:1/home"}},
		"an attach-only pipeline left alone": {func(e *wordsEnv) {
			e.run(wordsRun{}, allTables()...)
			e.run(wordsRun{pipeline: "contracts"}, allTables(func(a *CreateAssetInput) { a.AttachOnly = true })...)
		}, func(e *wordsEnv) {
			e.run(wordsRun{}, stays)
			e.run(wordsRun{pipeline: "contracts"}, allTables(func(a *CreateAssetInput) { a.AttachOnly = true })...)
		}, wordsRun{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newWordsEnv(t)
			route.first(e)
			ids := map[string]string{}
			for _, w := range humanWords {
				a := e.find(*whTable(w.name).MRN)
				require.NotNil(t, a, w.name)
				require.NoError(t, w.write(e, a), w.name)
				ids[w.name] = a.ID
			}
			route.gone(e)
			for _, w := range humanWords {
				assert.Nil(t, e.find(*whTable(w.name).MRN), w.name)
				assert.Zero(t, e.count(w.held, ids[w.name]), "what was written as a %s is still in sight", w.name)
			}
			assert.Nil(t, e.find(*whTable("plain").MRN), "nobody wrote on it")

			// The pipeline finds them again.
			e.run(route.again, allTables()...)
			for _, w := range humanWords {
				a := e.find(*whTable(w.name).MRN)
				require.NotNil(t, a)
				assert.Equal(t, ids[w.name], a.ID)
				assert.False(t, a.IsStub)
				assert.Equal(t, 1, e.count(w.held, a.ID), w.name)
			}
		})
	}
}

func TestTester_WordsOutliveACommunityPlugin(t *testing.T) {
	t.Parallel()
	const source = "acme/warehouse"
	e := newWordsEnv(t)
	e.svc.(*service).SetCommunityApprovals(approvals{source: pluginsdk.Permissions{}})
	acme := wordsRun{source: source, owner: "schedule:1"}
	e.run(acme, allTables()...)
	ids := map[string]string{}
	for _, w := range humanWords {
		a := e.find(*whTable(w.name).MRN)
		require.NotNil(t, a, w.name)
		require.NoError(t, w.write(e, a), w.name)
		ids[w.name] = a.ID
	}
	e.run(acme, whTable("stays"))
	for _, w := range humanWords {
		assert.Zero(t, e.count(w.held, ids[w.name]), w.name)
	}
	for _, r := range e.run(acme, append(allTables(), whTable("stays"))...).Assets {
		assert.Empty(t, r.Error, r.MRN)
	}
	for _, w := range humanWords {
		assert.Equal(t, 1, e.count(w.held, ids[w.name]), w.name)
	}
}

func TestTester_ACommunityPluginGetsATaggedAssetBack(t *testing.T) {
	t.Parallel()
	const source = "acme/warehouse"
	e := newWordsEnv(t)
	e.svc.(*service).SetCommunityApprovals(approvals{source: pluginsdk.Permissions{}})
	acme := wordsRun{source: source, owner: "schedule:1"}
	e.run(acme, whTable("a"), whTable("b"))
	_, err := e.assets.AddTag(t.Context(), e.find(*whTable("a").MRN).ID, "month-end")
	require.NoError(t, err)
	for _, r := range e.run(acme, whTable("a"), whTable("b")).Assets {
		assert.Empty(t, r.Error, "a person's tag shuts the plugin out of its own asset")
	}
}

// --- the warning ---

func keptWarnings(r *ProcessAssetsResponse) int {
	return len(slices.DeleteFunc(slices.Clone(r.Warnings), func(w string) bool { return !strings.Contains(w, "people had written on") }))
}

func (e *wordsEnv) describe(m string) string {
	e.t.Helper()
	a := e.find(m)
	require.NotNil(e.t, a)
	_, err := e.assets.Update(e.t.Context(), a.ID, asset.UpdateInput{UserDescription: ptr("Refunds are left out")})
	require.NoError(e.t, err)
	return a.ID
}

func TestTester_TheWarningComesOnceWhileRunsFail(t *testing.T) {
	t.Parallel()
	// One asset or link that fails marks the whole run of marmot ingest as failed, so this can go on for weeks.
	e := newWordsEnv(t)
	e.run(wordsRun{}, whTable("old"), whTable("new"))
	e.describe(*whTable("old").MRN)
	said := 0
	for range 4 {
		said += keptWarnings(e.run(wordsRun{status: plugin.StatusFailed}, whTable("new")))
	}
	said += keptWarnings(e.run(wordsRun{}, whTable("new")))
	assert.Equal(t, 1, said)
}

func TestTester_TheWarningComesOnceForAnAttachOnlyPipeline(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	contract := whTable("old")
	contract.AttachOnly = true
	contracts := wordsRun{pipeline: "contracts"}
	e.run(wordsRun{}, whTable("old"), whTable("new"))
	e.run(contracts, contract)
	e.describe(*whTable("old").MRN)
	e.run(wordsRun{}, whTable("new"))
	said := 0
	for range 6 {
		said += keptWarnings(e.run(contracts, contract))
	}
	assert.Equal(t, 1, said)
}

func TestTester_TheWarningComesWhenAPersonAlsoTagged(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, whTable("old"), whTable("new"))
	id := e.describe(*whTable("old").MRN)
	_, err := e.assets.AddTag(t.Context(), id, "month-end")
	require.NoError(t, err)
	assert.Equal(t, 1, keptWarnings(e.run(wordsRun{}, whTable("new"))), "no source describes it and people wrote on it, but nobody is told")
}

func TestTester_ARunListsAnAssetPeopleWroteOnAsDeleted(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, whTable("old"), whTable("new"))
	e.describe(*whTable("old").MRN)
	e.run(wordsRun{}, whTable("new"))
	assert.Equal(t, 1, e.count(`SELECT count(*) FROM run_entities WHERE entity_mrn = $1 AND status = 'deleted'`, *whTable("old").MRN), "it left like any other")
}

// --- entries nobody wrote on ---

func TestTester_WhatNobodyWroteOnGoes(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]func(e *wordsEnv, id string){
		"a tag put on and taken off": func(e *wordsEnv, id string) {
			_, err := e.assets.AddTag(e.t.Context(), id, "x")
			require.NoError(e.t, err)
			_, err = e.assets.RemoveTag(e.t.Context(), id, "x")
			require.NoError(e.t, err)
		},
		"a description cleared": func(e *wordsEnv, id string) {
			for _, d := range []string{"words", ""} {
				_, err := e.assets.Update(e.t.Context(), id, asset.UpdateInput{UserDescription: &d})
				require.NoError(e.t, err)
			}
		},
		"a description of line breaks": func(e *wordsEnv, id string) {
			_, err := e.assets.Update(e.t.Context(), id, asset.UpdateInput{UserDescription: ptr("\n\t\n")})
			require.NoError(e.t, err)
		},
		"a column marker cleared": func(e *wordsEnv, id string) {
			for _, on := range []bool{true, false} {
				require.NoError(e.t, e.columns.SetFieldAnnotation(e.t.Context(), id, assetdetail.FieldAnnotationInput{Path: "total", PII: &on}, "ana"))
			}
		},
		"an owner removed": func(e *wordsEnv, id string) {
			require.NoError(e.t, e.teams.AddAssetOwner(e.t.Context(), id, "user", anaID))
			require.NoError(e.t, e.teams.RemoveAssetOwner(e.t.Context(), id, "user", anaID))
		},
		"a term a service account linked": func(e *wordsEnv, id string) {
			require.NoError(e.t, e.assets.AddTerms(e.t.Context(), id, []string{orderID}, "service_account", ""))
		},
		"a rule's term": func(e *wordsEnv, id string) {
			require.NoError(e.t, e.assets.AddTerms(e.t.Context(), id, []string{orderID}, "rule:1", ""))
		},
		"a view": func(e *wordsEnv, id string) {
			e.exec(`INSERT INTO recent_views (user_id, kind, item_id) VALUES ($1, 'asset', $2)`, anaID, id)
		},
		"a column term whose term was removed": func(e *wordsEnv, id string) {
			require.NoError(e.t, e.columns.SetFieldAnnotation(e.t.Context(), id, assetdetail.FieldAnnotationInput{Path: "total", TermIDs: &[]string{orderID}}, "ana"))
			require.NoError(e.t, glossary.NewService(glossary.NewPostgresRepository(e.db, recorderStub{})).Delete(e.t.Context(), orderID))
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newWordsEnv(t)
			e.run(wordsRun{}, whTable("old"), whTable("new"))
			write(e, e.find(*whTable("old").MRN).ID)
			gone := e.run(wordsRun{}, whTable("new"))
			assert.Nil(t, e.find(*whTable("old").MRN))
			assert.Zero(t, keptWarnings(gone))
		})
	}
}

func TestTester_TwoPipelinesThatStopAtOnceLeaveNothing(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	const n = 200
	var all []CreateAssetInput
	for i := range n {
		all = append(all, whTable(fmt.Sprintf("t%d", i)))
	}
	e.run(wordsRun{}, all...)
	e.run(wordsRun{pipeline: "q"}, all...)
	var wg sync.WaitGroup
	for _, in := range all {
		id := e.find(*in.MRN).ID
		start := make(chan struct{})
		for _, p := range []string{"p", "q"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				// One of the two may find the asset gone already, which a run logs and tries again.
				_, _ = e.assets.Withdraw(context.Background(), id, WriterKey(p, "postgresql", ""))
			}()
		}
		close(start)
		wg.Wait()
	}
	assert.Zero(t, e.count(`SELECT count(*) FROM assets a WHERE NOT EXISTS (SELECT 1 FROM asset_contributions c WHERE c.asset_id = a.id)`), "of %d assets, these have no writer and no words, and no run will look at them again", n)
}

func TestTester_WordsSavedWhileTheRunDeletes(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, whTable("old"), whTable("new"))
	e.assets.SetNotificationObserver(savesMeanwhile{e})
	e.run(wordsRun{}, whTable("new"))
	assert.Nil(t, e.find(*whTable("old").MRN))
	e.assets.SetNotificationObserver(nil)
	e.run(wordsRun{}, whTable("old"), whTable("new"))
	assert.Equal(t, "Refunds are left out", *e.find(*whTable("old").MRN).UserDescription, "the person was told it was saved")
}

// --- merging ---

func TestTester_AMergeKeepsWhatBothSidesSay(t *testing.T) {
	t.Parallel()
	note := func(e *wordsEnv, m, about string, certified bool) string {
		id := e.find(m).ID
		in := assetdetail.FieldAnnotationInput{Path: "total", Description: &about}
		if certified {
			in.Certified = &certified
		}
		require.NoError(e.t, e.columns.SetFieldAnnotation(e.t.Context(), id, in, "ana"))
		return id
	}
	setup := func(t *testing.T) (*wordsEnv, string, string) {
		e := newWordsEnv(t)
		e.run(wordsRun{}, whTable("old"), whTable("new"))
		from, into := note(e, *whTable("old").MRN, "In pence", true), note(e, *whTable("new").MRN, "Never negative", false)
		_, err := e.assets.AddTag(t.Context(), from, "from-old")
		require.NoError(t, err)
		_, err = e.assets.AddTag(t.Context(), into, "from-new")
		require.NoError(t, err)
		_, err = e.assets.Merge(t.Context(), from, into)
		require.NoError(t, err)
		return e, from, into
	}
	t.Run("two notes on one column", func(t *testing.T) {
		e, _, into := setup(t)
		var got string
		require.NoError(t, e.db.QueryRow(t.Context(), `SELECT description FROM asset_field_annotations WHERE asset_id = $1`, into).Scan(&got))
		assert.Contains(t, got, "Never negative")
		assert.Contains(t, got, "In pence", "descriptions of assets are joined, but this note is gone without a word")
	})
	t.Run("a certified column", func(t *testing.T) {
		e, _, into := setup(t)
		assert.Equal(t, 1, e.count(`SELECT count(*) FROM asset_field_annotations WHERE asset_id = $1 AND certified`, into))
	})
	t.Run("tags people put on both", func(t *testing.T) {
		e, _, into := setup(t)
		assert.Equal(t, 1, e.count(`SELECT count(*) FROM assets WHERE id = $1 AND tags @> '{from-old,from-new}'`, into))
	})
}

func TestTester_AMergeEitherWayAndTheRunsAfterIt(t *testing.T) {
	t.Parallel()
	for _, way := range []string{"old into new", "new into old"} {
		t.Run(way, func(t *testing.T) {
			e := newWordsEnv(t)
			e.run(wordsRun{}, whTable("old"), whTable("new"))
			old := e.find(*whTable("old").MRN)
			for _, w := range humanWords {
				require.NoError(t, w.write(e, old), w.name)
			}
			keptByWordsAlone(t, e.db, e.assets, *whTable("old").MRN)
			from, into := old.ID, e.find(*whTable("new").MRN).ID
			if way == "new into old" {
				from, into = into, from
			}
			_, err := e.assets.Merge(t.Context(), from, into)
			require.NoError(t, err)
			for range 2 {
				r := e.run(wordsRun{}, whTable("new"))
				assert.Empty(t, r.Warnings)
				assert.Empty(t, r.StaleEntitiesRemoved)
				for _, w := range humanWords {
					want := 1
					if strings.Contains(w.held, "asset_owners") || strings.Contains(w.held, "asset_field_annotations") {
						want = 2
					}
					assert.Equal(t, want, e.count(w.held, into), w.name)
				}
			}
		})
	}
}

func TestTester_AMergeThatFailsChangesNothing(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, whTable("old"), whTable("new"))
	from := e.find(*whTable("old").MRN).ID
	for _, w := range humanWords {
		require.NoError(t, w.write(e, e.find(*whTable("old").MRN)), w.name)
	}
	_, err := e.assets.Merge(t.Context(), from, *whTable("new").MRN)
	require.ErrorIs(t, err, asset.ErrAssetNotFound)
	for _, w := range humanWords {
		want := 1
		if strings.Contains(w.held, "asset_owners") || strings.Contains(w.held, "asset_field_annotations") {
			want = 2
		}
		assert.Equal(t, want, e.count(w.held, from), w.name)
	}
}

// --- moves ---

func TestTester_WhatIsPutAwayWaitsWhenItsPluginRenamesTheAsset(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, whTable("old"), whTable("stays"))
	old := e.find(*whTable("old").MRN)
	for _, w := range humanWords {
		require.NoError(t, w.write(e, old), w.name)
	}
	e.run(wordsRun{}, whTable("stays"))
	renamed := whTable("new")
	renamed.PreviousMRNs = []string{*whTable("old").MRN}
	r := e.run(wordsRun{}, renamed, whTable("stays"))
	got := e.find(*whTable("new").MRN)
	require.NotNil(t, got)
	assert.NotEqual(t, old.ID, got.ID, "a plugin's word for what an asset was before gives it the marks alone")
	require.Len(t, r.Warnings, 1)
	assert.Contains(t, r.Warnings[0], "put away")
	assert.Empty(t, got.UserDescription)
	require.NoError(t, e.assets.GiveTo(t.Context(), old.ID, got.ID))
	for _, w := range humanWords {
		assert.NotZero(t, e.count(w.held, got.ID), w.name)
	}
}

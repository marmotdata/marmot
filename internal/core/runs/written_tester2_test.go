package runs

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/docs"
)

// The second round, by the same tester: the row lock, the second look, tags on assets no source describes and what the observers hear.

func TestTester2_AnAttachOnlyPipelineLeavesAKeptAssetAlone(t *testing.T) {
	t.Parallel()
	for _, w := range humanWords {
		t.Run(w.name, func(t *testing.T) {
			e := newWordsEnv(t)
			e.run(wordsRun{}, whTable("old"), whTable("new"))
			a := e.find(*whTable("old").MRN)
			require.NoError(t, w.write(e, a))
			keptByWordsAlone(t, e.db, e.assets, *whTable("old").MRN)
			contract := whTable("old")
			contract.AttachOnly = true
			e.run(wordsRun{pipeline: "contracts"}, contract)
			assert.Zero(t, e.count(`SELECT count(*) FROM asset_contributions WHERE asset_id = $1 AND writer LIKE 'run:contracts%'`, a.ID), "it attached to an asset only people's words keep")
		})
	}
}

func TestTester2_ASourcesTagsDoNotBecomeAPersons(t *testing.T) {
	t.Parallel()
	tagged := whTable("old")
	tagged.Tags = []string{"raw"}
	e := newWordsEnv(t)
	e.run(wordsRun{}, tagged, whTable("new"))
	id := e.describe(*tagged.MRN)
	keptByWordsAlone(t, e.db, e.assets, *tagged.MRN)
	_, err := e.assets.AddTag(t.Context(), id, "x")
	require.NoError(t, err)
	_, err = e.assets.RemoveTag(t.Context(), id, "x")
	require.NoError(t, err)

	// The source has it back under another tag, the person clears what they wrote and the source stops again.
	tagged.Tags = []string{"staged"}
	e.run(wordsRun{}, tagged, whTable("new"))
	assert.Equal(t, []string{"staged"}, e.find(*tagged.MRN).Tags, "the source dropped raw and no person ever put it on")
	_, err = e.assets.Update(t.Context(), id, asset.UpdateInput{UserDescription: ptr("")})
	require.NoError(t, err)
	gone := e.run(wordsRun{}, whTable("new"))
	assert.Nil(t, e.find(*tagged.MRN), "nothing a person wrote is left on it")
	assert.Zero(t, keptWarnings(gone))
}

func TestTester2_AKeptAssetTakesAnyNewSource(t *testing.T) {
	t.Parallel()
	for name, send := range map[string]func(e *wordsEnv, id string){
		"another pipeline": func(e *wordsEnv, _ string) { e.run(wordsRun{pipeline: "q"}, whTable("old")) },
		"Terraform": func(e *wordsEnv, id string) {
			_, err := e.assets.Contribute(e.t.Context(), id, "api:service_account:9", asset.RoleManual, asset.ContributionFields{Name: ptr("old"), Type: "Table", Providers: []string{"PostgreSQL"}}, false)
			require.NoError(e.t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newWordsEnv(t)
			e.run(wordsRun{}, allTables()...)
			ids := map[string]string{}
			for _, w := range humanWords {
				a := e.find(*whTable(w.name).MRN)
				require.NoError(t, w.write(e, a))
				ids[w.name] = a.ID
			}
			for _, w := range humanWords {
				keptByWordsAlone(t, e.db, e.assets, *whTable(w.name).MRN)
			}
			e.exec(`UPDATE assets SET mrn = 'mrn://asset/table/postgresql/wh.raw.old' WHERE id = $1`, ids["description"])
			send(e, ids["description"])
			a := e.find(*whTable("old").MRN)
			require.NotNil(t, a)
			assert.Equal(t, ids["description"], a.ID)
			assert.False(t, a.IsStub)
			assert.Equal(t, 1, e.count(humanWords[0].held, a.ID))
			assert.Equal(t, 1, e.count(`SELECT count(*) FROM asset_contributions WHERE asset_id = $1`, a.ID))
		})
	}
}

// heard records which assets the search index and the memberships are told have gone.
type heard struct {
	e       *wordsEnv
	deleted []string
}

func (*heard) OnAssetCreated(context.Context, *asset.Asset) {}
func (h *heard) OnAssetDeleted(_ context.Context, id string) error {
	h.deleted = append(h.deleted, id)
	return nil
}

// savesMeanwhile is a person who saves a description between the first look and the second, while the observers run.
type savesMeanwhile struct{ e *wordsEnv }

func (savesMeanwhile) OnAssetUpdated(context.Context, *asset.Asset, string, []string) {}
func (s savesMeanwhile) OnAssetDeleted(ctx context.Context, a *asset.Asset) {
	_, _ = s.e.assets.Update(ctx, a.ID, asset.UpdateInput{UserDescription: ptr("Refunds are left out"), SkipNotification: true})
}

func TestTester2_WhatIsSavedWhileTheAssetGoesGoesWithIt(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, whTable("old"), whTable("gone"), whTable("new"))
	old := e.find(*whTable("old").MRN).ID
	h := &heard{e: e}
	e.assets.SetMembershipObserver(h)
	e.assets.SetNotificationObserver(savesMeanwhile{e})
	e.run(wordsRun{}, whTable("gone"), whTable("new"))
	require.Nil(t, e.find(*whTable("old").MRN))
	assert.Equal(t, []string{old}, h.deleted, "it leaves the search index, its rules' terms and its data products")
	assert.Equal(t, 1, e.count(`SELECT count(*) FROM removed_rows WHERE asset_id = $1 AND kept->>'user_description' = 'Refunds are left out'`, old), "what is seen on the second look is put away")
}

func TestTester2_EveryDeletionIsHeardOnce(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, whTable("old"), whTable("new"))
	e.run(wordsRun{pipeline: "q"}, whTable("old"), whTable("new"))
	old := e.find(*whTable("old").MRN).ID
	h := &heard{e: e}
	e.assets.SetMembershipObserver(h)
	e.run(wordsRun{}, whTable("new"))
	assert.Empty(t, h.deleted)
	e.run(wordsRun{pipeline: "q"}, whTable("new"))
	assert.Equal(t, []string{old}, h.deleted)
}

func deadlocked(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "40P01"
}

// Runs, contributions, people and merges meet on the same few assets, as when several pipelines finish at once.
func TestTester2_EverythingAtOnce(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	const rounds, each = 40, 8
	var mu sync.Mutex
	errs, locks := map[string]int{}, map[string]int{}
	lost := map[string]int{}
	for round := range rounds {
		var all []CreateAssetInput
		for i := range each {
			all = append(all, whTable(fmt.Sprintf("r%dt%d", round, i)))
		}
		e.run(wordsRun{pipeline: fmt.Sprintf("p%d", round)}, all...)
		e.run(wordsRun{pipeline: fmt.Sprintf("q%d", round)}, all...)
		start := make(chan struct{})
		var wg sync.WaitGroup
		saved := map[string][]string{}
		do := func(what, id string, f func(ctx context.Context) error) {
			wg.Go(func() {
				<-start
				err := f(context.Background())
				mu.Lock()
				defer mu.Unlock()
				switch {
				case deadlocked(err):
					locks[what]++
				case err != nil:
					errs[what+": "+strings.ReplaceAll(err.Error(), id, "ID")]++
				default:
					saved[id] = append(saved[id], what)
				}
			})
		}
		var ids []string
		for i, in := range all {
			a := e.find(*in.MRN)
			ids = append(ids, a.ID)
			for _, p := range []string{"p", "q"} {
				do("withdraw", a.ID, func(ctx context.Context) error {
					_, err := e.assets.Withdraw(ctx, a.ID, WriterKey(fmt.Sprintf("%s%d", p, round), "postgresql", ""))
					return err
				})
			}
			switch i % 4 {
			case 0:
				do("description", a.ID, func(ctx context.Context) error {
					_, err := e.assets.Update(ctx, a.ID, asset.UpdateInput{UserDescription: ptr("mine")})
					return err
				})
			case 1:
				do("owner", a.ID, func(ctx context.Context) error { return e.teams.AddAssetOwner(ctx, a.ID, "user", anaID) })
			case 2:
				do("tag", a.ID, func(ctx context.Context) error {
					_, err := e.assets.AddTag(ctx, a.ID, "mine")
					return err
				})
			case 3:
				do("page", a.ID, func(ctx context.Context) error {
					_, err := e.pages.CreatePage(ctx, docs.EntityTypeAsset, *in.MRN, docs.CreatePageInput{Title: "Mine"}, ptr(anaID))
					return err
				})
			}
		}
		close(start)
		wg.Wait()
		for _, id := range ids {
			for _, w := range saved[id] {
				held := map[string]string{
					"description": `SELECT count(*) FROM assets WHERE id = $1 AND user_description = 'mine'`,
					"owner":       `SELECT count(*) FROM asset_owners WHERE asset_id = $1`,
					"tag":         `SELECT count(*) FROM assets WHERE id = $1 AND 'mine' = ANY(tags)`,
					"page":        `SELECT count(*) FROM assets WHERE id = $1`,
				}[w]
				if held != "" && e.count(held, id) == 0 {
					if e.count(`SELECT count(*) FROM assets WHERE id = $1`, id) == 0 {
						w += ", with its asset"
					}
					lost[w]++
				}
			}
		}
	}
	t.Logf("errors: %v", errs)
	assert.Empty(t, locks, "deadlocks")
	assert.Empty(t, lost, "of %d each, saved without an error and gone", rounds*each/4)
	assert.Zero(t, e.count(`SELECT count(*) FROM assets a WHERE a.user_description IS NULL
		AND NOT EXISTS (SELECT 1 FROM asset_contributions c WHERE c.asset_id = a.id)
		AND NOT EXISTS (SELECT 1 FROM asset_owners c WHERE c.asset_id = a.id)
		AND NOT EXISTS (SELECT 1 FROM doc_pages d WHERE d.entity_id = a.mrn)`), "entries nobody wrote on")
}

// The warning tells people to merge the old asset, which they may do while a run withdraws from it.
func TestTester2_AMergeWhileARunWithdraws(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	const n = 150
	failed := map[string]int{}
	for i := range n {
		old, into := whTable(fmt.Sprintf("old%d", i)), whTable(fmt.Sprintf("new%d", i))
		e.run(wordsRun{pipeline: "m"}, old, into)
		from, to := e.describe(*old.MRN), e.find(*into.MRN).ID
		require.NoError(t, e.teams.AddAssetOwner(t.Context(), from, "user", anaID))
		var wg sync.WaitGroup
		var mu sync.Mutex
		start := make(chan struct{})
		note := func(what string, err error) {
			if err != nil {
				mu.Lock()
				defer mu.Unlock()
				if deadlocked(err) {
					what += ": deadlock"
				} else {
					what += ": " + strings.NewReplacer(from, "OLD", to, "NEW").Replace(err.Error())
				}
				failed[what]++
			}
		}
		wg.Go(func() {
			<-start
			_, err := e.assets.Merge(context.Background(), from, to)
			note("merge", err)
		})
		wg.Go(func() {
			<-start
			for range rand.IntN(3) { //nolint:gosec // G404: jitter for a test
				_, _ = e.assets.Get(context.Background(), from)
			}
			_, err := e.assets.Withdraw(context.Background(), from, WriterKey("m", "postgresql", ""))
			note("withdraw", err)
		})
		close(start)
		wg.Wait()
	}
	assert.Empty(t, failed, "of %d", n)
}

// A deletion that fails half-way must be found again by whoever tries next.
func TestTester2_ADeletionThatFailsIsTriedAgain(t *testing.T) {
	t.Parallel()
	fault := func(e *wordsEnv, on bool) {
		if !on {
			e.exec(`DROP TRIGGER stuck ON assets`)
			return
		}
		e.exec(`CREATE FUNCTION stuck() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'disk full'; END $$`)
		e.exec(`CREATE TRIGGER stuck BEFORE DELETE ON assets FOR EACH ROW EXECUTE FUNCTION stuck()`)
	}
	t.Run("a run", func(t *testing.T) {
		e := newWordsEnv(t)
		e.run(wordsRun{}, whTable("old"), whTable("new"))
		fault(e, true)
		e.run(wordsRun{}, whTable("new"))
		fault(e, false)
		e.run(wordsRun{}, whTable("new"))
		assert.Nil(t, e.find(*whTable("old").MRN))
	})
	t.Run("a deleted pipeline", func(t *testing.T) {
		e := newWordsEnv(t)
		e.run(wordsRun{}, whTable("old"))
		fault(e, true)
		_, _ = e.svc.DestroyPipeline(t.Context(), "p")
		fault(e, false)
		_, _ = e.svc.DestroyPipeline(t.Context(), "p")
		assert.Nil(t, e.find(*whTable("old").MRN), "no writer, no words, and nothing looks at it again")
	})
}

func TestTester2_DeletingAPipelineAnswersWithTheWarning(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{owner: "user:1"}, whTable("old"), whTable("new"))
	e.run(wordsRun{owner: "user:2"}, whTable("old"), whTable("new"))
	id := e.describe(*whTable("old").MRN)
	out, err := e.svc.DestroyPipeline(t.Context(), "p")
	require.NoError(t, err)
	assert.Equal(t, 2, out.AssetsDeleted)
	require.Len(t, out.Warnings, 1)
	assert.Contains(t, out.Warnings[0], "People had written on 1 item of this pipeline")
	assert.True(t, slices.Contains(out.DeletedEntityMRNs, *whTable("old").MRN))
	assert.Equal(t, 1, e.count(`SELECT count(*) FROM removed_rows WHERE asset_id = $1 AND table_name = 'removed_assets'`, id))
}

// A run rewrites the whole row from what it read a moment before, so a description saved within about 2 ms of that goes without an error, and with it the reason to keep the asset. Both start at the same moment here, which is the worst case.
func TestTester2_ADescriptionSavedWhileARunWritesTheAsset(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]func(e *wordsEnv, id string) error{
		"one of two pipelines withdraws": func(e *wordsEnv, id string) error {
			_, err := e.assets.Withdraw(context.Background(), id, WriterKey("p", "postgresql", ""))
			return err
		},
		"a pipeline sends it changed": func(e *wordsEnv, id string) error {
			_, err := e.assets.Contribute(context.Background(), id, WriterKey("p", "postgresql", ""), asset.RoleNative, asset.ContributionFields{Name: ptr("new name"), Type: "Table"}, true)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newWordsEnv(t)
			const n = 200
			var all []CreateAssetInput
			for i := range n {
				all = append(all, whTable(fmt.Sprintf("t%d", i)))
			}
			e.run(wordsRun{}, all...)
			e.run(wordsRun{pipeline: "q"}, all...)
			for _, in := range all {
				id := e.find(*in.MRN).ID
				var wg sync.WaitGroup
				start := make(chan struct{})
				var wrote, saved error
				wg.Go(func() { <-start; wrote = write(e, id) })
				wg.Go(func() {
					<-start
					_, saved = e.assets.Update(context.Background(), id, asset.UpdateInput{UserDescription: ptr("mine")})
				})
				close(start)
				wg.Wait()
				require.NoError(t, wrote)
				require.NoError(t, saved)
			}
			assert.Equal(t, n, e.count(`SELECT count(*) FROM assets WHERE user_description = 'mine'`), "descriptions left of those saved without an error")
		})
	}
}

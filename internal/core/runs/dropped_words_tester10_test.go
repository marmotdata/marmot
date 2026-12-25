package runs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests are by someone who did not build the change. They ask whether a description can go that should stay.

const (
	comment = "Orders of the shop, without refunds"
	person  = "api:user:00000000-0000-0000-0000-0000000000cc"
)

// writesBetween is the real store with something happening right before an asset is written.
type writesBetween struct {
	asset.Repository
	before func(ctx context.Context, id string) error
}

func (b *writesBetween) Update(ctx context.Context, a *asset.Asset) error {
	if b.before != nil {
		if err := b.before(ctx, a.ID); err != nil {
			return err
		}
	}
	return b.Repository.Update(ctx, a)
}

func (b *writesBetween) UpdateKeepingWords(ctx context.Context, a *asset.Asset, sql bool) error {
	if b.before != nil {
		if err := b.before(ctx, a.ID); err != nil {
			return err
		}
	}
	return b.Repository.UpdateKeepingWords(ctx, a, sql)
}

// Hold hands on what happens before a write to the repository that writes while the asset is held.
func (b *writesBetween) Hold(ctx context.Context, id string, do func(asset.Repository) error) error {
	return b.Repository.Hold(ctx, id, func(held asset.Repository) error {
		return do(&writesBetween{Repository: held, before: func(ctx context.Context, id string) error {
			if b.before == nil {
				return nil
			}
			return b.before(ctx, id)
		}})
	})
}

func newBetweenEnv(t *testing.T) (*attachEnv, *pgxpool.Pool, *writesBetween) {
	t.Helper()
	db := pgtest.TempDB(t)
	repo := &writesBetween{Repository: asset.NewPostgresRepository(db, recorderStub{})}
	assets := asset.NewService(repo)
	edges := lineage.NewService(lineage.NewPostgresRepository(db), assets)
	return &attachEnv{service: NewService(NewPostgresRepository(db), assets, edges, nil, nil, recorderStub{}), assets: assets, lineage: edges}, db, repo
}

func (e *attachEnv) wrote(t *testing.T, id, writer string, words asset.ContributionFields) {
	t.Helper()
	_, err := e.assets.Contribute(t.Context(), id, writer, asset.RoleManual, words, true)
	require.NoError(t, err)
}

func ordersNow(comment string) CreateAssetInput { return shopTable("marts", "orders", comment, false) }

func TestADescriptionThatSomebodyStillGivesStays(t *testing.T) {
	said := comment
	for name, tc := range map[string]struct {
		more func(t *testing.T, e *attachEnv, db *pgxpool.Pool, id string)
		want string
	}{
		"another pipeline says the same": {func(t *testing.T, e *attachEnv, _ *pgxpool.Pool, _ string) {
			e.shop(t, "other", ordersNow(comment))
		}, comment},
		"another pipeline says something else": {func(t *testing.T, e *attachEnv, _ *pgxpool.Pool, _ string) {
			e.shop(t, "other", ordersNow("What the other says"))
		}, "What the other says"},
		"a person said the same through the API or Terraform": {func(t *testing.T, e *attachEnv, _ *pgxpool.Pool, id string) {
			e.wrote(t, id, person, asset.ContributionFields{Description: &said})
		}, comment},
		"it was there before writers were kept": {func(t *testing.T, _ *attachEnv, db *pgxpool.Pool, id string) {
			_, err := db.Exec(t.Context(), `INSERT INTO asset_contributions (asset_id, writer, role, fields) VALUES ($1, 'legacy', 'manual', jsonb_build_object('description', $2::text))`, id, comment)
			require.NoError(t, err)
		}, comment},
		"the page shows words no writer is on record for": {func(t *testing.T, _ *attachEnv, db *pgxpool.Pool, id string) {
			_, err := db.Exec(t.Context(), `UPDATE assets SET description = 'Nobody knows who' WHERE id = $1`, id)
			require.NoError(t, err)
		}, "Nobody knows who"},
		"an asset with its own description was merged in": {func(t *testing.T, e *attachEnv, _ *pgxpool.Pool, id string) {
			e.shop(t, "other", shopTable("marts", "refunds", "What the other says", false))
			_, err := e.assets.Merge(t.Context(), e.find(t, "mrn://asset/table/postgresql/shop.marts.refunds").ID, id)
			require.NoError(t, err)
		}, "What the other says"},
	} {
		t.Run(name, func(t *testing.T) {
			e, db := newWrittenEnv(t)
			e.shop(t, "wh", ordersNow(comment))
			tc.more(t, e, db, e.find(t, shopOrders).ID)
			for range 2 {
				e.shop(t, "wh", ordersNow(""))
				assert.Equal(t, tc.want, e.shows(t, shopOrders))
			}
		})
	}
}

func TestTheWordsOfADeletedPipelineStayWhenAnotherHasNone(t *testing.T) {
	e, db := newScheduledEnv(t)
	e.runOf(t, gonePipeline, "gone", ordersNow(comment))
	_, err := db.Exec(t.Context(), `DELETE FROM ingestion_schedules WHERE id = $1`, gonePipeline)
	require.NoError(t, err)
	for range 2 {
		e.runOf(t, keptPipeline, "kept", ordersNow(""))
		assert.Equal(t, comment, e.shows(t, shopOrders))
	}
}

// The run says that it could not read the schema the table is in.
func TestARunThatCouldNotReadATableTakesNoDescription(t *testing.T) {
	e, _ := newWrittenEnv(t)
	e.shop(t, "wh", ordersNow(comment))
	run, err := e.service.StartRun(t.Context(), "wh", "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = e.service.ProcessEntities(t.Context(), run.RunID, []CreateAssetInput{shopTable("web", "clicks", "", false)}, nil, nil, nil, nil, "wh", "postgresql", NotReadInput{Under: "mrn://asset/schema/postgresql/shop.marts", Reason: "The login may not read the schema marts."})
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, nil, ""))
	assert.Equal(t, comment, e.shows(t, shopOrders))
}

// The table is dropped, but someone wrote on its asset, so it stays as the source left it, also when they go on to edit it.
func TestAnAssetOnlyPeopleKeepKeepsItsDescription(t *testing.T) {
	e, db := newWrittenEnv(t)
	e.shop(t, "wh", ordersNow(comment))
	id := e.find(t, shopOrders).ID
	_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = 'Ask finance first' WHERE id = $1`, id)
	require.NoError(t, err)
	e.shop(t, "wh", shopTable("marts", "sales", "", false))
	assert.Equal(t, comment, e.shows(t, shopOrders))
	e.wrote(t, id, person, asset.ContributionFields{Tags: []string{"finance"}})
	e.wrote(t, id, person, asset.ContributionFields{Tags: []string{}})
	assert.Equal(t, comment, e.shows(t, shopOrders))
	assert.Equal(t, "Ask finance first", *e.find(t, shopOrders).UserDescription)
}

func TestAnEditOfAKnowledgeEntryKeepsItsText(t *testing.T) {
	e, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), writtenFixture)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `UPDATE assets SET description = $1, user_description = $1 WHERE id = 'note'`, comment)
	require.NoError(t, err)
	e.wrote(t, "note", person, asset.ContributionFields{Tags: []string{"finance"}})
	e.wrote(t, "note", person, asset.ContributionFields{Tags: []string{}})
	kept, err := e.assets.Get(t.Context(), "note")
	require.NoError(t, err)
	assert.Equal(t, comment, *kept.Description)
	assert.Equal(t, comment, *kept.UserDescription)
}

// Someone types into the page what the database says as well. Later the comment is taken out of the database, which says nothing of what the person wrote.
func TestWhatAPersonTypedStaysWhenTheSameCommentGoes(t *testing.T) {
	for name, typed := range map[string]string{"other words": "Ask finance first", "the very same words": comment} {
		t.Run(name, func(t *testing.T) {
			e, _ := newWrittenEnv(t)
			e.shop(t, "wh", ordersNow(comment))
			_, err := e.assets.Update(t.Context(), e.find(t, shopOrders).ID, asset.UpdateInput{UserDescription: &typed})
			require.NoError(t, err)
			e.shop(t, "wh", ordersNow(""))
			now := e.find(t, shopOrders)
			if assert.NotNil(t, now.UserDescription, "the person's words are gone") {
				assert.Equal(t, typed, *now.UserDescription)
			}
		})
	}
}

// A person saves their words between the moment a run reads the asset and the moment it writes it.
func TestWordsSavedWhileACommentGoesAreNotWrittenOver(t *testing.T) {
	e, db, repo := newBetweenEnv(t)
	e.shop(t, "wh", ordersNow(comment))
	_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = description`)
	require.NoError(t, err, "as migration 13 does")
	saved := false
	var person sync.WaitGroup
	repo.before = func(ctx context.Context, id string) error {
		if saved {
			return nil
		}
		saved = true
		// The run holds the asset, so the person's save waits for it.
		person.Go(func() {
			_, err := db.Exec(context.WithoutCancel(ctx), `UPDATE assets SET user_description = 'Ask finance first' WHERE id = $1`, id)
			assert.NoError(t, err)
		})
		time.Sleep(50 * time.Millisecond)
		return nil
	}
	e.shop(t, "wh", ordersNow(""))
	require.True(t, saved)
	person.Wait()
	if now := e.find(t, shopOrders).UserDescription; assert.NotNil(t, now, "what the person saved is gone") {
		assert.Equal(t, "Ask finance first", *now)
	}
}

// The server stops, or the database refuses, after a run said that the comment is gone and before the asset is written. The next run has to put it right.
func TestACommentGoesAtTheNextRunWhenTheFirstCouldNotWrite(t *testing.T) {
	e, _, repo := newBetweenEnv(t)
	e.shop(t, "wh", ordersNow(comment))
	repo.before = func(context.Context, string) error { return errors.New("connection lost") }
	r, _ := e.run(t, "wh", []CreateAssetInput{ordersNow("")}, nil)
	require.NotEmpty(t, r.Assets[0].Error)
	repo.before = nil
	for range 2 {
		e.shop(t, "wh", ordersNow(""))
	}
	assert.Empty(t, e.shows(t, shopOrders))
}

// dbt drops a model while the warehouse still has the table. What only dbt said of it goes with dbt.
func TestADescriptionGoesWithTheSourceThatGaveIt(t *testing.T) {
	e, _ := newWrittenEnv(t)
	e.shop(t, "dbt", ordersNow(comment))
	e.shop(t, "wh", ordersNow(""))
	require.Equal(t, comment, e.shows(t, shopOrders))
	e.shop(t, "dbt", shopTable("marts", "sales", "", false))
	e.shop(t, "wh", ordersNow(""))
	assert.Empty(t, e.shows(t, shopOrders))
}

func TestARemovedCommentIsToldOnce(t *testing.T) {
	for name, copied := range map[string]bool{"alone": false, "with the copy of migration 13": true} {
		t.Run(name, func(t *testing.T) {
			e, db := newWrittenEnv(t)
			e.shop(t, "wh", ordersNow(comment))
			if copied {
				_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = description`)
				require.NoError(t, err)
			}
			before := e.find(t, shopOrders)
			told := &toldOfAnything{}
			e.assets.AddChangeObserver(told)
			e.assets.SetNotificationObserver(told)
			e.assets.SetSearchObserver(told)
			for range 3 {
				e.shop(t, "wh", ordersNow(""))
			}
			after := e.find(t, shopOrders)
			assert.Nil(t, after.Description)
			assert.Equal(t, []string{asset.FieldDescription}, told.changed)
			assert.Equal(t, []string{after.ID}, told.searched)
			assert.Empty(t, told.notified, "a run notifies nobody itself, on the release before neither")
			assert.True(t, after.UpdatedAt.After(before.UpdatedAt))
		})
	}
}

func TestNobodyIsToldOfASentenceThatGoesWithItsCopy(t *testing.T) {
	e, db := newWrittenEnv(t)
	e.shop(t, "wh", shopTable("marts", "orders", "", true))
	_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = description`)
	require.NoError(t, err)
	before := e.find(t, shopOrders)
	told := &toldOfAnything{}
	e.assets.AddChangeObserver(told)
	e.assets.SetNotificationObserver(told)
	e.assets.SetSearchObserver(told)
	for range 3 {
		e.shop(t, "wh", ordersNow(""))
	}
	after := e.find(t, shopOrders)
	assert.Nil(t, after.Description)
	assert.Nil(t, after.UserDescription)
	assert.Empty(t, told.changed)
	assert.Empty(t, told.notified)
	assert.Equal(t, []string{after.ID}, told.searched)
	assert.Equal(t, before.UpdatedAt, after.UpdatedAt)
}

// Two pipelines of one database see at the same moment that a comment is gone, or that it is there.
func TestPipelinesAtOnceAgreeOnTheDescription(t *testing.T) {
	e, _ := newWrittenEnv(t)
	at := func(words string) {
		var wg sync.WaitGroup
		for _, name := range []string{"a", "b", "c"} {
			wg.Go(func() {
				run, err := e.service.StartRun(context.Background(), name, "postgresql", "tester", plugin.RawPluginConfig{})
				if !assert.NoError(t, err) {
					return
				}
				_, err = e.service.ProcessEntities(ReadInFull(context.Background()), run.RunID, []CreateAssetInput{ordersNow(words)}, nil, nil, nil, nil, name, "postgresql")
				assert.NoError(t, err)
				assert.NoError(t, e.service.CompleteRun(context.Background(), run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
			})
		}
		wg.Wait()
	}
	at(comment)
	for i := range 25 {
		at("")
		require.Empty(t, e.shows(t, shopOrders), "round %d", i)
		at(comment)
		require.Equal(t, comment, e.shows(t, shopOrders), "round %d", i)
	}
}

// Migration 13 copied the sentence of a table that got a comment later, so the comment is the description and the copy still stands where people's words do.
func TestACopyOfTheSentenceGoesFromATableWithACommentToo(t *testing.T) {
	e, db := newWrittenEnv(t)
	e.shop(t, "wh", shopTable("marts", "orders", "", true))
	_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = description`)
	require.NoError(t, err)
	for _, words := range []string{comment, comment, ""} {
		e.shop(t, "wh", ordersNow(words))
		if now := e.find(t, shopOrders).UserDescription; now != nil {
			t.Errorf("with the comment %q the page still shows %q as people's words", words, *now)
		}
	}
}

// Trino says nothing of the comments it could not read, so a table it sends without one keeps the one it had, while a source that always says something of a table took it back.
func TestOnlyASourceThatWouldSaySoTakesACommentBack(t *testing.T) {
	for source, want := range map[string]string{"trino": comment, "oracle": comment, "a-community-plugin": comment, "postgresql": "", "MySQL": ""} {
		t.Run(source, func(t *testing.T) {
			e, _ := newWrittenEnv(t)
			for _, words := range []string{comment, "", ""} {
				run, err := e.service.StartRun(t.Context(), "wh", source, "tester", plugin.RawPluginConfig{})
				require.NoError(t, err)
				_, err = e.service.ProcessEntities(t.Context(), run.RunID, []CreateAssetInput{ordersNow(words)}, nil, nil, nil, nil, "wh", source)
				require.NoError(t, err)
				require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, nil, ""))
			}
			assert.Equal(t, want, e.shows(t, shopOrders))
		})
	}
}

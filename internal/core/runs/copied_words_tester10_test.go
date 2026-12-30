package runs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests are by someone who did not build the change. They ask what becomes of the field for people's words.

const sentence = "PostgreSQL table marts.orders in database shop"

func (e *attachEnv) from(t *testing.T, pipeline, source string, in CreateAssetInput) *ProcessAssetsResponse {
	t.Helper()
	run, err := e.service.StartRun(t.Context(), pipeline, source, "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	r, err := e.service.ProcessEntities(ReadInFull(t.Context()), run.RunID, []CreateAssetInput{in}, nil, nil, nil, nil, pipeline, source)
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, nil, ""))
	return r
}

func (e *attachEnv) typed(t *testing.T, words string) {
	t.Helper()
	_, err := e.assets.Update(t.Context(), e.find(t, shopOrders).ID, asset.UpdateInput{UserDescription: &words})
	require.NoError(t, err)
}

func (e *attachEnv) keepsTyped(t *testing.T, words string) {
	t.Helper()
	if now := e.find(t, shopOrders).UserDescription; assert.NotNil(t, now, "%q is gone", words) {
		assert.Equal(t, words, *now)
	}
}

// A person describes a table of marketing data. No plugin ever wrote that on a table, though one wrote the like on channels.
func TestWhatAPersonTypedStaysThoughItReadsLikeASentenceOfAnotherPlugin(t *testing.T) {
	for _, words := range []string{"Channel: marketing", "Kafka topic for channel marketing orders", "Firestore database we moved from"} {
		t.Run(words+", and a run", func(t *testing.T) {
			e, _ := newWrittenEnv(t)
			e.shop(t, "wh", ordersNow(""))
			e.typed(t, words)
			e.shop(t, "wh", ordersNow(comment))
			e.keepsTyped(t, words)
		})
		t.Run(words+", and a tag", func(t *testing.T) {
			e, _ := newWrittenEnv(t)
			e.shop(t, "wh", ordersNow(""))
			e.typed(t, words)
			_, err := e.assets.AddTag(t.Context(), e.find(t, shopOrders).ID, "finance")
			require.NoError(t, err)
			e.keepsTyped(t, words)
		})
	}
}

// The table had its comment, and the copy of an older sentence, before Marmot was upgraded. Nothing changes in the database any more.
func TestACopyOfTheSentenceGoesFromATableThatDoesNotChange(t *testing.T) {
	for name, words := range map[string]string{"with a comment": comment, "without one": ""} {
		t.Run(name, func(t *testing.T) {
			e, db := newWrittenEnv(t)
			e.shop(t, "wh", ordersNow(words))
			_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = $1`, sentence)
			require.NoError(t, err)
			for range 2 {
				e.shop(t, "wh", ordersNow(words))
			}
			if now := e.find(t, shopOrders).UserDescription; now != nil {
				t.Errorf("the page still shows %q", *now)
			}
		})
	}
}

// An external search index holds people's words too, so it has to hear when a copy goes, also beside a comment that stays.
func TestTheSearchHearsOfACopyThatGoesBesideAComment(t *testing.T) {
	e, db := newWrittenEnv(t)
	e.shop(t, "wh", ordersNow(comment))
	_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = $1`, sentence)
	require.NoError(t, err)
	told := &toldOfAnything{}
	e.assets.SetSearchObserver(told)
	e.assets.AddChangeObserver(told)
	in := ordersNow(comment)
	in.Metadata["row_count"] = 7
	e.shop(t, "wh", in)
	require.Nil(t, e.find(t, shopOrders).UserDescription)
	assert.Equal(t, []string{e.find(t, shopOrders).ID}, told.searched)
	assert.Empty(t, told.changed)
}

// waitsForTheAsset returns once somebody waits for a lock in this database.
func waitsForTheAsset(ctx context.Context, db *pgxpool.Pool) bool {
	for range 200 {
		var n int
		if db.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n) == nil && n > 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// A person saves their words the moment a run takes the copy of a sentence away.
func TestWordsSavedWhileACopyGoesAreNotWrittenOver(t *testing.T) {
	e, db, repo := newBetweenEnv(t)
	e.shop(t, "wh", shopTable("marts", "orders", "", true))
	_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = description`)
	require.NoError(t, err, "as migration 13 does")
	id, words := e.find(t, shopOrders).ID, "Ask finance first"
	var once sync.Once
	var person sync.WaitGroup
	waited := false
	repo.before = func(ctx context.Context, _ string) error {
		once.Do(func() {
			person.Go(func() {
				_, err := e.assets.Update(context.Background(), id, asset.UpdateInput{UserDescription: &words})
				assert.NoError(t, err)
			})
			waited = waitsForTheAsset(context.WithoutCancel(ctx), db)
		})
		return nil
	}
	e.shop(t, "wh", ordersNow(""))
	person.Wait()
	require.True(t, waited, "the person's save did not cross the run's")
	e.keepsTyped(t, words)
	assert.Empty(t, e.shows(t, shopOrders))
}

// The server stops after a source was taken off an asset and before the asset is written.
func TestADescriptionGoesWithItsSourceWhenTheFirstRunCouldNotWrite(t *testing.T) {
	e, _, repo := newBetweenEnv(t)
	e.from(t, "models", "dbt", ordersNow(comment))
	e.from(t, "wh", "postgresql", ordersNow(""))
	require.Equal(t, comment, e.shows(t, shopOrders))
	id := e.find(t, shopOrders).ID
	repo.before = func(_ context.Context, at string) error {
		if at == id {
			return errors.New("connection lost")
		}
		return nil
	}
	e.from(t, "models", "dbt", shopTable("marts", "sales", "", false))
	repo.before = nil
	for range 2 {
		e.from(t, "models", "dbt", shopTable("marts", "sales", "", false))
		e.from(t, "wh", "postgresql", ordersNow(""))
	}
	assert.Empty(t, e.shows(t, shopOrders))
}

func TestOneSourceMayGoAndTheOtherKeepsItsWords(t *testing.T) {
	for name, tc := range map[string]struct{ dbt, warehouse, want string }{
		"dbt goes, the comment shows":     {"What dbt says", comment, comment},
		"both said the same":              {comment, comment, comment},
		"only dbt said something":         {comment, "", ""},
		"only the warehouse said a thing": {"", comment, comment},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := newWrittenEnv(t)
			e.from(t, "models", "dbt", ordersNow(tc.dbt))
			e.from(t, "wh", "postgresql", ordersNow(tc.warehouse))
			e.from(t, "models", "dbt", shopTable("marts", "sales", "", false))
			assert.Equal(t, tc.want, e.shows(t, shopOrders))
		})
	}
}

// A new owner of a Trino pipeline can't read the comments at the first run, and the contribution of the owner before is handed over.
func TestAHandedOverPipelineThatReadsNoCommentKeepsThem(t *testing.T) {
	e, _ := newWrittenEnv(t)
	by := func(owner, words string) {
		run, err := e.service.StartRunAs(t.Context(), "lake", "trino", "tester", owner, plugin.RawPluginConfig{})
		require.NoError(t, err)
		_, err = e.service.ProcessEntities(ReadInFull(t.Context()), run.RunID, []CreateAssetInput{ordersNow(words)}, nil, nil, nil, nil, "lake", "trino")
		require.NoError(t, err)
		require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, nil, ""))
	}
	by("", comment)
	by("user:00000000-0000-0000-0000-0000000000cc", "")
	assert.Equal(t, comment, e.shows(t, shopOrders))
}

func TestOnlyThePluginItselfTakesACommentBack(t *testing.T) {
	for name, tc := range map[string]struct{ pipeline, source, want string }{
		"a community plugin of the same name":         {"wh", "alice/postgresql", comment},
		"another plugin in a pipeline named after it": {"wh/postgresql", "oracle", comment},
		"the plugin in a pipeline with a slash":       {"wh/trino", "postgresql", ""},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := newWrittenEnv(t)
			e.service.(*service).SetCommunityApprovals(approvals{"alice/postgresql": pluginsdk.Permissions{}})
			e.from(t, tc.pipeline, tc.source, ordersNow(comment))
			e.from(t, tc.pipeline, tc.source, ordersNow(""))
			assert.Equal(t, tc.want, e.shows(t, shopOrders))
		})
	}
}

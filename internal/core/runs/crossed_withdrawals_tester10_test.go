package runs

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests are by someone who did not build the change. They ask whether a source that leaves an asset, runs and people get in each other's way.

// An external search index holds people's words too, so it has to hear when a copied sentence goes at a run that finds nothing new.
func TestTheSearchHearsOfACopyThatGoesFromATableThatDoesNotChange(t *testing.T) {
	e, db := newWrittenEnv(t)
	e.shop(t, "wh", ordersNow(comment))
	_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = $1`, sentence)
	require.NoError(t, err)
	told := &toldOfAnything{}
	e.assets.SetSearchObserver(told)
	e.assets.AddChangeObserver(told)
	for range 2 {
		e.shop(t, "wh", ordersNow(comment))
	}
	now := e.find(t, shopOrders)
	require.Nil(t, now.UserDescription)
	assert.Equal(t, []string{now.ID}, told.searched)
	assert.Empty(t, told.changed)
}

// looked is the real store with something happening once right after a withdrawal was only looked at, which is when the asset is let go.
type looked struct {
	asset.Repository
	after func()
}

func (l *looked) Hold(ctx context.Context, id string, do func(asset.Repository) error) error {
	err := l.Repository.Hold(ctx, id, do)
	if after := l.after; err != nil && after != nil {
		l.after = nil
		after()
	}
	return err
}

// The last source leaves an asset at the moment somebody changes what people said of it. Whoever comes first, the asset is either gone or kept without the source, and the run is told which.
func TestTheLastSourceLeavesWhileAPersonChangesTheirWords(t *testing.T) {
	const writer = "run:wh/postgresql"
	words, none := "Ask finance first", ""
	for name, tc := range map[string]struct {
		before, then *string
		kept         bool
	}{
		"takes them off":  {&words, &none, false},
		"writes them":     {nil, &words, true},
		"writes them new": {&none, &words, true},
	} {
		t.Run(name, func(t *testing.T) {
			_, db := newWrittenEnv(t)
			repo := &looked{Repository: asset.NewPostgresRepository(db, recorderStub{})}
			assets := asset.NewService(repo)
			e := &attachEnv{assets: assets}
			in := ordersNow(comment)
			made, err := assets.Create(t.Context(), asset.CreateInput{Name: &in.Name, MRN: in.MRN, Type: in.Type, Providers: in.Providers, Description: in.Description, Metadata: in.Metadata, CreatedBy: "t", Writer: writer, Role: asset.RoleNative})
			require.NoError(t, err)
			type_ := func(said *string) {
				_, err := assets.Update(context.Background(), made.ID, asset.UpdateInput{UserDescription: said})
				require.NoError(t, err)
			}
			if tc.before != nil {
				type_(tc.before)
			}
			crossed := false
			repo.after = func() { crossed = true; type_(tc.then) }
			left, err := assets.Withdraw(t.Context(), made.ID, writer)
			require.NoError(t, err)
			require.True(t, crossed)
			now := e.find(t, shopOrders)
			assert.Equal(t, left.Deleted(), now == nil, "the run is told that the asset is deleted: %v", left.Deleted())
			if now == nil {
				assert.False(t, tc.kept, "the asset went with what the person wrote")
				return
			}
			contribs, err := assets.Contributions(t.Context(), made.ID)
			require.NoError(t, err)
			assert.Empty(t, contribs, "the source is still on record")
		})
	}
}

// Sources leave, other sources write and people edit, all at once and in any order. Nothing locks up, no withdrawal is lost, what a person was told is saved stays, and the asset says what its writers say.
func TestSourcesLeaveWhileOthersWrite(t *testing.T) {
	e, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), writtenFixture)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	lost, gone, kept := 0, 0, 0
	for round := range 150 {
		name := fmt.Sprintf("t%d", round)
		in := shopTable("marts", name, "", false)
		say := func(words string) asset.ContributionFields {
			f := asset.ContributionFields{Name: &in.Name, Type: "Table", Providers: in.Providers, Metadata: in.Metadata}
			if words != "" {
				f.Description = &words
			}
			return f
		}
		dbt, wh, trino := "run:models/dbt", "run:wh/postgresql", "run:lake/trino"
		made, err := e.assets.Create(ctx, asset.CreateInput{Name: &in.Name, MRN: in.MRN, Type: "Table", Providers: in.Providers, Metadata: in.Metadata, CreatedBy: "t", Writer: wh, Role: asset.RoleNative})
		require.NoError(t, err)
		_, err = e.assets.Contribute(ctx, made.ID, dbt, asset.RoleFederated, say("What dbt says"), true)
		require.NoError(t, err)
		if round%3 == 0 {
			_, err = e.assets.Contribute(ctx, made.ID, trino, asset.RoleFederated, say(""), true)
			require.NoError(t, err)
		}
		words := "Ask finance first"
		leave := func(writer string) func() error {
			return func() error { _, err := e.assets.Withdraw(ctx, made.ID, writer); return err }
		}
		var typed, tagged, termed error
		steps := []func() error{
			leave(dbt),
			func() error { _, err := e.assets.AddTag(ctx, made.ID, "other"); return err },
			func() error {
				tagged = func() error {
					_, err := e.assets.Contribute(ctx, made.ID, person, asset.RoleManual, asset.ContributionFields{Tags: []string{"finance"}}, false)
					return err
				}()
				return tagged
			},
			func() error {
				_, termed = db.Exec(ctx, `INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ($1, '00000000-0000-0000-0000-000000000002', 'user') ON CONFLICT DO NOTHING`, made.ID)
				if gone := new(pgconn.PgError); errors.As(termed, &gone) && gone.Code == "23503" {
					return nil // the asset went first
				}
				return termed
			},
		}
		people := round%2 == 0
		if people {
			steps = append(steps, func() error {
				_, typed = e.assets.Update(ctx, made.ID, asset.UpdateInput{UserDescription: &words})
				return typed
			})
		} else {
			steps = steps[:1]
		}
		if round%5 != 0 {
			steps = append(steps, leave(wh))
		}
		if round%3 == 0 {
			steps = append(steps, leave(trino))
		}
		rand.Shuffle(len(steps), func(i, j int) { steps[i], steps[j] = steps[j], steps[i] })
		var wg sync.WaitGroup
		for _, step := range steps {
			wg.Go(func() {
				if err := step(); err != nil && !errors.Is(err, asset.ErrAssetNotFound) {
					t.Errorf("round %d: %v", round, err)
				}
			})
		}
		wg.Wait()

		now := e.find(t, *in.MRN)
		contribs, err := e.assets.Contributions(ctx, made.ID)
		require.NoError(t, err)
		for _, c := range contribs {
			if c.Writer == dbt || c.Writer == trino || c.Writer == wh && round%5 != 0 {
				lost++
				t.Errorf("round %d: %s left and is still on record", round, c.Writer)
			}
		}
		if now == nil {
			gone++
			if people && (typed == nil || tagged == nil || termed == nil) {
				t.Errorf("round %d: the asset went though a person wrote on it: typed %v, tagged %v, termed %v", round, typed, tagged, termed)
			}
			continue
		}
		kept++
		if !people && round%5 != 0 {
			t.Errorf("round %d: everyone left and the asset is still there", round)
		}
		if people && typed == nil && assert.NotNil(t, now.UserDescription, "round %d", round) {
			assert.Equal(t, words, *now.UserDescription)
		}
		if people && tagged == nil {
			assert.Contains(t, now.Tags, "finance", "round %d", round)
		}
		if round%5 == 0 && now.Description != nil {
			t.Errorf("round %d: dbt left and the asset still shows %q", round, *now.Description)
		}
	}
	t.Logf("%d assets gone, %d kept, %d withdrawals lost", gone, kept, lost)
}

// What each deleted copy has to be: the very sentence of this asset. Everything else in the field was typed.
func TestWordsNearTheSentenceStay(t *testing.T) {
	for _, words := range []string{
		"PostgreSQL table marts.orders in database shop, ask finance first",
		"PostgreSQL table marts.orders",
		"postgresql table marts.orders in database shop",
		"PostgreSQL table marts.orders in database shop.",
		"MongoDB database orders",
		"Couchbase bucket orders",
		"OpenAPI service: orders",
		"PostgreSQL view marts.orders in database shop\nMade by finance",
	} {
		t.Run(words, func(t *testing.T) {
			e, _ := newWrittenEnv(t)
			e.shop(t, "wh", ordersNow(""))
			e.typed(t, words)
			e.shop(t, "wh", ordersNow(comment))
			e.shop(t, "wh", ordersNow(comment))
			_, err := e.assets.AddTag(t.Context(), e.find(t, shopOrders).ID, "finance")
			require.NoError(t, err)
			e.keepsTyped(t, words)
		})
	}
}

// With one connection to the database, whatever asks for another while it holds an asset waits for ever.
func TestAWithdrawalNeedsOneConnection(t *testing.T) {
	_, db := newWrittenEnv(t)
	config := db.Config()
	config.MaxConns, config.MinConns = 1, 0
	one, err := pgxpool.NewWithConfig(t.Context(), config)
	require.NoError(t, err)
	defer one.Close()
	assets := asset.NewService(asset.NewPostgresRepository(one, recorderStub{}))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for _, typed := range []string{"", "Ask finance first"} {
		in := ordersNow(comment)
		made, err := assets.Create(ctx, asset.CreateInput{Name: &in.Name, MRN: in.MRN, Type: in.Type, Providers: in.Providers, Description: in.Description, Metadata: in.Metadata, CreatedBy: "t", Writer: "run:wh/postgresql", Role: asset.RoleNative})
		require.NoError(t, err)
		_, err = assets.Contribute(ctx, made.ID, "run:models/dbt", asset.RoleFederated, asset.ContributionFields{Description: new("What dbt says")}, true)
		require.NoError(t, err)
		if typed != "" {
			_, err = assets.Update(ctx, made.ID, asset.UpdateInput{UserDescription: &typed})
			require.NoError(t, err)
		}
		left, err := assets.Withdraw(ctx, made.ID, "run:wh/postgresql")
		require.NoError(t, err)
		assert.False(t, left.Alone)
		left, err = assets.Withdraw(ctx, made.ID, "run:models/dbt")
		require.NoError(t, err)
		assert.Equal(t, typed == "", left.Deleted())
	}
}

package runs

import (
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// People's words, tags and follows on the asset a view was filed as before come along to the view.
func TestWhatPeopleDidOnTheDuplicateComesAlong(t *testing.T) {
	t.Parallel()
	env, _ := newWrittenEnv(t)
	old, now := movedView("table")
	native := now
	native.PreviousMRNs = nil
	env.run(t, "warehouse", []CreateAssetInput{native}, nil)
	env.run(t, "shop", []CreateAssetInput{old}, nil)
	was, words := env.find(t, *old.MRN), "Ask Ana before you use it"
	_, err := env.assets.Update(t.Context(), was.ID, asset.UpdateInput{UserDescription: &words})
	require.NoError(t, err)
	_, err = env.assets.AddTag(t.Context(), was.ID, "mine")
	require.NoError(t, err)

	run, _ := env.run(t, "shop", []CreateAssetInput{now}, nil)
	is := env.find(t, *now.MRN)
	assert.Empty(t, run.Warnings)
	require.NotNil(t, is.UserDescription)
	assert.Equal(t, words, *is.UserDescription)
	assert.Contains(t, is.Tags, "mine")
	assert.Equal(t, "View", is.Type)
}

// Whoever follows the old asset follows the view from then on, and a data product keeps it.
func TestWhoFollowsTheDuplicateFollowsTheView(t *testing.T) {
	t.Parallel()
	for what, put := range map[string]string{
		"a follower":     `WITH u AS (INSERT INTO users (id, name, username) VALUES (gen_random_uuid(), 'Ana', 'ana') RETURNING id) INSERT INTO asset_subscriptions (asset_id, user_id) SELECT $1, id FROM u`,
		"a data product": `WITH p AS (INSERT INTO data_products (name) VALUES ('Sales') RETURNING id) INSERT INTO data_product_memberships (data_product_id, asset_id, source) SELECT id, $1, 'manual' FROM p`,
	} {
		t.Run(what, func(t *testing.T) {
			env, db := newWrittenEnv(t)
			old, now := movedView("table")
			native := now
			native.PreviousMRNs = nil
			env.run(t, "warehouse", []CreateAssetInput{native}, nil)
			env.run(t, "shop", []CreateAssetInput{old}, nil)
			_, err := db.Exec(t.Context(), put, env.find(t, *old.MRN).ID)
			require.NoError(t, err)
			run, _ := env.run(t, "shop", []CreateAssetInput{now}, nil)
			assert.Empty(t, run.Warnings)
			var held int
			require.NoError(t, db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM asset_subscriptions WHERE asset_id = $1) + (SELECT count(*) FROM data_product_memberships WHERE asset_id = $1)`, env.find(t, *now.MRN).ID).Scan(&held))
			assert.Equal(t, 1, held)
		})
	}
}

// Another source that describes the old asset makes it something of its own, so it is neither merged nor warned of.
func TestAnAssetAnotherSourceDescribesIsNotTakenIn(t *testing.T) {
	t.Parallel()
	env, _ := newWrittenEnv(t)
	old, now := movedView("table")
	native := now
	native.PreviousMRNs = nil
	env.run(t, "warehouse", []CreateAssetInput{native, old}, nil)
	env.run(t, "shop", []CreateAssetInput{old}, nil)
	run, _ := env.run(t, "shop", []CreateAssetInput{now}, nil)
	assert.Empty(t, run.Warnings)
	left := env.find(t, *old.MRN)
	require.NotNil(t, left)
	assert.NotEqual(t, env.find(t, *now.MRN).ID, left.ID)
}

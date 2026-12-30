package runs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func tagged(comment string, tags ...string) CreateAssetInput {
	in := warehouseTable(comment)
	in.Tags = tags
	return in
}

func (e *attachEnv) untag(t *testing.T, tag string) {
	t.Helper()
	_, err := e.assets.RemoveTag(t.Context(), e.find(t, warehouseOrders).ID, tag)
	require.NoError(t, err)
}

func TestATagSomebodyTookOffStaysOffWhileTheSourceSendsIt(t *testing.T) {
	t.Parallel()
	env, _ := newScheduledEnv(t)
	tags := func() []string { return env.find(t, warehouseOrders).Tags }
	env.runOf(t, keptPipeline, "kept", tagged("one", "daily", "finance"))
	env.untag(t, "finance")
	env.runOf(t, keptPipeline, "kept", tagged("two", "daily", "finance", "new"))
	assert.Equal(t, []string{"daily", "new"}, tags(), "a new comment and a new tag")
	env.runOf(t, keptPipeline, "renamed", tagged("three", "daily", "finance", "new"))
	assert.Equal(t, []string{"daily", "new"}, tags(), "the pipeline has another name")

	_, err := env.assets.AddTag(t.Context(), env.find(t, warehouseOrders).ID, "finance")
	require.NoError(t, err)
	env.runOf(t, keptPipeline, "renamed", tagged("four", "daily", "finance", "new"))
	assert.ElementsMatch(t, []string{"daily", "new", "finance"}, tags(), "somebody added it again")

	env.untag(t, "finance")
	env.runOf(t, keptPipeline, "renamed", tagged("five", "daily"))
	env.runOf(t, keptPipeline, "renamed", tagged("six", "daily", "finance"))
	assert.Equal(t, []string{"daily", "finance"}, tags(), "the source had stopped sending it, so it is new")
}

// Earlier releases took the tag out of the source's words without a note, so a run that says the same tells it from what is missing.
func TestATagTakenOffBeforeItWasNotedStaysOff(t *testing.T) {
	t.Parallel()
	env, db := newScheduledEnv(t)
	on := func(day, comment string) CreateAssetInput {
		in := tagged(comment, "daily", "finance")
		in.Metadata["unique_keys"] = []any{map[string]any{"columns": []any{"id"}, "source": "dbt", "tested": day}}
		return in
	}
	env.runOf(t, keptPipeline, "kept", on("2026-12-20", "one"))
	env.untag(t, "finance")
	_, err := db.Exec(t.Context(), `UPDATE asset_contributions SET fields = fields - 'tags_off'`)
	require.NoError(t, err)
	env.runOf(t, keptPipeline, "kept", on("2026-12-21", "one"))
	assert.Equal(t, []string{"daily"}, env.find(t, warehouseOrders).Tags)
	env.runOf(t, keptPipeline, "kept", on("2026-12-22", "two"))
	assert.Equal(t, []string{"daily"}, env.find(t, warehouseOrders).Tags)
}

func TestATagSomebodyTookOffStaysOffWhenTheAssetMoves(t *testing.T) {
	t.Parallel()
	env, _ := newWrittenEnv(t)
	old, now := movedView("table")
	old.Tags, now.Tags = []string{"daily", "finance"}, []string{"daily", "finance"}
	env.run(t, "shop", []CreateAssetInput{old}, nil)
	_, err := env.assets.RemoveTag(t.Context(), env.find(t, *old.MRN).ID, "finance")
	require.NoError(t, err)
	native := now
	native.PreviousMRNs, native.Tags = nil, nil
	env.run(t, "warehouse", []CreateAssetInput{native}, nil)
	env.run(t, "shop", []CreateAssetInput{now}, nil)
	assert.Equal(t, []string{"daily"}, env.find(t, *now.MRN).Tags)
	about := "new words"
	now.Description = &about
	env.run(t, "shop", []CreateAssetInput{now}, nil)
	assert.Equal(t, []string{"daily"}, env.find(t, *now.MRN).Tags)
}

func TestATermSomebodyTookOffStaysOffUntilSomebodyLinksItAgain(t *testing.T) {
	t.Parallel()
	env, db := newScheduledEnv(t)
	const term, ana = "00000000-0000-0000-0000-0000000000dd", "00000000-0000-0000-0000-000000000001"
	_, err := db.Exec(t.Context(), `INSERT INTO glossary_terms (id, name, definition) VALUES ($1, 'Order', 'An order')`, term)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO users (id, username, name) VALUES ($1, 'ana', 'Ana')`, ana)
	require.NoError(t, err)
	env.runOf(t, keptPipeline, "kept", warehouseTable("one"))
	id := env.find(t, warehouseOrders).ID
	linked := func(source, by string) int {
		require.NoError(t, env.assets.AddTerms(t.Context(), id, []string{term}, source, by))
		terms, err := env.assets.GetTerms(t.Context(), id)
		require.NoError(t, err)
		return len(terms)
	}
	assert.Equal(t, 1, linked("dbt", ""))
	require.NoError(t, env.assets.RemoveTerm(t.Context(), id, term))
	assert.Equal(t, 0, linked("dbt", ""))
	env.runOf(t, keptPipeline, "kept", warehouseTable("two"))
	assert.Equal(t, 0, linked("dbt", ""), "after a run with something new")
	assert.Equal(t, 1, linked("user", ana))
	require.NoError(t, env.assets.RemoveTerm(t.Context(), id, term))
	assert.Equal(t, 0, linked("dbt", ""), "a source sends it too")
	assert.Equal(t, 1, linked("user", ana))
	_, err = db.Exec(t.Context(), `DELETE FROM asset_terms`)
	require.NoError(t, err)
	assert.Equal(t, 1, linked("dbt", ""), "linking it again takes the note away")
}

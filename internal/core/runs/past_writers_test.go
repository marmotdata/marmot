package runs

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	keptPipeline = "00000000-0000-0000-0000-0000000000aa"
	gonePipeline = "00000000-0000-0000-0000-0000000000bb"
)

func (e *attachEnv) runOf(t *testing.T, schedule, name string, table CreateAssetInput) *ProcessAssetsResponse {
	t.Helper()
	run, err := e.service.StartRunAs(t.Context(), name, "postgresql", "tester", "schedule:"+schedule, plugin.RawPluginConfig{})
	require.NoError(t, err)
	response, err := e.service.ProcessEntities(ReadInFull(t.Context()), run.RunID, []CreateAssetInput{table}, nil, nil, nil, nil, name, "postgresql")
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	return response
}

func newScheduledEnv(t *testing.T) (*attachEnv, *pgxpool.Pool) {
	env, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), `INSERT INTO ingestion_schedules (id, name, plugin_id, cron_expression) VALUES ($1, 'kept', 'postgresql', ''), ($2, 'gone', 'postgresql', '')`, keptPipeline, gonePipeline)
	require.NoError(t, err)
	return env, db
}

// tableWith is a table with a comment and one more key in its metadata.
func tableWith(comment, key string) CreateAssetInput {
	in := warehouseTable(comment)
	in.Metadata[key] = "yes"
	return in
}

func TestARenamedPipelineIsTheSameWriter(t *testing.T) {
	t.Parallel()
	env, _ := newScheduledEnv(t)
	env.runOf(t, keptPipeline, "kept", tableWith("before", "dropped"))
	env.runOf(t, keptPipeline, "renamed", tableWith("after", "added"))
	now := env.find(t, warehouseOrders)
	assert.Equal(t, "after", *now.Description)
	assert.Contains(t, now.Metadata, "added")
	assert.NotContains(t, now.Metadata, "dropped", "the pipeline doesn't find it any more")
	assert.Equal(t, []string{"run:renamed/postgresql#schedule:" + keptPipeline}, env.writers(t, now))
}

func TestADeletedPipelineRanksLastFromTheNextRunOfAnother(t *testing.T) {
	t.Parallel()
	env, db := newScheduledEnv(t)
	env.runOf(t, keptPipeline, "kept", tableWith("kept", "here"))
	env.runOf(t, gonePipeline, "gone", tableWith("gone", "there"))
	require.Equal(t, "gone", *env.find(t, warehouseOrders).Description, "it changed last")
	same := env.runOf(t, keptPipeline, "kept", tableWith("kept", "here"))
	require.Equal(t, StatusUnchanged, same.Assets[0].Status)
	require.Equal(t, "gone", *env.find(t, warehouseOrders).Description, "a run that brings nothing new takes nothing")

	_, err := db.Exec(t.Context(), `DELETE FROM ingestion_schedules WHERE id = $1`, gonePipeline)
	require.NoError(t, err)
	same = env.runOf(t, keptPipeline, "kept", tableWith("kept", "here"))
	require.Equal(t, StatusUnchanged, same.Assets[0].Status)
	now := env.find(t, warehouseOrders)
	assert.Equal(t, "kept", *now.Description)
	assert.Contains(t, now.Metadata, "there", "nobody else says it, and the assets were kept")
	assert.Contains(t, now.Metadata, "here")
}

// Deleting a pipeline and keeping its assets must not empty them, even where the source that stays outranks it.
func TestWhatADeletedPipelineSaidStaysUntilAnotherSaysIt(t *testing.T) {
	t.Parallel()
	env, db := newScheduledEnv(t)
	comment := func(text string, tags ...string) CreateAssetInput {
		in := warehouseTable(text)
		in.Tags = tags
		return in
	}
	env.runOf(t, keptPipeline, "kept", comment(""))
	gone := tableWith("Orders that were paid", "owner")
	gone.Tags = []string{"finance", "daily"}
	env.runOf(t, gonePipeline, "gone", gone)
	_, err := env.assets.RemoveTag(t.Context(), env.find(t, warehouseOrders).ID, "daily")
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `DELETE FROM ingestion_schedules WHERE id = $1`, gonePipeline)
	require.NoError(t, err)

	for range 2 {
		env.runOf(t, keptPipeline, "kept", comment(""))
		now := env.find(t, warehouseOrders)
		assert.Equal(t, "Orders that were paid", *now.Description)
		assert.Equal(t, "yes", now.Metadata["owner"])
		assert.Equal(t, []string{"finance"}, now.Tags, "somebody took the other off")
	}

	next := comment("Paid orders", "warehouse")
	next.Metadata["owner"] = "ana"
	env.runOf(t, keptPipeline, "kept", next)
	now := env.find(t, warehouseOrders)
	assert.Equal(t, "Paid orders", *now.Description)
	assert.Equal(t, "ana", now.Metadata["owner"])
	assert.Equal(t, []string{"warehouse"}, now.Tags)
}

func TestAPipelineMadeAnewUnderItsNameReplacesTheOldOne(t *testing.T) {
	t.Parallel()
	env, db := newScheduledEnv(t)
	env.runOf(t, gonePipeline, "shop", tableWith("before", "dropped"))
	_, err := db.Exec(t.Context(), `DELETE FROM ingestion_schedules WHERE id = $1`, gonePipeline)
	require.NoError(t, err)
	env.runOf(t, keptPipeline, "shop", tableWith("after", "added"))
	now := env.find(t, warehouseOrders)
	assert.Equal(t, "after", *now.Description)
	assert.NotContains(t, now.Metadata, "dropped")
	assert.Equal(t, []string{"run:shop/postgresql#schedule:" + keptPipeline}, env.writers(t, now))
}

// Metadata an ordinary run renews all the time takes nothing from another source, while a word does.
func TestOnlyWordsTakeOver(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		key         string
		before, now any
		takes       bool
	}{
		"a row count":        {"row_count", 1, 2, false},
		"a day":              {"updated", "2026-12-23 10:00:00", "2026-12-24 10:00:00", false},
		"dbt's size":         {"stat_size", "2 MB", "3 MB", false},
		"an owner":           {"owner", "ana", "ben", true},
		"a number in a word": {"contact", "room: 4", "room: 5", true},
	} {
		t.Run(name, func(t *testing.T) {
			env, _ := newScheduledEnv(t)
			with := func(value any) CreateAssetInput {
				in := warehouseTable("kept")
				in.Metadata[tc.key] = value
				return in
			}
			env.runOf(t, keptPipeline, "kept", with(tc.before))
			env.runOf(t, gonePipeline, "gone", warehouseTable("other"))
			env.runOf(t, keptPipeline, "kept", with(tc.now))
			want := map[bool]string{true: "kept", false: "other"}[tc.takes]
			assert.Equal(t, want, *env.find(t, warehouseOrders).Description)
			assert.EqualValues(t, tc.now, env.find(t, warehouseOrders).Metadata[tc.key], "the new value itself is stored either way")
		})
	}
}

func TestAnotherSourceTakesOverFromOneThatIsSilent(t *testing.T) {
	t.Parallel()
	env, db := newScheduledEnv(t)
	env.runOf(t, keptPipeline, "kept", tableWith("kept", "here"))
	env.runOf(t, gonePipeline, "gone", tableWith("silent", "there"))
	silent := func(days int) {
		_, err := db.Exec(t.Context(), `UPDATE asset_contributions SET last_seen_at = NOW() - make_interval(days => $2) WHERE writer LIKE '%' || $1`, gonePipeline, days)
		require.NoError(t, err)
	}
	silent(29)
	env.runOf(t, keptPipeline, "kept", tableWith("kept", "here"))
	assert.Equal(t, "silent", *env.find(t, warehouseOrders).Description)
	silent(31)
	same := env.runOf(t, keptPipeline, "kept", tableWith("kept", "here"))
	assert.Equal(t, StatusUnchanged, same.Assets[0].Status)
	now := env.find(t, warehouseOrders)
	assert.Equal(t, "kept", *now.Description)
	assert.Contains(t, now.Metadata, "there", "it may only run now and then, so what it alone says stays")

	env.runOf(t, gonePipeline, "gone", tableWith("silent", "there"))
	assert.Equal(t, "kept", *env.find(t, warehouseOrders).Description, "coming back with nothing new takes nothing")
}

func TestLineageSomebodyDrewComesAlong(t *testing.T) {
	t.Parallel()
	env, _ := newWrittenEnv(t)
	old, now := movedView("table")
	native := now
	native.PreviousMRNs = nil
	env.run(t, "warehouse", []CreateAssetInput{native, tableAt(newTable)}, nil)
	env.run(t, "shop", []CreateAssetInput{old}, nil)
	_, err := env.lineage.CreateDeclaredLineage(t.Context(), *old.MRN, newTable, "DEPENDS_ON", "", "ana", nil)
	require.NoError(t, err)
	run, _ := env.run(t, "shop", []CreateAssetInput{now}, nil)
	assert.Empty(t, run.Warnings)
	assert.Equal(t, env.find(t, *now.MRN).ID, env.find(t, *old.MRN).ID, "the old name leads to the view")
	edges, err := env.lineage.GetImmediateNeighbors(t.Context(), *now.MRN, "downstream")
	require.NoError(t, err)
	assert.Contains(t, edges, newTable)
}

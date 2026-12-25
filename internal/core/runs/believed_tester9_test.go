package runs

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (e *attachEnv) send(ctx context.Context, owner, name string, in CreateAssetInput) error {
	run, err := e.service.StartRunAs(ctx, name, "postgresql", "tester", owner, plugin.RawPluginConfig{})
	if err != nil {
		return err
	}
	r, err := e.service.ProcessEntities(ReadInFull(ctx), run.RunID, []CreateAssetInput{in}, nil, nil, nil, nil, name, "postgresql")
	if err != nil {
		return err
	}
	if r.Assets[0].Error != "" {
		return fmt.Errorf("%s", r.Assets[0].Error)
	}
	return e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, "")
}

func says(text string, more map[string]any) CreateAssetInput {
	in := warehouseTable("")
	in.Description = &text
	for k, v := range more {
		in.Metadata[k] = v
	}
	return in
}

// These tests are by someone who did not build the change. They were written at 967dd44ed.

const byHand = "user:00000000-0000-0000-0000-0000000000cc"

func (e *attachEnv) sends(t *testing.T, owner, name string, in CreateAssetInput) string {
	t.Helper()
	require.NoError(t, e.send(t.Context(), owner, name, in))
	return *e.find(t, warehouseOrders).Description
}

func TestTwoSourcesThatSayTheSameEveryDayDoNotTakeTurns(t *testing.T) {
	t.Parallel()
	for _, other := range []string{"schedule:" + gonePipeline, byHand} {
		e, _ := newScheduledEnv(t)
		e.sends(t, "schedule:"+keptPipeline, "kept", says("A", nil))
		e.sends(t, other, "other", says("B", nil))
		for range 5 {
			assert.Equal(t, "B", e.sends(t, "schedule:"+keptPipeline, "kept", says("A", nil)))
			assert.Equal(t, "B", e.sends(t, other, "other", says("B", nil)))
		}
	}
}

// A dbt project that installs another one as a package holds its models too, and says of them what the release it installed said. On Snowflake, BigQuery and Redshift the catalog of each holds a row count, which is new every day, so each run is a change and the page shows the other's words after every run.
func TestARowCountIsNoNewWord(t *testing.T) {
	t.Parallel()
	e, _ := newScheduledEnv(t)
	day := func(project string, rows int) CreateAssetInput {
		return says(project, map[string]any{"stat_row_count": rows})
	}
	e.sends(t, "schedule:"+keptPipeline, "kept", day("A", 100))
	shown := e.sends(t, "schedule:"+gonePipeline, "gone", day("B", 100))
	for rows := 101; rows < 104; rows++ {
		assert.Equal(t, shown, e.sends(t, "schedule:"+keptPipeline, "kept", day("A", rows)), "neither changed a word")
		assert.Equal(t, shown, e.sends(t, "schedule:"+gonePipeline, "gone", day("B", rows)), "neither changed a word")
	}
}

// Before facts had a day, a run that found nothing new left alone what people had changed. Now the day of a passing test writes the source's words again, and with them the tag somebody took off the table the day before.
func TestATagSomebodyTookOffStaysOffOnTheNextDayATestPasses(t *testing.T) {
	t.Parallel()
	e, db := newScheduledEnv(t)
	on := func(day string) CreateAssetInput {
		in := says("A", map[string]any{"unique_keys": []any{map[string]any{"columns": []any{"id"}, "source": "dbt", "tested": day}}})
		in.Tags = []string{"daily", "finance"}
		return in
	}
	e.sends(t, "schedule:"+keptPipeline, "kept", on("2026-12-20"))
	_, err := e.assets.RemoveTag(t.Context(), e.find(t, warehouseOrders).ID, "finance")
	require.NoError(t, err)
	e.sends(t, "schedule:"+keptPipeline, "kept", on("2026-12-20"))
	require.Equal(t, []string{"daily"}, e.find(t, warehouseOrders).Tags, "a run that finds nothing new leaves it off")

	e.sends(t, "schedule:"+keptPipeline, "kept", on("2026-12-21"))
	assert.Equal(t, []string{"daily"}, e.find(t, warehouseOrders).Tags, "a new test day")

	_, err = e.assets.RemoveTag(t.Context(), e.find(t, warehouseOrders).ID, "finance")
	require.NoError(t, err)
	e.sends(t, "schedule:"+gonePipeline, "gone", says("B", nil))
	_, err = db.Exec(t.Context(), `DELETE FROM ingestion_schedules WHERE id = $1`, gonePipeline)
	require.NoError(t, err)
	e.sends(t, "schedule:"+keptPipeline, "kept", on("2026-12-21"))
	assert.Equal(t, []string{"daily"}, e.find(t, warehouseOrders).Tags, "another pipeline was deleted")
}

func TestRunsAtOnceWhileOneIsRenamedAndOneDeleted(t *testing.T) {
	t.Parallel()
	for range 5 {
		e, db := newScheduledEnv(t)
		e.sends(t, "schedule:"+keptPipeline, "kept", says("A", nil))
		var wg sync.WaitGroup
		errs := make(chan error, 200)
		for w, who := range []string{"schedule:" + keptPipeline, "schedule:" + gonePipeline, byHand} {
			wg.Go(func() {
				for i := range 40 {
					name := []string{"kept", "gone", "cli"}[w]
					if w == 0 {
						name += fmt.Sprint(i / 10)
					}
					if err := e.send(t.Context(), who, name, says(fmt.Sprint(name, i/3), map[string]any{"by" + name: i / 2})); err != nil {
						errs <- fmt.Errorf("%s %d: %w", name, i, err)
					}
					if w == 1 && i == 20 {
						_, _ = db.Exec(t.Context(), `DELETE FROM ingestion_schedules WHERE id = $1`, gonePipeline)
					}
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
		assert.Equal(t, "end", e.sends(t, "schedule:"+keptPipeline, "kept", says("end", nil)))
		now := e.find(t, warehouseOrders)
		// Decided after this test was written: what a deleted pipeline said stays where nobody else says it, instead of going.
		assert.ElementsMatch(t, []string{"run:kept/postgresql#schedule:" + keptPipeline, "run:gone/postgresql#schedule:" + gonePipeline, "run:cli/postgresql#" + byHand}, e.writers(t, now))
		assert.Equal(t, map[string]any{"schema": "marts", "bycli": 19.0, "bygone": 19.0}, now.Metadata)
	}
}

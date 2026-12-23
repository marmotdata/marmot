package tasks

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// An agent told to watch another pipeline once kept the first, because the words it had before still named it.
func TestAnAgentToldToWatchAnotherPipelineDoes(t *testing.T) {
	a := newActionHarness(t)
	for _, name := range []string{"booking-sync", "timetable-load", "crew-load"} {
		a.localPipeline(t, name, "postgresql")
	}
	perms := a.access.perms
	was := "When a run of booking-sync fails, say when it failed and give the error that was recorded."
	current := DraftCurrent{Name: "Failed syncs", Prompt: was, Trigger: onRuns(ResultFailed, "booking-sync")}
	for _, c := range []struct {
		adds, model, want string
		notes             int
	}{
		{"booking-sync is someone elses problem now. make it watch timetable-load instead", "timetable-load", "timetable-load", 0},
		{"Switch it to Timetable Load.", "timetable-load", "timetable-load", 0},
		{"Laat hem maar op timetable-load letten.", "timetable-load", "timetable-load", 1},
		{"Keep the answer to two lines.", "timetable-load", "booking-sync", 0},
		{"Say when timetable-load last ran as well.", "booking-sync", "booking-sync", 0},
	} {
		for i, in := range []DraftInput{{Description: was, Guidance: c.adds}, {Description: was + " " + c.adds}, {Description: was + "\n" + c.adds}} {
			// The last time by someone who may not see the names of pipelines
			a.access.perms = append(slices.Clone(perms), "ingestion:view")
			if i == 2 {
				a.access.perms = perms
			}
			a.model.turns = nil
			when := map[string]any{"type": "event", "event": map[string]any{"source_kind": "pipelines", "events": []string{EventIngestionFinished}, "filter": map[string]any{"pipelines": []string{c.model}, "result": "failed"}}}
			a.model.replies = []func(llm.Turn) *llm.Reply{proposes(map[string]any{"when": when}), proposes(map[string]any{"when": when}), proposes(map[string]any{"when": when})}
			in.Current = &current
			d, err := a.svc.Draft(t.Context(), a.alice, in)
			require.NoError(t, err, c.adds)
			require.Equal(t, TriggerEvent, d.Trigger.Type, c.adds)
			assert.Equal(t, []string{c.want}, d.Trigger.On.Filter.Pipelines, c.adds)
			assert.Equal(t, ResultFailed, d.Trigger.On.Filter.Result, c.adds)
			notes := c.notes
			if i == 2 {
				notes = 0
			}
			assert.Len(t, d.Dropped, notes, "%s: %v", c.adds, d.Dropped)
			assert.Len(t, a.model.turns, 1, c.adds)
			a.clock = a.clock.Add(time.Hour)
		}
	}
}

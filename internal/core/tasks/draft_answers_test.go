package tasks

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
)

func proposes(fields map[string]any) func(llm.Turn) *llm.Reply {
	p := map[string]any{"name": "Late parcels", "instructions": "List the parcels that are late."}
	for k, v := range fields {
		p[k] = v
	}
	return reply(toolCall("c1", draftToolName, p))
}

func TestADraftOfWordsThatAskForNoAgent(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	for _, no := range []any{"no", "No.", false} {
		a.model.replies = append(a.model.replies, proposes(map[string]any{"is_request": no, "when": "manual"}))
		_, err := a.svc.Draft(ctx, a.alice, DraftInput{Description: "Why is this column empty?"})
		require.ErrorIs(t, err, ErrDraftNotAsked)
		require.NotErrorIs(t, err, ErrDraftFailed)
	}
	a.model.replies = append(a.model.replies, proposes(map[string]any{"is_request": "no", "when": "manual"}))
	d, err := a.svc.Draft(ctx, a.alice, DraftInput{Description: "List the parcels that are late.", Current: &DraftCurrent{Name: "Late parcels", Prompt: "List parcels.", Trigger: Trigger{Type: TriggerManual}}})
	require.NoError(t, err, "a change to an agent that exists is always about an agent")
	assert.Equal(t, "Late parcels", d.Name)
}

// A model that leaves the answer out, or says yes in its own way, drafts as before.
func TestADraftWithoutTheAnswerIsStillADraft(t *testing.T) {
	a := newActionHarness(t)
	for _, yes := range []any{nil, "yes", true, "maybe"} {
		a.model.replies = append(a.model.replies, proposes(map[string]any{"is_request": yes, "when": "manual"}))
		_, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "List the parcels that are late."})
		require.NoError(t, err)
		a.clock = a.clock.Add(time.Hour)
	}
}

func TestADraftAsksWhenNothingSaysWhen(t *testing.T) {
	a := newActionHarness(t)
	for _, when := range []any{"unclear", map[string]any{"type": "unclear"}, map[string]any{"type": "Unclear", "cron": ""}} {
		a.model.replies = append(a.model.replies, proposes(map[string]any{"is_request": "yes", "when": when, "questions": []string{"Which depot?", "Which day?", "Which van?"}}))
		d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "Watch the parcels for me"})
		require.NoError(t, err)
		assert.Equal(t, TriggerManual, d.Trigger.Type)
		require.Len(t, d.Questions, maxDraftQuestions)
		assert.Equal(t, "When should it run?", d.Questions[0].Question)
		assert.NotEmpty(t, d.Questions[0].Options)
		assert.Len(t, d.Dropped, 1)
		a.clock = a.clock.Add(time.Hour)
	}
	assert.Len(t, a.model.turns, 3, "what only the person can say never goes back to the model")
}

func TestAChangeThatSaysNoTimeKeepsTheStart(t *testing.T) {
	a := newActionHarness(t)
	a.model.replies = append(a.model.replies, proposes(map[string]any{"when": "unclear"}))
	was := Trigger{Type: TriggerSchedule, Cron: "0 6 * * 1"}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "List the parcels that are late, now and then", Current: &DraftCurrent{Name: "Late parcels", Prompt: "List the parcels that are late, every monday", Trigger: was}})
	require.NoError(t, err)
	assert.Equal(t, was.Cron, d.Trigger.Cron)
	assert.Len(t, d.Questions, 1, "the monday was taken out, so when it runs now is for the person to say")
}

func TestAnUnclearChangeOfTheStartKeepsItAndAsks(t *testing.T) {
	a := newActionHarness(t)
	was := Trigger{Type: TriggerSchedule, Cron: "0 9 * * *"}
	for _, c := range []struct {
		adds  string
		model map[string]any
	}{
		{"Run it a few times every day.", map[string]any{"when": "unclear"}},
		{"Why does it run every hour?", map[string]any{"is_request": "no"}},
		{"Is that every day?", map[string]any{"is_request": "no", "when": "manual"}},
	} {
		a.model.turns, a.model.replies = nil, []func(llm.Turn) *llm.Reply{proposes(c.model)}
		d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "List the parcels that are late. " + c.adds, Current: &DraftCurrent{Name: "Late parcels", Prompt: "List the parcels that are late.", Trigger: was}})
		require.NoError(t, err, c.adds)
		assert.Equal(t, was.Cron, d.Trigger.Cron, c.adds)
		require.NotEmpty(t, d.Questions, c.adds)
		assert.Equal(t, "When should it run?", d.Questions[0].Question)
		require.Len(t, d.Dropped, 1, c.adds)
		assert.Contains(t, d.Dropped[0], "starts as it did")
		a.clock = a.clock.Add(time.Hour)
	}
}

// Whatever the words around it say, a time is the model's or the person's and never one that code made.
func TestATimeIsNeverMovedByCode(t *testing.T) {
	a := newActionHarness(t)
	for says, cron := range map[string]string{
		"Every day at 08:00 list yesterday evening's parcels":     "0 8 * * *",
		"Every day at 07:00, after the night shift, list parcels": "0 7 * * *",
		"Every day at 14:00 list this morning's parcels":          "0 14 * * *",
		"Every day at 8, evening parcels per depot":               "0 8 * * *",
		"List the late parcels at half past six every evening":    "30 18 * * *",
	} {
		a.model.replies = []func(llm.Turn) *llm.Reply{proposes(map[string]any{"when": map[string]any{"type": "schedule", "cron": cron}})}
		a.model.turns = nil
		d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: says})
		require.NoError(t, err, says)
		assert.Equal(t, cron, d.Trigger.Cron, says)
		assert.Empty(t, d.Dropped, says)
		assert.Len(t, a.model.turns, 1, says)
		a.clock = a.clock.Add(time.Hour)
	}
}

func TestATimeInWordsIsAChangeOfTheStart(t *testing.T) {
	a := newActionHarness(t)
	for says, cron := range map[string]string{
		"Run it at half past 6 pm.":     "30 18 * * *",
		"Run it at quarter to 7pm.":     "45 18 * * *",
		"Run it at half past four.":     "30 16 * * *",
		"Doe het om half tien.":         "30 21 * * *",
		"Mach es um halb acht.":         "30 7 * * *",
		"Hazlo a las seis y media.":     "30 18 * * *",
		"Post half the list, not more.": "0 9 * * *",
	} {
		a.model.turns, a.model.replies = nil, []func(llm.Turn) *llm.Reply{proposes(map[string]any{"when": map[string]any{"type": "schedule", "cron": cron}})}
		d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "List the parcels that are late. " + says, Current: &DraftCurrent{Name: "Late parcels", Prompt: "List the parcels that are late.", Trigger: Trigger{Type: TriggerSchedule, Cron: "0 9 * * *"}}})
		require.NoError(t, err, says)
		assert.Equal(t, cron, d.Trigger.Cron, says)
		a.clock = a.clock.Add(time.Hour)
	}
}

func TestATimeInWordsNeedsASchedule(t *testing.T) {
	a := newActionHarness(t)
	a.model.replies = []func(llm.Turn) *llm.Reply{
		proposes(map[string]any{"when": "manual"}),
		proposes(map[string]any{"when": map[string]any{"type": "schedule", "cron": "30 18 * * *"}}),
	}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "List the parcels that are late at half past 6 pm"})
	require.NoError(t, err)
	assert.Equal(t, "30 18 * * *", d.Trigger.Cron)
	assert.Len(t, a.model.turns, 2)
}

func TestADurationIsNoTimeToRunAt(t *testing.T) {
	a := newActionHarness(t)
	a.model.replies = []func(llm.Turn) *llm.Reply{proposes(map[string]any{"when": map[string]any{"type": "schedule", "cron": "0 6 * * *"}})}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "List the parcels that are late by more than 24h.", Current: &DraftCurrent{Name: "Late parcels", Prompt: "List the parcels that are late.", Trigger: Trigger{Type: TriggerSchedule, Cron: "0 9 * * *"}}})
	require.NoError(t, err)
	assert.Equal(t, "0 9 * * *", d.Trigger.Cron)
}

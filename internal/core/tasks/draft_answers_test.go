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
	assert.Empty(t, d.Questions)
}

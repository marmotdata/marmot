package tasks

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	core "github.com/marmotdata/marmot/internal/core/tasks"
)

func TestARefusalNamesNoPlaceInAList(t *testing.T) {
	for field, want := range map[string]string{
		"actions[3]":              "Why.",
		"actions[12].approvals":   "Approvals: why.",
		"actions[0].approvers[2]": "Approvers: why.",
		"sources[1]":              "Why.",
		"actions":                 "Actions: why.",
		"trigger.cron":            "Trigger.cron: why.",
		"":                        "Why.",
	} {
		out := refusal(&core.ValidationError{Field: field, Message: "why."})
		require.NotNil(t, out)
		assert.Equal(t, want, out.Message, field)
	}
}

func TestTheCardInPlainLinesDoesNotOfferToSavePausedWhatIsRefused(t *testing.T) {
	d := &core.Draft{Name: "Shop check", Trigger: core.Trigger{Type: core.TriggerManual}, NeedsSwitchingOn: []core.SwitchOn{{Name: "scale", Pipeline: "prod"}}}
	assert.Equal(t, "Save paused", draftDisplay(d, "").Verb)
	refused := draftDisplay(d, "Nobody could approve Scale.")
	assert.Equal(t, `Save the agent "Shop check"`, refused.Title)
	assert.Equal(t, "Nobody could approve Scale.", refused.Changes[0].After)

	d.Questions = []core.DraftQuestion{{Question: "Which depot?"}}
	for _, say := range []func(*core.Draft, string) string{draftWords, draftQuestions} {
		assert.Contains(t, say(d, ""), "can be saved as it is")
		assert.NotContains(t, say(d, "Nobody could approve Scale."), "can be saved as it is")
		assert.Contains(t, say(d, "Nobody could approve Scale."), "Which depot?")
	}
}

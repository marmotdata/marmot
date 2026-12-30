package tasks

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
)

func TestADraftReportsToAChannelThePersonMayChoose(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	team, channel := a.addChannel(t, "sales")
	a.join(t, team, a.aliceU.ID)
	_, _ = a.addChannel(t, "finance")
	offTeam, off := a.addChannel(t, "old-sales")
	a.join(t, offTeam, a.aliceU.ID)
	_, err := a.svc.store.db.Exec(ctx, `UPDATE chat_destinations SET enabled = FALSE WHERE id = $1`, off)
	require.NoError(t, err)

	a.model.replies = []func(llm.Turn) *llm.Reply{proposes(map[string]any{"when": "manual", "reports_to_team": "#Sales"})}
	d, err := a.svc.Draft(ctx, a.alice, DraftInput{Description: "List the parcels that are late and post them in #sales on Slack"})
	require.NoError(t, err)
	sent := a.model.turns[0].Text
	assert.Contains(t, sent, `"channels":[{"name":"#sales","team":"Team sales"}]`)
	assert.NotContains(t, sent, "#finance", "a channel of a team they are not in")
	assert.NotContains(t, sent, "#old-sales", "a channel that is off")
	require.NotNil(t, d.ReportsTo)
	assert.Equal(t, ReportsTo{Type: ReportsToChannel, ID: channel, Name: "sales", Provider: "slack"}, *d.ReportsTo)
	assert.Empty(t, d.Dropped, "the results go there with no tool")

	task, err := a.svc.Create(ctx, a.alice, d.Input())
	require.NoError(t, err)
	assert.Equal(t, channel, task.ReportsTo.ID)
}

func TestReportsToATeamOrAChannelByName(t *testing.T) {
	cat := &draftCatalogue{
		approvers: map[string][]ApproverRef{"sales": {{Type: ApproverTeam, ID: "t1", Name: "Sales"}}},
		Channels: []draftChannel{
			{Name: "#sales", Team: "Sales", id: "c1", provider: "slack"}, {Name: "#depot", Team: "Sales", id: "c2", provider: "slack"},
			{Name: "#news", Team: "Sales", id: "c3", provider: "slack"}, {Name: "#news", Team: "Ops", id: "c4", provider: "discord"},
		},
	}
	for name, want := range map[string]string{"sales": "t1", "#sales": "c1", "depot": "c2", "#depot": "c2", "#news": "", "#nowhere": "", "": ""} {
		var codes []string
		to := cat.checkReportsTo(name, func(code, _, _ string, _ ...any) { codes = append(codes, code) })
		if want == "" {
			assert.Nil(t, to, name)
			assert.Len(t, codes, min(len(name), 1), name)
			continue
		}
		require.NotNil(t, to, name)
		assert.Equal(t, want, to.ID, name)
		assert.Empty(t, codes, name)
	}
}

func TestADraftAsksTheModelOnceForANamedChannelItLeftOut(t *testing.T) {
	a := newActionHarness(t)
	team, _ := a.addChannel(t, "sales")
	a.join(t, team, a.aliceU.ID)
	a.model.replies = []func(llm.Turn) *llm.Reply{
		proposes(map[string]any{"when": "manual"}),
		proposes(map[string]any{"when": "manual", "reports_to_team": "#sales"}),
	}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "List the parcels that are late and post them in #sales"})
	require.NoError(t, err)
	require.Len(t, a.model.turns, 2)
	assert.Contains(t, a.model.turns[1].Results[0].Content, "reports_to_team")
	require.NotNil(t, d.ReportsTo)
	assert.Empty(t, d.Dropped)
}

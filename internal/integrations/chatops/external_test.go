package chatops

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

func TestAChannelAnotherCompanyReadsIsConfirmedFirst(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	w.fake.external["C1"] = true
	in := DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Answers: true}
	_, err := w.svc.CreateDestination(w.ctx, w.as(w.alice), w.team, in)
	require.ErrorIs(t, err, ErrExternal)
	in.ExternalConfirmed = ptr(false)
	_, err = w.svc.CreateDestination(w.ctx, w.as(w.alice), w.team, in)
	require.ErrorIs(t, err, ErrExternal)
	assert.Zero(t, w.count(`chat_destinations`))

	in.ExternalConfirmed = ptr(true)
	d, err := w.svc.CreateDestination(w.ctx, w.as(w.alice), w.team, in)
	require.NoError(t, err)
	assert.True(t, d.External)
	assert.True(t, d.ExternalConfirmed)
	_, err = w.svc.AnswersIn(w.ctx, c.ID, "C1")
	require.NoError(t, err)

	// It is taken back, and another channel does not inherit it
	in.ExternalConfirmed = ptr(false)
	_, err = w.svc.UpdateDestination(w.ctx, w.as(w.alice), w.team, d.ID, in)
	require.NoError(t, err)
	_, err = w.svc.AnswersIn(w.ctx, c.ID, "C1")
	require.ErrorIs(t, err, ErrExternal)
	in.ExternalConfirmed, in.ChannelID = ptr(true), "C2"
	d, err = w.svc.UpdateDestination(w.ctx, w.as(w.alice), w.team, d.ID, in)
	require.NoError(t, err)
	assert.False(t, d.External)
	assert.False(t, d.ExternalConfirmed, "there is nothing to confirm of a channel only the company reads")
}

func TestAChannelSharedLaterIsLeftUntilItIsConfirmed(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	heard := &talk{}
	w.svc.SetConversation(heard)
	in := DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Answers: true}
	d, err := w.svc.CreateDestination(w.ctx, w.as(w.alice), w.team, in)
	require.NoError(t, err)
	_, err = w.svc.AnswersIn(w.ctx, c.ID, "C1")
	require.NoError(t, err)

	w.fake.external["C1"] = true
	w.now = w.now.Add(externalFor)
	_, err = w.svc.AnswersIn(w.ctx, c.ID, "C1")
	require.ErrorIs(t, err, ErrExternal)
	require.ErrorIs(t, w.svc.TestDestination(w.ctx, w.as(w.alice), w.team, d.ID), ErrExternal)
	assert.Empty(t, w.fake.Texts())
	got, err := w.svc.GetDestination(w.ctx, w.as(w.alice), w.team, d.ID)
	require.NoError(t, err)
	assert.True(t, got.External, "whoever manages the team sees what to confirm")
	assert.False(t, got.ExternalConfirmed)
	require.NotNil(t, got.LastError)
	assert.Contains(t, *got.LastError, "people outside your company")

	// Saving something else confirms nothing
	_, err = w.svc.UpdateDestination(w.ctx, w.as(w.alice), w.team, d.ID, in)
	require.NoError(t, err)
	_, err = w.svc.AnswersIn(w.ctx, c.ID, "C1")
	require.ErrorIs(t, err, ErrExternal)
	in.ExternalConfirmed = ptr(true)
	_, err = w.svc.UpdateDestination(w.ctx, w.as(w.alice), w.team, d.ID, in)
	require.NoError(t, err)
	require.NoError(t, w.svc.TestDestination(w.ctx, w.as(w.alice), w.team, d.ID))

	// No longer shared, and shared once more: that is asked again
	for _, shared := range []bool{false, true} {
		w.fake.external["C1"] = shared
		w.now = w.now.Add(externalFor)
		_, err = w.svc.AnswersIn(w.ctx, c.ID, "C1")
	}
	require.ErrorIs(t, err, ErrExternal)
}

func TestAMessageSaysAtOnceThatAnotherCompanyReads(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	w.svc.SetConversation(&talk{})
	_, err := w.svc.CreateDestination(w.ctx, w.as(w.alice), w.team, DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Answers: true})
	require.NoError(t, err)
	require.NoError(t, w.handler(c).Message(w.ctx, chat.Inbound{EventID: "1", Actor: actor("U1"), Target: chat.Target{ChannelID: "C1"}, External: true, Text: "hello"}))
	_, err = w.svc.AnswersIn(w.ctx, c.ID, "C1")
	require.ErrorIs(t, err, ErrExternal)
}

func TestAPlatformThatDoesNotSayWhoReadsIsNotTakenForNo(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	d, err := w.svc.CreateDestination(w.ctx, w.as(w.alice), w.team, DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Answers: true})
	require.NoError(t, err)
	w.fake.externalErr = errors.New("no answer from /botone-a/info")
	w.now = w.now.Add(externalFor)
	_, err = w.svc.AnswersIn(w.ctx, c.ID, "C1")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "one-a")
	w.exec(`UPDATE chat_destinations SET external = TRUE, external_confirmed = TRUE WHERE id = $1`, d.ID)
	_, err = w.svc.AnswersIn(w.ctx, c.ID, "C1")
	require.NoError(t, err, "it was confirmed whatever the answer is")
}

func TestNothingIsPostedWhereAnotherCompanyReads(t *testing.T) {
	tl := newTelling(t)
	tl.allRead()
	id := tl.channel(tl.team, "C1", tl.alice, DestinationInput{Events: []string{EventResult, EventProposal}})
	change := tl.asked(tl.task)
	tl.notice()
	require.Len(t, tl.cards(), 1)
	on := tl.fake.Calls()[0].Ref

	tl.fake.external["C1"] = true
	tl.now = tl.now.Add(externalFor)
	tl.ran(tl.task, "succeeded", "completed")
	tl.exec(`UPDATE task_action_proposals SET status = 'rejected' WHERE id = $1`, change)
	tl.notice()
	assert.Len(t, tl.fake.Calls(), 1, "neither a new message nor an edit")
	assert.Equal(t, 1, tl.count(`chat_destinations WHERE last_error LIKE '%people outside your company%'`))
	reply, update, err := tl.svc.Claim(tl.ctx, tl.conn.ID, tl.bob.ID, change, on)
	require.NoError(t, err)
	assert.Contains(t, reply, "outside your company")
	assert.Nil(t, update)

	tl.exec(`UPDATE chat_destinations SET external_confirmed = TRUE WHERE id = $1`, id)
	tl.now = tl.now.Add(retryMax)
	tl.notice()
	assert.Len(t, tl.cards(), 2)
}

// Two teams share a channel, and one of them allows that another company reads what is said for it.
func TestAChannelIsToldOnlyForTheTeamThatAllowsIt(t *testing.T) {
	tl := newTelling(t)
	tl.exec(`INSERT INTO teams (name) VALUES ('Finance')`)
	var finance string
	require.NoError(t, tl.db.QueryRow(tl.ctx, `SELECT id::text FROM teams WHERE name = 'Finance'`).Scan(&finance))
	tl.fake.external["C1"] = true
	yes := tl.channel(tl.team, "C1", tl.admin, DestinationInput{Events: []string{EventResult}, ExternalConfirmed: ptr(true)})
	no := tl.channel(finance, "C1", tl.admin, DestinationInput{Events: []string{EventResult}, ExternalConfirmed: ptr(true)})
	tl.exec(`UPDATE chat_destinations SET external_confirmed = FALSE WHERE id = $1`, no)
	tl.ran(tl.task, "succeeded", "completed")
	tl.notice()
	assert.Len(t, tl.cards(), 1)
	assert.Equal(t, 1, tl.count(`chat_destinations WHERE last_sent_at IS NOT NULL AND id = $1`, yes))
	assert.Zero(t, tl.count(`chat_destinations WHERE last_sent_at IS NOT NULL AND id = $1`, no))
}

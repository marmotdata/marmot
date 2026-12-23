package chatops

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

func TestWhoMayChooseATeamsChannels(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	in := DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Events: []string{EventProposal, EventProposal}, Answers: true}
	_, err := w.svc.CreateDestination(w.ctx, w.as(w.bob), w.team, in)
	require.ErrorIs(t, err, ErrForbidden, "a member who is not an owner")
	list, err := w.svc.ListDestinations(w.ctx, w.as(w.bob), w.team)
	require.NoError(t, err, "a member may see which there are")
	assert.Empty(t, list)
	_, err = w.svc.ListDestinations(w.ctx, w.as(w.bob), uuid.NewString())
	require.ErrorIs(t, err, ErrForbidden, "another team")
	_, err = w.svc.CreateDestination(w.ctx, w.as(w.alice), uuid.NewString(), in)
	require.ErrorIs(t, err, ErrForbidden, "another team")

	d, err := w.svc.CreateDestination(w.ctx, w.as(w.alice), w.team, in)
	require.NoError(t, err)
	assert.Equal(t, "data", d.ChannelName)
	assert.Equal(t, []string{EventProposal}, d.Events)
	assert.Equal(t, w.alice.ID, d.ownerID)
	_, err = w.svc.AllDestinations(w.ctx, w.as(w.alice))
	require.ErrorIs(t, err, ErrForbidden)
	all, err := w.svc.AllDestinations(w.ctx, w.as(w.admin))
	require.NoError(t, err)
	assert.Len(t, all, 1)

	d, err = w.svc.UpdateDestination(w.ctx, w.as(w.admin), w.team, d.ID, DestinationInput{ChannelID: "C2", Answers: true, Enabled: ptr(false)})
	require.NoError(t, err)
	assert.Equal(t, w.admin.ID, d.ownerID, "whoever saved it last answers for it")
	assert.Equal(t, "finance", d.ChannelName)
	_, err = w.svc.AnswersIn(w.ctx, c.ID, "C2")
	require.ErrorIs(t, err, ErrNotFound, "switched off")
	require.NoError(t, w.svc.DeleteDestination(w.ctx, w.as(w.alice), w.team, d.ID))
	require.ErrorIs(t, w.svc.DeleteDestination(w.ctx, w.as(w.alice), w.team, d.ID), ErrNotFound)
}

func TestNobodyPostsMoreThanTheyMaySee(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	w.exec(`DELETE FROM role_permissions rp USING permissions p, roles r WHERE p.id = rp.permission_id AND r.id = rp.role_id AND r.name = 'user' AND p.resource_type = 'tasks' AND p.action = 'read'`)
	alice, err := w.users.Get(w.ctx, w.alice.ID)
	require.NoError(t, err)
	in := DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Events: []string{EventResult}, IncludeResults: true}
	_, err = w.svc.CreateDestination(w.ctx, w.as(alice), w.team, in)
	require.ErrorIs(t, err, ErrResultsForbidden)
}

func TestAChannelAnswersForOneTeam(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	var other string
	require.NoError(t, w.db.QueryRow(w.ctx, `INSERT INTO teams (name) VALUES ('Finance') RETURNING id::text`).Scan(&other))
	admin := w.as(w.admin)
	d, err := w.svc.CreateDestination(w.ctx, admin, w.team, DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Answers: true})
	require.NoError(t, err)
	_, err = w.svc.CreateDestination(w.ctx, admin, w.team, DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Events: []string{EventResult}})
	require.ErrorIs(t, err, ErrExists)
	_, err = w.svc.CreateDestination(w.ctx, admin, other, DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Answers: true})
	require.ErrorIs(t, err, ErrAnswersElsewhere)
	_, err = w.svc.CreateDestination(w.ctx, admin, other, DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Events: []string{EventResult}})
	require.NoError(t, err, "updates for another team may share it")
	got, err := w.svc.AnswersIn(w.ctx, c.ID, "C1")
	require.NoError(t, err)
	assert.Equal(t, w.team, got.TeamID)
	assert.Equal(t, d.ID, got.ID)
}

func TestADestinationIsChecked(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	for name, tc := range map[string]struct {
		in    DestinationInput
		field string
	}{
		"nothing to do":     {DestinationInput{ConnectionID: c.ID, ChannelID: "C1"}, "events"},
		"unknown event":     {DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Events: []string{"x"}}, "events"},
		"unknown agent":     {DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Answers: true, TaskIDs: []string{"x"}}, "task_ids"},
		"a channel unseen":  {DestinationInput{ConnectionID: c.ID, ChannelID: "C9", Answers: true}, "channel_id"},
		"no channel at all": {DestinationInput{ConnectionID: c.ID, Answers: true}, "channel_id"},
	} {
		_, err := w.svc.CreateDestination(w.ctx, w.as(w.admin), w.team, tc.in)
		var invalid *ValidationError
		require.ErrorAs(t, err, &invalid, name)
		assert.Equal(t, tc.field, invalid.Field, name)
	}
	_, err := w.svc.CreateDestination(w.ctx, w.as(w.admin), w.team, DestinationInput{ConnectionID: "nope", ChannelID: "C1", Answers: true})
	require.ErrorIs(t, err, ErrConnection)
}

func TestATestMessageSaysWhetherItArrived(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-secret")
	d, err := w.svc.CreateDestination(w.ctx, w.as(w.admin), w.team, DestinationInput{ConnectionID: c.ID, ChannelID: "C1", Answers: true})
	require.NoError(t, err)
	require.NoError(t, w.svc.TestDestination(w.ctx, w.as(w.admin), w.team, d.ID))
	assert.Equal(t, []string{"card: Marmot is connected"}, w.fake.Texts())

	w.fake.Fail = func(string, int) error { return errors.New("no answer from /botone-secret/send") }
	err = w.svc.TestDestination(w.ctx, w.as(w.admin), w.team, d.ID)
	require.ErrorContains(t, err, "/bot[token]/send")
	d, err = w.svc.GetDestination(w.ctx, w.as(w.admin), w.team, d.ID)
	require.NoError(t, err)
	require.NotNil(t, d.LastError)
	assert.NotContains(t, *d.LastError, "one-secret")

	w.fake.Fail = nil
	require.ErrorIs(t, w.svc.TestConnection(w.ctx, w.alice.ID, c.ID), ErrNotLinked)
	w.say(w.handler(c), "U1", chat.CommandLink, w.code(w.alice))
	require.NoError(t, w.svc.TestConnection(w.ctx, w.alice.ID, c.ID))
	calls := w.fake.Calls()
	assert.Equal(t, "dm-U1", calls[len(calls)-1].To.ChannelID)
}

func TestChannelsAreLearntWhereThePlatformHasNoList(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	w.fake.noList = true
	h := w.handler(c)
	channels := func() []chat.Channel {
		t.Helper()
		out, err := w.svc.Channels(w.ctx, c.ID)
		require.NoError(t, err)
		return out
	}
	assert.Empty(t, channels())
	h.ChannelChanged(w.ctx, chat.ChannelChange{WorkspaceID: "one", Channel: chat.Channel{ID: "G1", Name: "Data"}})
	h.ChannelChanged(w.ctx, chat.ChannelChange{WorkspaceID: "one", Channel: chat.Channel{ID: "G2", Name: "Gone soon"}})
	h.ChannelChanged(w.ctx, chat.ChannelChange{WorkspaceID: "elsewhere", Channel: chat.Channel{ID: "G3", Name: "Not ours"}})
	h.ChannelChanged(w.ctx, chat.ChannelChange{WorkspaceID: "one", Channel: chat.Channel{ID: "G2"}, Gone: true})
	assert.Equal(t, []chat.Channel{{ID: "G1", Name: "Data"}}, channels())

	d, err := w.svc.CreateDestination(w.ctx, w.as(w.admin), w.team, DestinationInput{ConnectionID: c.ID, ChannelID: "G1", Answers: true})
	require.NoError(t, err)
	h.ChannelChanged(w.ctx, chat.ChannelChange{WorkspaceID: "one", Channel: chat.Channel{ID: "G1-new"}, Was: "G1"})
	got, err := w.svc.AnswersIn(w.ctx, c.ID, "G1-new")
	require.NoError(t, err)
	assert.Equal(t, d.ID, got.ID, "a team's choice follows the channel to its new id")
	require.Len(t, channels(), 1)
	assert.Equal(t, "G1-new", channels()[0].ID)
}

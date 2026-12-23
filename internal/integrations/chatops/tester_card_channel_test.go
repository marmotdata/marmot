package chatops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/discord"
	"github.com/marmotdata/marmot/internal/integrations/slack"
	"github.com/marmotdata/marmot/internal/integrations/telegram"
)

var realLimits = map[string]chat.Limits{"slack": slack.New().Limits(), "discord": discord.New().Limits(), "telegram": telegram.New().Limits()}

// Facts that do not fit make room themselves: which change it is and what it is on is what a channel was always told.
func TestTesterLongFactsDoNotPushOutTheChangeItself(t *testing.T) {
	tl := newTelling(t)
	p := &actions.Proposal{ID: tl.asked(tl.task), Action: "scale", Target: "shop/web", Source: "prod", Status: actions.StatusPending, Path: actions.PathDirect, TargetMRN: "a", ApprovalReason: "Something else manages its target", ExpiresAt: time.Now().Add(time.Hour)}
	d := &notice{kind: postProposal, ref: p.ID, status: p.Status, connectionID: tl.conn.ID, channelID: "C1"}
	for text, unit := range map[string]string{"plain": "research and development ", "an ampersand here and there": "R&D <beta> & ", "underscores": "r_d_"} {
		long := strings.Repeat(unit, 60)
		p.PathEvidence = []actions.Evidence{{About: "a", Says: long}, {About: "b", Says: long}}
		card := &actions.Card{How: "Directly, and whatever manages it may undo this.", Dependents: &actions.Dependents{Count: 1, Assets: []actions.CardAsset{{Name: long}}}, Owners: []string{long}, Risk: "Can cost money or interrupt work", Undo: "Can be undone afterwards."}
		for name, l := range realLimits {
			t.Run(text+" on "+name, func(t *testing.T) {
				require.NotEmpty(t, tl.svc.fit(tl.ctx, d, l, changeCard(p, nil, "Late orders", p.Status, "", l), actions.Path(p.ID), nil).Card.Fields, "without its facts it fits")
				out := tl.svc.fit(tl.ctx, d, l, changeCard(p, card, "Late orders", p.Status, "", l), actions.Path(p.ID), nil)
				require.NoError(t, chat.Fit(l, *out))
				var on string
				for _, f := range out.Card.Fields {
					if f.Label == "On" {
						on = f.Value
					}
				}
				assert.Equal(t, "shop/web", on, "the channel reads only: %s", out.Card.Body)
			})
		}
	}
}

// slowCard is a catalog that does not answer.
type slowCard struct{ changes }

func (slowCard) Card(ctx context.Context, _ auth.Principal, _ *actions.Proposal) (*actions.Card, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// One loop tells every channel, so a card that does not come must not hold up the message: a card that cannot be read already has words for it.
func TestTesterACardThatDoesNotComeDoesNotHoldUpTheMessage(t *testing.T) {
	tl := newTelling(t)
	tl.allRead()
	tl.svc.changes = slowCard{changes{tl.world}}
	tl.channel(tl.team, "C1", tl.alice, DestinationInput{Events: []string{EventProposal}})
	id := tl.asked(tl.task)
	ctx, cancel := context.WithTimeout(tl.ctx, 15*time.Second)
	defer cancel()
	out, err := tl.svc.composeChange(ctx, &notice{kind: postProposal, ref: id, taskID: tl.task, status: actions.StatusPending, connectionID: tl.conn.ID, channelID: "C1"}, chat.Limits{})
	require.NoError(t, err, "nothing was sent in 15 seconds")
	require.NotNil(t, out)
}

package chatops

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/slack"
)

func waits() *actions.Proposal {
	return &actions.Proposal{Action: "scale", Target: "shop/web", Source: "prod", Status: actions.StatusPending, Path: actions.PathDirect, TargetMRN: "a", ExpiresAt: time.Now().Add(time.Hour)}
}

// A name that is the address of another change is no way there from a channel either.
func TestTesterANameIsNoLinkInAChannelOnSlack(t *testing.T) {
	var sent []byte
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"channel":"C1","ts":"1.1"}`)
	}))
	defer fake.Close()
	c := slack.New()
	c.API, c.HTTP = fake.URL, fake.Client()
	const base = "https://marmot.example"
	card := changeCard(waits(), &actions.Card{Dependents: &actions.Dependents{Count: 1, Assets: []actions.CardAsset{{Name: base + "/actions/another"}}}}, "", actions.StatusPending, "", c.Limits())
	_, err := c.Send(t.Context(), &chat.Credentials{BotToken: "xoxb-x"}, chat.Target{ChannelID: "C1"}, chat.Outgoing{LinkBase: base, Card: card})
	require.NoError(t, err)
	assert.Contains(t, string(sent), "/actions/another")
	assert.NotContains(t, string(sent), `"type":"link"`)
}

// An MRN may have 255 characters, and a label that long must not cost a channel the change.
func TestTesterALongLabelDoesNotPushOutTheChange(t *testing.T) {
	tl := newTelling(t)
	mrn := "mrn://asset/table/snowflake/" + strings.Repeat("order_history_", 16)
	p := waits()
	p.PathEvidence = []actions.Evidence{{About: mrn[:250], Says: "Flux manages it"}}
	for name, l := range realLimits {
		t.Run(name, func(t *testing.T) {
			out := tl.svc.fit(tl.ctx, &notice{connectionID: tl.conn.ID, channelID: "C1"}, l, changeCard(p, &actions.Card{How: "Directly."}, "", p.Status, "", l), "/actions/x", nil)
			assert.NotEmpty(t, out.Card.Fields, "the channel reads only: %s", out.Card.Body)
		})
	}
}

package converse

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/telegram"
)

// The reason stands in the note alone for an approver, and a change that is too long to approve here has another note.
func TestTesterAnApproverOfALongChangeIsToldWhyItNeedsApproval(t *testing.T) {
	for name, before := range map[string]string{"short": "1", "long": strings.Repeat("a line of what is there now\n", 400)} {
		t.Run(name, func(t *testing.T) {
			a := withTools(t)
			a.platform.Limit = telegram.New().Limits()
			a.runner.before = before
			_, err := a.broker.Propose(a.ctx, actions.Request{By: auth.NewUserPrincipal(a.people["bob"]), Origin: actions.Origin(actions.OriginTaskRun, uuid.NewString()), Pipeline: "prod", Tool: "scale", Params: map[string]any{"replicas": 3}, Rule: actions.Rule{Because: "It read data marked sensitive"}})
			require.NoError(t, err)
			a.settle()
			card := a.theirCard("alice")
			body := chat.Visible(card.Card.Body, "")
			require.Equal(t, name == "short", buttonOf(card, "Approve") != "", body)
			assert.Equal(t, 1, strings.Count(body, "It read data marked sensitive"), body)
		})
	}
}

// Where neither the warnings nor the facts fit, the message still says that there is more.
func TestTesterAMessageThatLeavesAllOutSaysSo(t *testing.T) {
	p := &actions.Proposal{Status: actions.StatusPending, Path: actions.PathDirect, TargetMRN: "a", Risk: 3, Target: "shop/web", Source: "prod", Plan: &actions.Plan{Summary: "delete shop/web"}}
	for i := range 10 {
		p.PathEvidence = append(p.PathEvidence, actions.Evidence{About: "a", Says: fmt.Sprintf("Application %d deploys it from %s", i, strings.Repeat("folder of values, ", 25))})
		p.Plan.Warnings = append(p.Plan.Warnings, fmt.Sprintf("Warning %d: %s", i, strings.Repeat("this loses data. ", 26)))
	}
	card := &actions.Card{How: "Directly, and whatever manages it may undo this.", Dependents: &actions.Dependents{}, Risk: "Can destroy data", Undo: "Cannot be undone."}
	for name, l := range platforms {
		t.Run(name, func(t *testing.T) {
			v := changeView{url: root + "/actions/x", note: "To approve it, sign in again in Marmot.", head: headOf(p), facts: factsOf(card, p)}
			v.title, v.brief, v.full = toolChange(p)
			out, _ := v.message(l, root)
			require.NoError(t, chat.Fit(l, out))
			assert.Contains(t, out.Card.Body, restInMarmot)
		})
	}
}

// Telegram takes a word that begins with a slash for a command, which is then read as a page of Marmot's own.
func TestTesterAPathAsANameIsNoLinkOnTelegram(t *testing.T) {
	var sent []byte
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":5}}}`)
	}))
	defer fake.Close()
	c := telegram.New()
	c.API, c.HTTP = fake.URL, fake.Client()
	p := &actions.Proposal{Status: actions.StatusPending, Path: actions.PathDirect, TargetMRN: "a"}
	facts := factsOf(&actions.Card{Dependents: &actions.Dependents{Count: 1, Assets: []actions.CardAsset{{Name: "/logout"}}}}, p)
	_, err := c.Send(t.Context(), &chat.Credentials{BotToken: "123456789:" + strings.Repeat("a", 35)}, chat.Target{ChannelID: "5"}, chat.Outgoing{LinkBase: root, Card: &chat.Card{Title: "x", Body: facts}})
	require.NoError(t, err)
	assert.Contains(t, string(sent), "/logout")
	assert.NotContains(t, string(sent), "href", string(sent))
}

// Two assets whose long names differ in the middle are two assets to whoever approves.
func TestTesterLongNamesAreStillToldApartWhereAChangeIsApproved(t *testing.T) {
	a := withTools(t)
	web := a.deployment("shop/web", `{}`)
	for _, stage := range []string{"production", "staging"} {
		a.edge(web, a.asset("Table", "analytics_warehouse_eu_west_1.customer_order_history."+stage+".enriched_with_payments_daily_snapshot", `{}`), "DEPENDS_ON")
	}
	a.proposes("bob", "scale")
	card := a.theirCard("alice")
	body := chat.Visible(card.Card.Body, "")
	if buttonOf(card, "Approve") != "" {
		assert.Contains(t, body, "production", body)
	}
}
